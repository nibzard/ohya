package registry

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func openTestRegistry(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func pairTestDevice(t *testing.T, db *DB, deviceID string) Credential {
	t.Helper()
	inv, err := db.Issue(context.Background(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := db.Consume(context.Background(), inv.Secret, deviceID)
	if err != nil {
		t.Fatal(err)
	}
	return cred
}

func TestIssueAndConsumeRegistersDevice(t *testing.T) {
	db := openTestRegistry(t)
	ctx := context.Background()

	inv, err := db.Issue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Secret == "" || inv.ID == inv.Secret {
		t.Fatalf("invitation = %+v; want distinct ID and secret", inv)
	}
	if inv.ExpiresAtMS <= inv.CreatedAtMS {
		t.Fatalf("invitation expiry %d not after creation %d", inv.ExpiresAtMS, inv.CreatedAtMS)
	}

	cred, err := db.Consume(ctx, inv.Secret, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if cred.DeviceID != "0123456789abcdef0123456789abcdef" || cred.Secret == "" {
		t.Fatalf("credential = %+v", cred)
	}

	deviceID, err := db.Authenticate(ctx, cred.Secret)
	if err != nil || deviceID != cred.DeviceID {
		t.Fatalf("authenticate = %q, %v; want %q", deviceID, err, cred.DeviceID)
	}
	if err := db.Authorize(ctx, deviceID); err != nil {
		t.Fatalf("authorize active device: %v", err)
	}

	devices, err := db.List(ctx)
	if err != nil || len(devices) != 1 {
		t.Fatalf("list = %v, %v; want one device", devices, err)
	}
	if devices[0].State != "active" || devices[0].PairedVia != inv.ID {
		t.Fatalf("device row = %+v; want active via %s", devices[0], inv.ID)
	}
	invitations, err := db.ListInvitations(ctx)
	if err != nil || len(invitations) != 1 {
		t.Fatalf("invitations = %v, %v; want one", invitations, err)
	}
	if invitations[0].State != "used" || invitations[0].UsedBy != cred.DeviceID {
		t.Fatalf("invitation row = %+v; want used by the device", invitations[0])
	}
}

func TestInvitationSingleUse(t *testing.T) {
	db := openTestRegistry(t)
	ctx := context.Background()
	inv, err := db.Issue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Consume(ctx, inv.Secret, "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}

	_, err = db.Consume(ctx, inv.Secret, "ffffffffffffffffffffffffffffffff")
	if !errors.Is(err, ErrInvitationUsed) {
		t.Fatalf("second consume err = %v; want ErrInvitationUsed", err)
	}

	again, err := Open(db.path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	_, err = again.Consume(ctx, inv.Secret, "ffffffffffffffffffffffffffffffff")
	if !errors.Is(err, ErrInvitationUsed) {
		t.Fatalf("cross-process consume err = %v; want ErrInvitationUsed", err)
	}
}

func TestConsumeRaceSingleUse(t *testing.T) {
	db := openTestRegistry(t)
	ctx := context.Background()
	inv, err := db.Issue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	other, err := Open(db.path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	ids := []string{"0123456789abcdef0123456789abcdef", "ffffffffffffffffffffffffffffffff"}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, handle := range []*DB{db, other} {
		wg.Add(1)
		go func(i int, handle *DB) {
			defer wg.Done()
			_, errs[i] = handle.Consume(ctx, inv.Secret, ids[i])
		}(i, handle)
	}
	wg.Wait()

	won := errs[0] == nil
	lost := errs[1] == nil
	if won == lost {
		t.Fatalf("exactly one consume must win; errors = %v", errs)
	}
	loserErr := errs[0]
	if won {
		loserErr = errs[1]
	}
	if !errors.Is(loserErr, ErrInvitationUsed) {
		t.Fatalf("loser err = %v; want ErrInvitationUsed", loserErr)
	}
	devices, err := db.List(ctx)
	if err != nil || len(devices) != 1 {
		t.Fatalf("devices after race = %v, %v; want exactly one", devices, err)
	}
}

func TestInvitationExpiry(t *testing.T) {
	db := openTestRegistry(t)
	ctx := context.Background()
	inv, err := db.Issue(ctx, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	_, err = db.Consume(ctx, inv.Secret, "0123456789abcdef0123456789abcdef")
	if !errors.Is(err, ErrInvitationExpired) {
		t.Fatalf("expired consume err = %v; want ErrInvitationExpired", err)
	}
	if _, err := db.Issue(ctx, -time.Second); err == nil {
		t.Fatal("negative TTL was accepted")
	}
	if _, err := db.Issue(ctx, 500*time.Microsecond); err == nil {
		t.Fatal("a TTL under one millisecond was accepted")
	}
	invitations, err := db.ListInvitations(ctx)
	if err != nil || len(invitations) != 1 {
		t.Fatalf("invitations = %+v, %v; want only the expired one", invitations, err)
	}
}

func TestRevocationIsFinal(t *testing.T) {
	db := openTestRegistry(t)
	ctx := context.Background()
	cred := pairTestDevice(t, db, "0123456789abcdef0123456789abcdef")

	if err := db.Revoke(ctx, cred.DeviceID); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Authenticate(ctx, cred.Secret); !errors.Is(err, ErrDeviceRevoked) {
		t.Fatalf("authenticate revoked err = %v; want ErrDeviceRevoked", err)
	}
	if err := db.Authorize(ctx, cred.DeviceID); !errors.Is(err, ErrDeviceRevoked) {
		t.Fatalf("authorize revoked err = %v; want ErrDeviceRevoked", err)
	}

	inv, err := db.Issue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Consume(ctx, inv.Secret, cred.DeviceID); !errors.Is(err, ErrDeviceRevoked) {
		t.Fatalf("re-pair revoked err = %v; want ErrDeviceRevoked", err)
	}
	if _, err := db.Consume(ctx, inv.Secret, "ffffffffffffffffffffffffffffffff"); err != nil {
		t.Fatalf("invitation died with the refused consume: %v", err)
	}

	if err := db.Revoke(ctx, cred.DeviceID); err == nil {
		t.Fatal("re-revocation was silently accepted")
	}
}

func TestActiveDeviceCannotConsumeSecondInvitation(t *testing.T) {
	db := openTestRegistry(t)
	ctx := context.Background()
	deviceID := "0123456789abcdef0123456789abcdef"
	pairTestDevice(t, db, deviceID)

	inv, err := db.Issue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Consume(ctx, inv.Secret, deviceID); !errors.Is(err, ErrDevicePaired) {
		t.Fatalf("second pairing err = %v; want ErrDevicePaired", err)
	}
}

func TestUnknownInputs(t *testing.T) {
	db := openTestRegistry(t)
	ctx := context.Background()

	if _, err := db.Consume(ctx, "no-such-invitation", "0123456789abcdef0123456789abcdef"); !errors.Is(err, ErrInvitationUnknown) {
		t.Fatalf("unknown invitation err = %v; want ErrInvitationUnknown", err)
	}
	if _, err := db.Authenticate(ctx, "no-such-credential"); !errors.Is(err, ErrCredentialUnknown) {
		t.Fatalf("unknown credential err = %v; want ErrCredentialUnknown", err)
	}
	if err := db.Authorize(ctx, "0123456789abcdef0123456789abcdef"); !errors.Is(err, ErrDeviceUnknown) {
		t.Fatalf("unknown device err = %v; want ErrDeviceUnknown", err)
	}
	if err := db.Revoke(ctx, "0123456789abcdef0123456789abcdef"); !errors.Is(err, ErrDeviceUnknown) {
		t.Fatalf("revoke unknown err = %v; want ErrDeviceUnknown", err)
	}
	if _, err := db.Consume(ctx, "x", ""); !errors.Is(err, ErrDeviceUnknown) {
		t.Fatalf("empty device err = %v; want ErrDeviceUnknown", err)
	}
	long := make([]byte, 65)
	for i := range long {
		long[i] = 'a'
	}
	if _, err := db.Consume(ctx, "x", string(long)); !errors.Is(err, ErrDeviceUnknown) {
		t.Fatalf("oversized device err = %v; want ErrDeviceUnknown", err)
	}
}

func TestConsumeRejectsMalformedDeviceIDs(t *testing.T) {
	const hexID = "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct{ name, deviceID string }{
		{"session ID prefix", hexID + ":ohya-synthetic"},
		{"uppercase hex", strings.ToUpper(hexID)},
		{"empty", ""},
		{"33 characters", hexID + "0"},
		{"31 characters", hexID[:31]},
		{"word", "laptop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestRegistry(t)
			ctx := context.Background()
			inv, err := db.Issue(ctx, time.Hour)
			if err != nil {
				t.Fatal(err)
			}

			_, err = db.Consume(ctx, inv.Secret, tc.deviceID)
			if !errors.Is(err, ErrDeviceUnknown) {
				t.Fatalf("Consume err = %v; want ErrDeviceUnknown", err)
			}
			devices, err := db.List(ctx)
			if err != nil || len(devices) != 0 {
				t.Fatalf("devices = %+v, %v; want none", devices, err)
			}
			invitations, err := db.ListInvitations(ctx)
			if err != nil || len(invitations) != 1 || invitations[0].State != "open" || invitations[0].UsedBy != "" {
				t.Fatalf("invitation = %+v, %v; want it open and unused", invitations, err)
			}
			if _, err := db.Consume(ctx, inv.Secret, hexID); err != nil {
				t.Fatalf("the invitation died with the refused pairing: %v", err)
			}
		})
	}
}

func TestConsumeReservedRefusesIDsTheHubUses(t *testing.T) {
	db := openTestRegistry(t)
	ctx := context.Background()
	hubID := "0123456789abcdef0123456789abcdef"
	reserved := func(_ context.Context, deviceID string) (bool, error) { return deviceID == hubID, nil }
	inv, err := db.Issue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	_, err = db.ConsumeReserved(ctx, inv.Secret, hubID, reserved)
	if !errors.Is(err, ErrDeviceReserved) {
		t.Fatalf("pairing as the hub err = %v; want ErrDeviceReserved", err)
	}
	devices, err := db.List(ctx)
	if err != nil || len(devices) != 0 {
		t.Fatalf("devices = %+v, %v; want none", devices, err)
	}
	invitations, err := db.ListInvitations(ctx)
	if err != nil || len(invitations) != 1 || invitations[0].State != "open" || invitations[0].UsedBy != "" {
		t.Fatalf("invitation = %+v, %v; want it open and unused", invitations, err)
	}

	deviceID := "ffffffffffffffffffffffffffffffff"
	cred, err := db.ConsumeReserved(ctx, inv.Secret, deviceID, reserved)
	if err != nil || cred.DeviceID != deviceID {
		t.Fatalf("the invitation died with the refused pairing: %+v, %v", cred, err)
	}
	if paired, err := db.Authenticate(ctx, cred.Secret); err != nil || paired != deviceID {
		t.Fatalf("authenticate = %q, %v; want %q", paired, err, deviceID)
	}
}

func TestConsumeReservedReportsALookupFailure(t *testing.T) {
	db := openTestRegistry(t)
	ctx := context.Background()
	inv, err := db.Issue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	lookup := errors.New("hub database is locked")

	_, err = db.ConsumeReserved(ctx, inv.Secret, "0123456789abcdef0123456789abcdef",
		func(context.Context, string) (bool, error) { return false, lookup })
	if !errors.Is(err, lookup) {
		t.Fatalf("pairing err = %v; want the lookup failure", err)
	}
	devices, err := db.List(ctx)
	if err != nil || len(devices) != 0 {
		t.Fatalf("devices = %+v, %v; want none", devices, err)
	}
	invitations, err := db.ListInvitations(ctx)
	if err != nil || len(invitations) != 1 || invitations[0].State != "open" || invitations[0].UsedBy != "" {
		t.Fatalf("invitation = %+v, %v; want it open and unused", invitations, err)
	}
}

func TestConsumeReservedKeepsTheRegistryVerdicts(t *testing.T) {
	db := openTestRegistry(t)
	ctx := context.Background()
	lookups := 0
	reserved := func(_ context.Context, deviceID string) (bool, error) {
		lookups++
		return true, nil
	}
	revokedID := "0123456789abcdef0123456789abcdef"
	activeID := "abababababababababababababababab"
	freshID := "ffffffffffffffffffffffffffffffff"
	revoked := pairTestDevice(t, db, revokedID)
	if err := db.Revoke(ctx, revoked.DeviceID); err != nil {
		t.Fatal(err)
	}
	pairTestDevice(t, db, activeID)
	inv, err := db.Issue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		secret   string
		deviceID string
		want     error
	}{
		{"unknown invitation", "no-such-invitation", freshID, ErrInvitationUnknown},
		{"revoked device", inv.Secret, revokedID, ErrDeviceRevoked},
		{"active device", inv.Secret, activeID, ErrDevicePaired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.ConsumeReserved(ctx, tc.secret, tc.deviceID, reserved)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v; want %v", err, tc.want)
			}
		})
	}
	if lookups != 0 {
		t.Fatalf("the hub store was consulted %d times for pairings the registry refuses; want 0", lookups)
	}
	invitations, err := db.ListInvitations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var open bool
	for _, got := range invitations {
		if got.ID == inv.ID && got.State == "open" && got.UsedBy == "" {
			open = true
		}
	}
	if !open {
		t.Fatalf("invitation %s was consumed by a pairing the registry refuses: %+v", inv.ID, invitations)
	}
}

func TestConsumeReservedKeepsTheRegistryAvailableDuringTheLookup(t *testing.T) {
	db := openTestRegistry(t)
	ctx := context.Background()
	paired := pairTestDevice(t, db, "0123456789abcdef0123456789abcdef")
	inv, err := db.Issue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	reserved := func(ctx context.Context, deviceID string) (bool, error) {
		if busy := db.writer.Stats().InUse; busy != 0 {
			return false, fmt.Errorf("the registry keeps %d connection busy during the hub store lookup", busy)
		}
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return false, db.Authorize(checkCtx, paired.DeviceID)
	}
	deviceID := "ffffffffffffffffffffffffffffffff"

	cred, err := db.ConsumeReserved(ctx, inv.Secret, deviceID, reserved)
	if err != nil {
		t.Fatalf("pairing while its lookup authorizes another device: %v", err)
	}
	if cred.DeviceID != deviceID {
		t.Fatalf("credential = %+v; want device %s", cred, deviceID)
	}
}

func TestProtectedStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", FileName)
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := db.Issue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("state directory perms = %o; want owner-only", perm)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("registry perms = %o; want no group or other access", perm)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(inv.Secret)) {
		t.Fatal("registry file stores the invitation secret in clear")
	}

	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := db.Consume(ctx, inv.Secret, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(cred.Secret)) {
		t.Fatal("registry file stores the credential secret in clear")
	}
}

func TestPersistenceAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := db.Issue(context.Background(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := db.Consume(context.Background(), inv.Secret, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	deviceID, err := reopened.Authenticate(context.Background(), cred.Secret)
	if err != nil || deviceID != cred.DeviceID {
		t.Fatalf("reopen authenticate = %q, %v; want %q", deviceID, err, cred.DeviceID)
	}
}

func TestWatchRevocations(t *testing.T) {
	db := openTestRegistry(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	first := pairTestDevice(t, db, "0123456789abcdef0123456789abcdef")
	if err := db.Revoke(ctx, first.DeviceID); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var reported []string
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		err := db.WatchRevocations(ctx, 5*time.Millisecond, func(deviceID string) {
			mu.Lock()
			reported = append(reported, deviceID)
			mu.Unlock()
		})
		if err != nil {
			t.Errorf("watch: %v", err)
		}
	}()

	time.Sleep(30 * time.Millisecond)

	second := pairTestDevice(t, db, "ffffffffffffffffffffffffffffffff")
	third := pairTestDevice(t, db, "abababababababababababababababab")
	for _, id := range []string{second.DeviceID, third.DeviceID} {
		if err := db.Revoke(ctx, id); err != nil {
			t.Fatal(err)
		}
	}

	deadline := time.After(5 * time.Second)
	for {
		mu.Lock()
		n := len(reported)
		contains := func(id string) bool {
			for _, r := range reported {
				if r == id {
					return true
				}
			}
			return false
		}
		mu.Unlock()
		if n == 2 && contains(second.DeviceID) && contains(third.DeviceID) {
			break
		}
		select {
		case <-deadline:
			mu.Lock()
			defer mu.Unlock()
			t.Fatalf("watch reported %v; want exactly the two new revocations", reported)
		case <-time.After(2 * time.Millisecond):
		}
	}

	cancel()
	select {
	case <-watchDone:
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not stop with its context")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reported) != 2 {
		t.Fatalf("watch reported %v after stop; want exactly two", reported)
	}
}

func TestSchemaVersionRefusesUnknownDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	plain, err := sql.Open("sqlite3", "file:"+path+"?_journal_mode=WAL&_foreign_keys=on")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	if err := plain.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("a newer registry schema was accepted")
	}
}

func TestOpenRefusesAForeignDatabaseWithoutASchemaVersion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create string
	}{
		{"table", `CREATE TABLE notes (id INTEGER PRIMARY KEY)`},
		{"view", `CREATE VIEW notes AS SELECT 1 AS id`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), FileName)
			foreign, err := sql.Open("sqlite3", dsn(path))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := foreign.Exec(tc.create); err != nil {
				t.Fatal(err)
			}
			if err := foreign.Close(); err != nil {
				t.Fatal(err)
			}

			if reg, err := Open(path); err == nil {
				reg.Close()
				t.Fatal("a database that is not a registry was accepted")
			}

			plain, err := sql.Open("sqlite3", dsn(path))
			if err != nil {
				t.Fatal(err)
			}
			defer plain.Close()
			var version, objects int
			if err := plain.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
				t.Fatal(err)
			}
			if err := plain.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&objects); err != nil {
				t.Fatal(err)
			}
			if version != 0 || objects != 1 {
				t.Fatalf("the refused database changed: schema version %d and %d schema objects; want 0 and 1", version, objects)
			}
		})
	}
}

