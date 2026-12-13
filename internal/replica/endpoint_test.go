package replica

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSyncRecordsTheEndpointItUsed(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	fakeSrv, first := newFakeReplicaServer(t, "hub-endpoint", "tok", 8)
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if err := fakeSrv.publish(ctx, primaryPath, false, t0.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := Enroll(dir, first.URL, "hub-endpoint", "tok"); err != nil {
		t.Fatal(err)
	}
	if res, err := Sync(ctx, SyncOptions{Dir: dir}); err != nil || res.Action != "seeded" {
		t.Fatalf("seed sync = (%+v, %v)", res, err)
	}

	second := httptest.NewServer(http.HandlerFunc(fakeSrv.serveHTTP))
	t.Cleanup(second.Close)
	first.Close()
	if err := Enroll(dir, second.URL, "hub-endpoint", "tok"); err != nil {
		t.Fatal(err)
	}
	res, err := Sync(ctx, SyncOptions{Dir: dir})
	if err != nil || res.Action != "up_to_date" {
		t.Fatalf("sync after the enrollment at the new address = (%+v, %v)", res, err)
	}
	st, err := LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.State.EndpointURL != second.URL || st.EndpointURL != second.URL {
		t.Fatalf("endpoint of the result and of the state = %q and %q; want %q, the address that served the sync", res.State.EndpointURL, st.EndpointURL, second.URL)
	}

	if _, err := primaryDB.Exec(`INSERT INTO events VALUES ('e2', 'beta after the move')`); err != nil {
		t.Fatal(err)
	}
	if err := fakeSrv.publish(ctx, primaryPath, false, t0.Add(10*time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	res, err = Sync(ctx, SyncOptions{Dir: dir})
	if err != nil || res.Action != "updated" {
		t.Fatalf("delta sync = (%+v, %v)", res, err)
	}
	st, err = LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.State.EndpointURL != second.URL || st.EndpointURL != second.URL {
		t.Fatalf("endpoint after deltas of the result and of the state = %q and %q; want %q", res.State.EndpointURL, st.EndpointURL, second.URL)
	}
}
