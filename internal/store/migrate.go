package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"time"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

var migrationNameRE = regexp.MustCompile(`^([0-9]{3})_([a-z0-9]+(?:_[a-z0-9]+)*)\.sql$`)

const schemaMigrationsDDL = `CREATE TABLE IF NOT EXISTS schema_migrations (
  version       INTEGER PRIMARY KEY,
  name          TEXT NOT NULL,
  checksum      TEXT NOT NULL,
  applied_at_ms INTEGER NOT NULL
) STRICT`

type migration struct {
	version  int
	name     string
	checksum string
	script   string
}

func loadMigrations(fsys fs.FS) ([]migration, error) {
	files, err := fs.Glob(fsys, "migrations/*.sql")
	if err != nil {
		return nil, fmt.Errorf("store: list migrations: %w", err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("store: no migrations found")
	}
	var ms []migration
	for _, file := range files {
		base := path.Base(file)
		parts := migrationNameRE.FindStringSubmatch(base)
		if parts == nil {
			return nil, fmt.Errorf("store: migration name %q does not match NNN_name.sql", base)
		}
		version, err := strconv.Atoi(parts[1])
		if err != nil {
			return nil, fmt.Errorf("store: migration version in %q: %w", base, err)
		}
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, fmt.Errorf("store: read migration %q: %w", base, err)
		}
		sum := sha256.Sum256(data)
		ms = append(ms, migration{
			version:  version,
			name:     parts[2],
			checksum: hex.EncodeToString(sum[:]),
			script:   string(data),
		})
	}
	slices.SortFunc(ms, func(a, b migration) int { return cmp.Compare(a.version, b.version) })
	for i := 1; i < len(ms); i++ {
		if ms[i].version == ms[i-1].version {
			return nil, fmt.Errorf("store: duplicate migration version %03d (%s, %s)",
				ms[i].version, ms[i-1].name, ms[i].name)
		}
	}
	return ms, nil
}

func SchemaVersion() (int, error) {
	ms, err := loadMigrations(migrationsFS)
	if err != nil {
		return 0, err
	}
	return ms[len(ms)-1].version, nil
}

func SchemaCurrent(ctx context.Context, path string) (bool, error) {
	db, err := OpenReadOnly(path)
	if err != nil {
		return false, err
	}
	defer db.Close()
	applied, _, err := db.AppliedSchemaVersion(ctx)
	if err != nil {
		return false, err
	}
	want, err := SchemaVersion()
	if err != nil {
		return false, err
	}
	return applied == want, nil
}

func migrate(ctx context.Context, db *sql.DB, fsys fs.FS) error {
	ms, err := loadMigrations(fsys)
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, schemaMigrationsDDL); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}
	applied, err := appliedMigrations(ctx, db)
	if err != nil {
		return err
	}
	pending, err := pendingMigrations(ms, applied)
	if err != nil {
		return err
	}
	for _, m := range pending {
		if err := applyMigration(ctx, db, m); err != nil {
			return err
		}
	}
	return nil
}

func NeedsMigration(ctx context.Context, path string) (bool, error) {
	db, err := OpenReadOnly(path)
	if err != nil {
		return false, err
	}
	defer db.Close()
	if _, _, err := db.AppliedSchemaVersion(ctx); err != nil {
		return false, err
	}
	applied, err := appliedMigrations(ctx, db.readers)
	if err != nil {
		return false, err
	}
	ms, err := loadMigrations(migrationsFS)
	if err != nil {
		return false, err
	}
	pending, err := pendingMigrations(ms, applied)
	return len(pending) > 0, err
}

func pendingMigrations(ms []migration, applied map[int]string) ([]migration, error) {
	byVersion := make(map[int]migration, len(ms))
	for _, m := range ms {
		byVersion[m.version] = m
	}
	newest := 0
	for version, checksum := range applied {
		m, ok := byVersion[version]
		if !ok {
			return nil, fmt.Errorf("store: migration %03d is applied but missing from the binary; applied migrations must not be deleted", version)
		}
		if checksum != m.checksum {
			return nil, errMigrationChanged(m)
		}
		if version > newest {
			newest = version
		}
	}
	var pending []migration
	for _, m := range ms {
		if _, ok := applied[m.version]; ok {
			continue
		}
		if m.version < newest {
			return nil, fmt.Errorf("store: migration %03d_%s is new but numbered below applied migration %03d; migrations are append-only", m.version, m.name, newest)
		}
		pending = append(pending, m)
	}
	return pending, nil
}

func appliedMigrations(ctx context.Context, db *sql.DB) (map[int]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("store: read schema_migrations: %w", err)
	}
	defer rows.Close()
	applied := make(map[int]string)
	for rows.Next() {
		var version int
		var checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			return nil, fmt.Errorf("store: read schema_migrations row: %w", err)
		}
		applied[version] = checksum
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read schema_migrations: %w", err)
	}
	return applied, nil
}

func applyMigration(ctx context.Context, db *sql.DB, m migration) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("store: migration %03d_%s: connect: %w", m.version, m.name, err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return fmt.Errorf("store: migration %03d_%s: begin: %w", m.version, m.name, err)
	}
	committed, err := commitMigration(ctx, conn, m)
	if err != nil || !committed {
		_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
	}
	return err
}

func commitMigration(ctx context.Context, conn *sql.Conn, m migration) (bool, error) {
	recorded, err := migrationRecorded(ctx, conn, m)
	if err != nil || recorded {
		return false, err
	}
	if _, err := conn.ExecContext(ctx, m.script); err != nil {
		return false, fmt.Errorf("store: migration %03d_%s: %w", m.version, m.name, err)
	}
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, name, checksum, applied_at_ms) VALUES (?, ?, ?, ?)`,
		m.version, m.name, m.checksum, time.Now().UnixMilli()); err != nil {
		return false, fmt.Errorf("store: migration %03d_%s: record: %w", m.version, m.name, err)
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return false, fmt.Errorf("store: migration %03d_%s: commit: %w", m.version, m.name, err)
	}
	return true, nil
}

func migrationRecorded(ctx context.Context, conn *sql.Conn, m migration) (bool, error) {
	var checksum string
	err := conn.QueryRowContext(ctx, `SELECT checksum FROM schema_migrations WHERE version = ?`, m.version).Scan(&checksum)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: migration %03d_%s: read schema_migrations: %w", m.version, m.name, err)
	case checksum != m.checksum:
		return false, errMigrationChanged(m)
	}
	return true, nil
}

func errMigrationChanged(m migration) error {
	return fmt.Errorf("store: migration %03d_%s changed after being applied; applied migrations are immutable", m.version, m.name)
}