func TestMigrateV1PreservesDevicesWithoutGrantingInvitePermission(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	legacy, err := sql.Open("sqlite3", "file:"+path+"?_journal_mode=WAL&_foreign_keys=on&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE invitations (
		   id             TEXT PRIMARY KEY,
		   secret_digest  TEXT NOT NULL UNIQUE,
		   state          TEXT NOT NULL CHECK (state IN ('open','used')),
		   used_by        TEXT,
		   expires_at_ms  INTEGER NOT NULL CHECK (expires_at_ms > 0),
		   created_at_ms  INTEGER NOT NULL
		 ) STRICT`,
		`CREATE TABLE devices (
		   device_id         TEXT PRIMARY KEY,
		   state             TEXT NOT NULL CHECK (state IN ('active','revoked')),
		   credential_digest TEXT NOT NULL UNIQUE,
		   paired_via        TEXT NOT NULL REFERENCES invitations(id),
		   paired_at_ms      INTEGER NOT NULL,
		   revoked_at_ms     INTEGER
		 ) STRICT`,
		`INSERT INTO invitations (id, secret_digest, state, used_by, expires_at_ms, created_at_ms)
		 VALUES ('inv1', 'aaa', 'used', 'dev1', 2000000000000, 1000000000000)`,
		`INSERT INTO devices (device_id, state, credential_digest, paired_via, paired_at_ms)
		 VALUES ('dev1', 'active', 'bbb', 'inv1', 1000000000000)`,
		`PRAGMA user_version = 1`,
	} {
		if _, err := legacy.Exec(stmt); err != nil {
			t.Fatalf("seed legacy schema: %v", err)
		}
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	reg, err := Open(path)
	if err != nil {
		t.Fatalf("open v1 registry: %v", err)
	}
	defer reg.Close()
	ctx := context.Background()
	devices, err := reg.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].DeviceID != "dev1" || devices[0].LastPath != "" || devices[0].LastSyncAtMS != 0 || devices[0].CanInvite {
		t.Fatalf("migrated list = %+v; want dev1 with no last sync or invite permission", devices)
	}
	if err := reg.RecordSync(ctx, "dev1", "relay", 1765400000000); err != nil {
		t.Fatal(err)
	}
	if err := reg.RecordSync(ctx, "absent", "direct", 1); err != nil {
		t.Fatalf("record for an unknown device must not fail: %v", err)
	}
	devices, err = reg.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].LastPath != "relay" || devices[0].LastSyncAtMS != 1765400000000 {
		t.Fatalf("list after record = %+v; want the recorded path and time", devices)
	}
}

func TestConcurrentOpenInitializesRegistryOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	plain, err := sql.Open("sqlite3", dsn(path))
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if err := plain.Ping(); err != nil {
		t.Fatal(err)
	}
	const openers = 12
	start := make(chan struct{})
	results := make(chan error, openers)
	for range openers {
		go func() {
			<-start
			db, err := Open(path)
			if err == nil {
				err = db.Close()
			}
			results <- err
		}()
	}
	close(start)
	for range openers {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	var version int
	if err := plain.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("registry version = %d, %v; want %d", version, err, schemaVersion)
	}
}
