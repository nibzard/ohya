package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/nibzard/ohya/internal/workspace"
)

var ErrSourceWorkspaceRejected = errors.New("store: source workspace rejected")

type SourcePath struct {
	ID   string
	Path string
}

func (d *DB) SetSourceWorkspace(ctx context.Context, deviceID, sourceID, path string) (err error) {
	if problem := deviceIDProblem(deviceID); problem != nil {
		return fmt.Errorf("store: set source workspace: %v: %w", problem, ErrSourceWorkspaceRejected)
	}
	if sourceID == "" {
		return fmt.Errorf("store: set source workspace: empty source ID: %w", ErrSourceWorkspaceRejected)
	}
	if err := workspace.PathProblem(path); err != nil {
		return fmt.Errorf("store: set source workspace %s: %v: %w", sourceID, err, ErrSourceWorkspaceRejected)
	}
	defer d.observeTransaction(time.Now(), &err)
	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: set source workspace %s: %w", sourceID, err)
	}
	defer tx.Rollback()

	var storedDevice string
	var stored sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT device_id, workspace_path FROM sources WHERE id = ?`, sourceID).
		Scan(&storedDevice, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return absentSourceError(ctx, tx, sourceID, deviceID)
	}
	if err != nil {
		return fmt.Errorf("store: read source %s: %w", sourceID, err)
	}
	if storedDevice != deviceID {
		return foreignSourceError(sourceID, storedDevice, deviceID)
	}
	if stored.Valid {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sessions SET
		   cwd = ?,
		   repo = COALESCE(repo, (SELECT w.repo FROM workspaces w
		                          WHERE w.device_id = sessions.device_id AND w.path = ?))
		 WHERE cwd IS NULL AND id IN (SELECT session_id FROM events WHERE source_id = ?)`,
		path, path, sourceID); err != nil {
		return fmt.Errorf("store: set source workspace %s: fill session directories: %w", sourceID, err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sources SET workspace_path = ? WHERE id = ?`, path, sourceID); err != nil {
		return fmt.Errorf("store: set source workspace %s: store: %w", sourceID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: set source workspace %s: commit: %w", sourceID, err)
	}
	return nil
}

const sourcesWithoutWorkspaceQuery = `SELECT id, path FROM sources
	 WHERE device_id = ? AND agent = ? AND workspace_path IS NULL
	 ORDER BY id`

func (d *DB) SourcesWithoutWorkspace(ctx context.Context, deviceID, agent string) ([]SourcePath, error) {
	rows, err := d.readerPool().QueryContext(ctx, sourcesWithoutWorkspaceQuery, deviceID, agent)
	if err != nil {
		return nil, fmt.Errorf("store: list sources without a workspace of device %s: %w", deviceID, err)
	}
	defer rows.Close()
	var sources []SourcePath
	for rows.Next() {
		var s SourcePath
		if err := rows.Scan(&s.ID, &s.Path); err != nil {
			return nil, fmt.Errorf("store: list sources without a workspace of device %s: %w", deviceID, err)
		}
		sources = append(sources, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list sources without a workspace of device %s: %w", deviceID, err)
	}
	return sources, nil
}
