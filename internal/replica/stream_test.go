package replica

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

type memoryUse struct {
	allocated uint64
	peakHeap  uint64
}

func measureBy(run func()) memoryUse {
	percent := debug.SetGCPercent(10)
	defer debug.SetGCPercent(percent)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	stop := make(chan struct{})
	peaks := make(chan uint64, 1)
	go func() {
		var m runtime.MemStats
		peak := before.HeapAlloc
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				runtime.ReadMemStats(&m)
				peaks <- max(peak, m.HeapAlloc)
				return
			case <-ticker.C:
				runtime.ReadMemStats(&m)
				peak = max(peak, m.HeapAlloc)
			}
		}
	}()
	run()
	close(stop)
	peak := <-peaks
	runtime.ReadMemStats(&after)
	return memoryUse{allocated: after.TotalAlloc - before.TotalAlloc, peakHeap: max(peak, after.HeapAlloc) - before.HeapAlloc}
}

func (f *fakeReplicaServer) withLock(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func addBlob(t *testing.T, db *sql.DB, mib int) {
	t.Helper()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS blobs (id INTEGER PRIMARY KEY, data BLOB)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO blobs (data) VALUES (randomblob(?))`, mib<<20); err != nil {
		t.Fatal(err)
	}
}

func enrolledDir(t *testing.T, ts *httptest.Server, hubID, token string) string {
	t.Helper()
	dir := t.TempDir()
	if err := Enroll(dir, ts.URL, hubID, token); err != nil {
		t.Fatal(err)
	}
	return dir
}

func mustSync(t *testing.T, ctx context.Context, opts SyncOptions, action string) SyncResult {
	t.Helper()
	res, err := Sync(ctx, opts)
	if err != nil || res.Action != action {
		t.Fatalf("sync = (%+v, %v), want action %s", res, err, action)
	}
	return res
}

func addEvent(t *testing.T, db *sql.DB, id, body string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO events VALUES (?, ?)`, id, body); err != nil {
		t.Fatal(err)
	}
}

func writeStateField(t *testing.T, dir, name string, value string) {
	t.Helper()
	raw, err := os.ReadFile(StatePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if value == "" {
		delete(fields, name)
	} else {
		fields[name] = json.RawMessage(value)
	}
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(StatePath(dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireGone(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Stat(name); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s is still there (err = %v)", filepath.Base(name), err)
		}
	}
}

func TestSyncStreamsTheSeed(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	addBlob(t, primaryDB, 48)
	srv, ts := newFakeReplicaServer(t, "hub-stream-seed", "tok", 64)
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	dir := enrolledDir(t, ts, "hub-stream-seed", "tok")

	var res SyncResult
	use := measureBy(func() {
		var err error
		res, err = Sync(ctx, SyncOptions{Dir: dir})
		if err != nil || res.Action != "seeded" {
			t.Fatalf("sync = (%+v, %v)", res, err)
		}
	})
	dbBytes := int64(len(srv.prevHashes)) * int64(srv.pageSize)
	sum, err := FileSHA256(DBPath(dir))
	if err != nil || sum != srv.dbSHA || res.State.DBSHA256 != srv.dbSHA {
		t.Fatalf("digest of the replica = %s, of the state = %s, of the server = %s, err = %v",
			sum, res.State.DBSHA256, srv.dbSHA, err)
	}
	if dbBytes < 48<<20 {
		t.Fatalf("the fixture has %d bytes", dbBytes)
	}
	t.Logf("seed: database %d MiB, compressed %d MiB, allocated %d MiB, peak heap %d MiB",
		dbBytes>>20, len(srv.seedComp)>>20, use.allocated>>20, use.peakHeap>>20)
	if use.peakHeap > 32<<20 {
		t.Fatalf("a seed of %d MiB keeps %d MiB of heap", dbBytes>>20, use.peakHeap>>20)
	}
}

func TestSyncStreamsTheDeltaResponses(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-stream-deltas", "tok", 64)
	dir := enrolledDir(t, ts, "hub-stream-deltas", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")

	const deltas, blobMiB = 8, 2
	for i := 0; i < deltas; i++ {
		addBlob(t, primaryDB, blobMiB)
		if err := srv.publish(ctx, primaryPath, false, int64(2000+i)); err != nil {
			t.Fatal(err)
		}
	}
	srv.withLock(func() {
		srv.responseCap, srv.deltasLast = 3, true
		if small := len(srv.deltas[0].Compressed); small < blobMiB<<20 {
			t.Fatalf("the first delta has %d bytes", small)
		}
	})

	publishes := 0
	var res SyncResult
	use := measureBy(func() {
		var err error
		res, err = Sync(ctx, SyncOptions{Dir: dir, HookBeforeStatePublish: func() error {
			publishes++
			return nil
		}})
		if err != nil {
			t.Fatalf("sync: %v", err)
		}
	})
	if res.Action != "updated" || res.DeltasApplied != deltas || res.State.AppliedPosition != 1+deltas || publishes != 1 {
		t.Fatalf("sync = (%+v), publishes = %d", res, publishes)
	}
	srv.withLock(func() {
		if srv.deltaReplies != 4 {
			t.Fatalf("the client read %d responses, want 4", srv.deltaReplies)
		}
	})
	t.Logf("deltas: %d deltas of %d MiB in 3 responses, allocated %d MiB, peak heap %d MiB",
		deltas, blobMiB, use.allocated>>20, use.peakHeap>>20)
	if use.peakHeap > 48<<20 {
		t.Fatalf("8 deltas keep %d MiB of heap", use.peakHeap>>20)
	}
}

func TestSyncHoldsOneLargeDelta(t *testing.T) {
	cases := []struct {
		mib   int
		limit uint64
	}{
		{24, 160 << 20},
		{31, 176 << 20},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%d MiB", c.mib), func(t *testing.T) {
			ctx := context.Background()
			primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
			srv, ts := newFakeReplicaServer(t, "hub-large-delta", "tok", 64)
			dir := enrolledDir(t, ts, "hub-large-delta", "tok")
			if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
				t.Fatal(err)
			}
			mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
			addBlob(t, primaryDB, c.mib)
			if err := srv.publish(ctx, primaryPath, false, 2000); err != nil {
				t.Fatal(err)
			}
			srv.withLock(func() { srv.deltasLast = true })

			var res SyncResult
			use := measureBy(func() {
				var err error
				res, err = Sync(ctx, SyncOptions{Dir: dir})
				if err != nil {
					t.Fatalf("sync: %v", err)
				}
			})
			if res.Action != "updated" || res.DeltasApplied != 1 {
				t.Fatalf("sync = (%+v)", res)
			}
			srv.withLock(func() {
				t.Logf("delta: %d MiB compressed, allocated %d MiB, peak heap %d MiB",
					len(srv.deltas[0].Compressed)>>20, use.allocated>>20, use.peakHeap>>20)
			})
			if use.peakHeap > c.limit {
				t.Fatalf("a delta of %d MiB keeps %d MiB of heap", c.mib, use.peakHeap>>20)
			}
		})
	}
}

func TestSyncCompletesAnInterruptedPublishWithoutASeed(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-pending", "tok", 8)
	dir := enrolledDir(t, ts, "hub-pending", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	addEvent(t, primaryDB, "e2", "pending gamma")
	if err := srv.publish(ctx, primaryPath, false, 2000); err != nil {
		t.Fatal(err)
	}

	stopped := errors.New("the process stopped between the two files")
	_, err := Sync(ctx, SyncOptions{Dir: dir, HookBeforeStatePublish: func() error { return stopped }})
	if !errors.Is(err, stopped) {
		t.Fatalf("err = %v, want the stop", err)
	}
	if _, err := os.Stat(nextStatePath(dir)); err != nil {
		t.Fatalf("no pending state after the stop: %v", err)
	}
	if st, err := LoadState(dir); err != nil || st.AppliedPosition != 1 {
		t.Fatalf("state after the stop = (%+v, %v)", st, err)
	}
	if got := queryReplicaCount(t, dir, "pending"); got != 1 {
		t.Fatalf("the published database has %d rows of the new position, want 1", got)
	}

	res := mustSync(t, ctx, SyncOptions{Dir: dir}, "up_to_date")
	if res.State.AppliedPosition != 2 {
		t.Fatalf("position after the recovery = %d, want 2", res.State.AppliedPosition)
	}
	srv.withLock(func() {
		if srv.seedRequests != 1 {
			t.Fatalf("the client asked %d times for the seed, want 1", srv.seedRequests)
		}
	})
	requireGone(t, nextStatePath(dir))
}

func TestSyncDropsAPendingStateOfAnotherFile(t *testing.T) {
	ctx := context.Background()
	_, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-foreign-pending", "tok", 8)
	dir := enrolledDir(t, ts, "hub-foreign-pending", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	info, err := os.Stat(DBPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := identityOf(info)
	staged := State{HubID: "hub-foreign-pending", Generation: 1, AppliedPosition: 99,
		DBBytes: info.Size(), DBMTimeNS: info.ModTime().UnixNano()}
	cases := map[string]struct {
		file DBFileID
		size int64
		time int64
	}{
		"another identity": {file: DBFileID{Dev: 1 << 40, Ino: 1 << 40}, size: staged.DBBytes, time: staged.DBMTimeNS},
		"another size":     {file: id, size: staged.DBBytes + 1, time: staged.DBMTimeNS},
		"another time":     {file: id, size: staged.DBBytes, time: staged.DBMTimeNS + 1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			staged.DBBytes, staged.DBMTimeNS = c.size, c.time
			if err := writePendingState(dir, staged, c.file); err != nil {
				t.Fatal(err)
			}
			res := mustSync(t, ctx, SyncOptions{Dir: dir}, "up_to_date")
			if res.State.AppliedPosition != 1 {
				t.Fatalf("position = %d, want 1", res.State.AppliedPosition)
			}
			requireGone(t, nextStatePath(dir))
		})
	}
}

func TestSyncChecksTheFileBySizeAndTime(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-file-check", "tok", 8)
	dir := enrolledDir(t, ts, "hub-file-check", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")

	st, err := LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(DBPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if st.DBBytes != info.Size() || st.DBMTimeNS != info.ModTime().UnixNano() {
		t.Fatalf("state has size %d and time %d, file has %d and %d",
			st.DBBytes, st.DBMTimeNS, info.Size(), info.ModTime().UnixNano())
	}

	writeStateField(t, dir, "db_bytes", "")
	writeStateField(t, dir, "db_mtime_ns", "")
	mustSync(t, ctx, SyncOptions{Dir: dir}, "up_to_date")
	if st, err = LoadState(dir); err != nil || st.DBBytes != info.Size() || st.DBMTimeNS != info.ModTime().UnixNano() {
		t.Fatalf("a state without the two fields got size %d and time %d (err = %v)", st.DBBytes, st.DBMTimeNS, err)
	}

	writeStateField(t, dir, "db_sha256", `"`+strings.Repeat("0", 64)+`"`)
	mustSync(t, ctx, SyncOptions{Dir: dir}, "up_to_date")

	mustSync(t, ctx, SyncOptions{Dir: dir}, "up_to_date")
	if err := os.Truncate(DBPath(dir), info.Size()-4096); err != nil {
		t.Fatal(err)
	}
	res := mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	if res.Reason != "file_changed" || res.State.DBSHA256 != srv.dbSHA {
		t.Fatalf("sync after a shorter file = (%+v)", res)
	}

	f, err := os.OpenFile(DBPath(dir), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	var one [1]byte
	if _, err := f.ReadAt(one[:], 8192); err != nil {
		t.Fatal(err)
	}
	one[0] ^= 0xff
	if _, err := f.WriteAt(one[:], 8192); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(DBPath(dir), later, later); err != nil {
		t.Fatal(err)
	}
	if res = mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded"); res.Reason != "file_changed" {
		t.Fatalf("sync after a changed byte = (%+v)", res)
	}
	if got := queryReplicaCount(t, dir, "alpha"); got != 1 {
		t.Fatalf("the seeded replica has %d rows, want 1", got)
	}
	addEvent(t, primaryDB, "e2", "after the check")
	if err := srv.publish(ctx, primaryPath, false, 2000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "updated")
}

func TestSyncSeedsAgainWhenADigestDoesNotMatch(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-digest", "tok", 8)
	dir := enrolledDir(t, ts, "hub-digest", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	addEvent(t, primaryDB, "e2", "digest sigma")
	if err := srv.publish(ctx, primaryPath, false, 2000); err != nil {
		t.Fatal(err)
	}
	srv.withLock(func() { srv.deltas[0].DBSHA256 = strings.Repeat("a", 64) })

	publishes := 0
	res, err := Sync(ctx, SyncOptions{Dir: dir, HookBeforeStatePublish: func() error {
		publishes++
		return nil
	}})
	if err != nil || res.Action != "reseeded" || res.Reason != "digest_mismatch" {
		t.Fatalf("sync = (%+v, %v)", res, err)
	}
	if publishes != 1 || res.State.AppliedPosition != 2 || res.State.DBSHA256 != srv.dbSHA {
		t.Fatalf("sync = (%+v), publishes = %d", res, publishes)
	}
	if got := queryReplicaCount(t, dir, "digest"); got != 1 {
		t.Fatalf("the replica has %d rows of the new position, want 1", got)
	}
	srv.withLock(func() {
		if srv.seedRequests != 2 {
			t.Fatalf("the client asked %d times for the seed, want 2", srv.seedRequests)
		}
	})
}

func TestSyncStopsWhenThePayloadOfADeltaDoesNotMatch(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-payload", "tok", 8)
	dir := enrolledDir(t, ts, "hub-payload", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	addEvent(t, primaryDB, "e2", "payload sigma")
	if err := srv.publish(ctx, primaryPath, false, 2000); err != nil {
		t.Fatal(err)
	}
	srv.withLock(func() { srv.deltas[0].PayloadSHA256 = strings.Repeat("b", 64) })

	_, err := Sync(ctx, SyncOptions{Dir: dir})
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("err = %v, want a mismatch of the payload", err)
	}
	if st, err := LoadState(dir); err != nil || st.AppliedPosition != 1 {
		t.Fatalf("state = (%+v, %v)", st, err)
	}
	if got := queryReplicaCount(t, dir, "payload"); got != 0 {
		t.Fatalf("the replica has %d rows of the new position, want 0", got)
	}
	requireGone(t, DBPath(dir)+stagingSuffix, nextStatePath(dir))
}

func TestSyncStopsOnABadHuffmanWeightTable(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-bad-weights", "tok", 8)
	dir := enrolledDir(t, ts, "hub-bad-weights", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	addEvent(t, primaryDB, "e2", "weights sigma")
	if err := srv.publish(ctx, primaryPath, false, 2000); err != nil {
		t.Fatal(err)
	}
	frame, err := os.ReadFile("../hubsync/testdata/zstd-bad-weights-frame.bin")
	if err != nil {
		t.Fatal(err)
	}
	srv.withLock(func() { srv.deltas[0].Compressed = frame })

	_, err = Sync(ctx, SyncOptions{Dir: dir})
	if err == nil || !strings.Contains(err.Error(), "weights") {
		t.Fatalf("err = %v, want a decompression error for the delta", err)
	}
	if st, err := LoadState(dir); err != nil || st.AppliedPosition != 1 {
		t.Fatalf("state = (%+v, %v)", st, err)
	}
	if got := queryReplicaCount(t, dir, "weights"); got != 0 {
		t.Fatalf("the replica has %d rows of the new position, want 0", got)
	}
	requireGone(t, DBPath(dir)+stagingSuffix, nextStatePath(dir))
}

func TestSyncReportsTheCodeOfTheServer(t *testing.T) {
	ctx := context.Background()
	_, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-code", "tok", 8)
	dir := enrolledDir(t, ts, "hub-code", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")

	srv.beforeServe = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/deltas") {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGone)
		_, _ = io.WriteString(w, `{"error":{"code":"delta_history_expired","message":"retained from base 5"}}`)
		return true
	}
	if res := mustSync(t, ctx, SyncOptions{Dir: dir}, "reseeded"); res.Reason != "delta_history_expired" {
		t.Fatalf("reason = %q, want delta_history_expired", res.Reason)
	}

	srv.beforeServe = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/deltas") {
			return false
		}
		w.WriteHeader(http.StatusConflict)
		return true
	}
	if res := mustSync(t, ctx, SyncOptions{Dir: dir}, "reseeded"); res.Reason != "status_409" {
		t.Fatalf("reason = %q, want status_409", res.Reason)
	}
}

func TestSyncWaitsWhileTheServerPreparesTheSeed(t *testing.T) {
	ctx := context.Background()
	_, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-wait", "tok", 8)
	dir := enrolledDir(t, ts, "hub-wait", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}

	pending := atomic.Int32{}
	pending.Store(1)
	srv.beforeServe = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/seed") || pending.Add(-1) < 0 {
			return false
		}
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"code":"seed_refresh_pending","message":"replica seed refresh is pending"}}`)
		return true
	}
	var waits []time.Duration
	mustSync(t, ctx, SyncOptions{Dir: dir, OnSeedWait: func(wait time.Duration) { waits = append(waits, wait) }}, "seeded")
	if len(waits) != 1 || waits[0] != time.Second {
		t.Fatalf("waits = %v, want one wait of 1 s", waits)
	}
	srv.withLock(func() {
		if srv.seedRequests != 1 {
			t.Fatalf("the handler of the seed ran %d times, want 1", srv.seedRequests)
		}
	})
}

func TestSyncStopsWhenTheSeedStaysPending(t *testing.T) {
	srv, ts := newFakeReplicaServer(t, "hub-pending", "tok", 8)
	dir := enrolledDir(t, ts, "hub-pending", "tok")
	answers := 0
	srv.beforeServe = func(w http.ResponseWriter, r *http.Request) bool {
		srv.mu.Lock()
		answers++
		srv.mu.Unlock()
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	old := seedWaitTotal
	seedWaitTotal = 200 * time.Millisecond
	defer func() { seedWaitTotal = old }()
	var waits int
	_, err := Sync(context.Background(), SyncOptions{Dir: dir, OnSeedWait: func(time.Duration) { waits++ }})
	if !errors.Is(err, ErrSeedPending) {
		t.Fatalf("err = %v, want ErrSeedPending", err)
	}
	srv.withLock(func() {
		if answers != 1 || waits != 0 {
			t.Fatalf("the sync asked %d times and waited %d times, want 1 and 0", answers, waits)
		}
	})
	requireGone(t, StatePath(dir), DBPath(dir), DBPath(dir)+stagingSuffix, filepath.Join(dir, answerFile))
}

func TestSyncFailsWhenTheServerSendsNothing(t *testing.T) {
	old := stallLimit
	stallLimit = 150 * time.Millisecond
	defer func() { stallLimit = old }()
	cases := map[string]func(w http.ResponseWriter, r *http.Request){
		"no header": func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		},
		"a header and no byte": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		},
		"some bytes and no end": func(w http.ResponseWriter, r *http.Request) {
			enc, _ := zstd.NewWriter(nil)
			comp := enc.EncodeAll([]byte("a part of the seed"), nil)
			enc.Close()
			_, _ = w.Write(comp[:len(comp)/2])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		},
	}
	for name, stall := range cases {
		t.Run(name, func(t *testing.T) {
			srv, ts := newFakeReplicaServer(t, "hub-stall", "tok", 8)
			dir := enrolledDir(t, ts, "hub-stall", "tok")
			srv.beforeServe = func(w http.ResponseWriter, r *http.Request) bool {
				stall(w, r)
				return true
			}
			began := time.Now()
			_, err := Sync(context.Background(), SyncOptions{Dir: dir})
			if !errors.Is(err, ErrStalled) {
				t.Fatalf("err = %v, want ErrStalled", err)
			}
			if took := time.Since(began); took > 10*time.Second {
				t.Fatalf("the sync needed %s to notice the stall", took)
			}
			requireGone(t, StatePath(dir), DBPath(dir), DBPath(dir)+stagingSuffix, nextStatePath(dir), filepath.Join(dir, answerFile))
		})
	}
}

func TestSyncStopsOnCancel(t *testing.T) {
	_, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-cancel", "tok", 8)
	dir := enrolledDir(t, ts, "hub-cancel", "tok")
	if err := srv.publish(context.Background(), primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	wrote := make(chan struct{})
	srv.beforeServe = func(w http.ResponseWriter, r *http.Request) bool {
		srv.mu.Lock()
		part := append([]byte(nil), srv.seedComp[:len(srv.seedComp)/2]...)
		srv.mu.Unlock()
		w.Header().Set("X-DB-SHA256", srv.dbSHA)
		_, _ = w.Write(part)
		w.(http.Flusher).Flush()
		close(wrote)
		<-r.Context().Done()
		return true
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-wrote
		cancel()
	}()

	_, err := Sync(ctx, SyncOptions{Dir: dir})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	requireGone(t, StatePath(dir), DBPath(dir), DBPath(dir)+stagingSuffix, nextStatePath(dir), filepath.Join(dir, answerFile))
}

func TestSyncStopsWhenTheDiskRunsFull(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-disk", "tok", 8)
	dir := enrolledDir(t, ts, "hub-disk", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	old := spaceReserve
	t.Cleanup(func() { spaceReserve = old })
	spaceReserve = 1 << 50
	if _, err := Sync(ctx, SyncOptions{Dir: dir}); !errors.Is(err, ErrDiskSpace) {
		t.Fatalf("err = %v, want ErrDiskSpace", err)
	}
	requireGone(t, StatePath(dir), DBPath(dir), DBPath(dir)+stagingSuffix)

	spaceReserve = old
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	addEvent(t, primaryDB, "e2", "disk sigma")
	if err := srv.publish(ctx, primaryPath, false, 2000); err != nil {
		t.Fatal(err)
	}
	spaceReserve = 1 << 50
	if _, err := Sync(ctx, SyncOptions{Dir: dir}); !errors.Is(err, ErrDiskSpace) {
		t.Fatalf("err = %v, want ErrDiskSpace", err)
	}
	spaceReserve = old
	if st, err := LoadState(dir); err != nil || st.AppliedPosition != 1 {
		t.Fatalf("state = (%+v, %v)", st, err)
	}
	if got := queryReplicaCount(t, dir, "disk"); got != 0 {
		t.Fatalf("the replica has %d rows of the new position, want 0", got)
	}
	requireGone(t, DBPath(dir)+stagingSuffix, nextStatePath(dir), filepath.Join(dir, answerFile))
}

func TestSyncCopiesTheDatabaseAfterItReadsAnAnswer(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-copy-after-answer", "tok", 8)
	dir := enrolledDir(t, ts, "hub-copy-after-answer", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	addEvent(t, primaryDB, "e2", "copy after the answer")
	if err := srv.publish(ctx, primaryPath, false, 2000); err != nil {
		t.Fatal(err)
	}
	staging := DBPath(dir) + stagingSuffix
	copied := make(chan bool, 1)
	srv.withLock(func() {
		srv.deltasLast = true
		srv.afterFirstDelta = func() {
			deadline := time.Now().Add(500 * time.Millisecond)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(staging); err == nil {
					copied <- true
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
			copied <- false
		}
	})

	res, err := Sync(ctx, SyncOptions{Dir: dir})
	if err != nil || res.Action != "updated" || res.DeltasApplied != 1 || res.State.AppliedPosition != 2 {
		t.Fatalf("sync = (%+v, %v)", res, err)
	}
	if <-copied {
		t.Fatal("the sync copied the database while the server was still sending the answer")
	}
	if got := queryReplicaCount(t, dir, "copy after the answer"); got != 1 {
		t.Fatalf("the replica has %d rows of the new position, want 1", got)
	}
	requireGone(t, staging, filepath.Join(dir, answerFile))
}

type canceledDuringCopy struct {
	context.Context
	staging string
}

func (c canceledDuringCopy) Err() error {
	if _, err := os.Stat(c.staging); err == nil {
		return context.Canceled
	}
	return nil
}

func TestSyncStopsOnCancelDuringTheCopy(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-cancel-copy", "tok", 8)
	dir := enrolledDir(t, ts, "hub-cancel-copy", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	addEvent(t, primaryDB, "e2", "cancel during the copy")
	if err := srv.publish(ctx, primaryPath, false, 2000); err != nil {
		t.Fatal(err)
	}

	_, err := Sync(canceledDuringCopy{Context: ctx, staging: DBPath(dir) + stagingSuffix}, SyncOptions{Dir: dir})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("sync = %v, want context.Canceled", err)
	}
	requireGone(t, DBPath(dir)+stagingSuffix, filepath.Join(dir, answerFile), nextStatePath(dir))
	if st, err := LoadState(dir); err != nil || st.AppliedPosition != 1 {
		t.Fatalf("state after the interrupt = (%+v, %v), want position 1", st, err)
	}
	res := mustSync(t, ctx, SyncOptions{Dir: dir}, "updated")
	if res.DeltasApplied != 1 || res.State.AppliedPosition != 2 {
		t.Fatalf("sync after the interrupt = (%+v)", res)
	}
}

func TestSyncAppliesALimitedNumberOfResponses(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-limit", "tok", 64)
	dir := enrolledDir(t, ts, "hub-limit", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	for i := 0; i < 5; i++ {
		addEvent(t, primaryDB, fmt.Sprintf("lim%d", i), fmt.Sprintf("limit %d", i))
		if err := srv.publish(ctx, primaryPath, false, int64(2000+i)); err != nil {
			t.Fatal(err)
		}
	}
	srv.withLock(func() { srv.responseCap = 1 })
	old := maxDeltaResponses
	maxDeltaResponses = 2
	defer func() { maxDeltaResponses = old }()

	for i, want := range []struct {
		applied  int
		position uint64
	}{{2, 3}, {2, 5}, {1, 6}} {
		res := mustSync(t, ctx, SyncOptions{Dir: dir}, "updated")
		if res.DeltasApplied != want.applied || res.State.AppliedPosition != want.position {
			t.Fatalf("sync %d = (%+v), want %d deltas and position %d", i, res, want.applied, want.position)
		}
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "up_to_date")
}

func TestSyncRemovesAStagingFileOfAnInterruptedSync(t *testing.T) {
	ctx := context.Background()
	_, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-stale-staging", "tok", 8)
	dir := enrolledDir(t, ts, "hub-stale-staging", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	stale := DBPath(dir) + stagingSuffix
	if err := os.WriteFile(stale, []byte("the rest of an interrupted seed"), 0o600); err != nil {
		t.Fatal(err)
	}

	mustSync(t, ctx, SyncOptions{Dir: dir}, "up_to_date")
	requireGone(t, stale)
}

func TestSyncRefusesASecondSyncInProgress(t *testing.T) {
	ctx := context.Background()
	_, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-lock", "tok", 8)
	dir := enrolledDir(t, ts, "hub-lock", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	srv.withLock(func() {
		srv.onSeedHook = func() {
			close(entered)
			<-release
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := Sync(ctx, SyncOptions{Dir: dir})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the first sync did not ask for the seed")
	}
	if _, err := Sync(ctx, SyncOptions{Dir: dir}); !errors.Is(err, ErrSyncInProgress) {
		t.Fatalf("a second sync = %v, want ErrSyncInProgress", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("the first sync = %v", err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "up_to_date")
}

func TestSyncSeedsWhenTheFileIsMissing(t *testing.T) {
	ctx := context.Background()
	_, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-missing-file", "tok", 8)
	dir := enrolledDir(t, ts, "hub-missing-file", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	if err := os.Remove(DBPath(dir)); err != nil {
		t.Fatal(err)
	}
	res := mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	if res.Reason != "file_missing" || res.State.DBSHA256 != srv.dbSHA {
		t.Fatalf("sync after the removed file = (%+v)", res)
	}
}

type deltaPage struct {
	no   int64
	data []byte
}

func buildDelta(t *testing.T, pageCount int64, pages []deltaPage) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString(deltaMagic)
	buf.Write(binary.BigEndian.AppendUint64(nil, 1))
	buf.Write(binary.BigEndian.AppendUint64(nil, 1))
	buf.Write(binary.BigEndian.AppendUint64(nil, 2))
	buf.Write(binary.BigEndian.AppendUint32(nil, 4096))
	buf.Write(binary.BigEndian.AppendUint64(nil, uint64(pageCount)))
	buf.Write(binary.BigEndian.AppendUint64(nil, uint64(len(pages))))
	for _, p := range pages {
		buf.Write(binary.BigEndian.AppendUint64(nil, uint64(p.no)))
		buf.Write(p.data)
	}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	comp := enc.EncodeAll(buf.Bytes(), nil)
	enc.Close()
	return comp
}

func TestApplyPageDeltaChecksTheSpaceForGrowth(t *testing.T) {
	dir := t.TempDir()
	f, err := os.OpenFile(filepath.Join(dir, "pages.db"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(make([]byte, 2*4096)); err != nil {
		t.Fatal(err)
	}
	dec, err := newDecoder()
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	pages := []deltaPage{{no: 3, data: bytes.Repeat([]byte{0x33}, 4096)}, {no: 5, data: bytes.Repeat([]byte{0x55}, 4096)}}
	delta := buildDelta(t, 6, pages)
	guard := &spaceGuard{dir: dir, next: guardStep}

	old := spaceReserve
	t.Cleanup(func() { spaceReserve = old })
	spaceReserve = 1 << 50
	_, err = applyPageDelta(f, dec, bytes.NewReader(delta), 1, 1, guard)
	spaceReserve = old
	if !errors.Is(err, ErrDiskSpace) {
		t.Fatalf("a delta that grows the file = %v, want ErrDiskSpace", err)
	}
	if info, err := f.Stat(); err != nil || info.Size() != 2*4096 {
		t.Fatalf("the file has %d bytes after the refusal (err = %v), want 8192", info.Size(), err)
	}

	hdr, err := applyPageDelta(f, dec, bytes.NewReader(delta), 1, 1, guard)
	if err != nil || hdr.PageCount != 6 || hdr.DiffCount != 2 {
		t.Fatalf("applyPageDelta = (%+v, %v)", hdr, err)
	}
	if info, err := f.Stat(); err != nil || info.Size() != 6*4096 {
		t.Fatalf("the file has %d bytes after the delta (err = %v), want 24576", info.Size(), err)
	}
	for _, p := range pages {
		got := make([]byte, 4096)
		if _, err := f.ReadAt(got, p.no*4096); err != nil || !bytes.Equal(got, p.data) {
			t.Fatalf("page %d was not written (err = %v)", p.no, err)
		}
	}
}

func TestApplyPageDeltaRefusesASizeThatDoesNotFit(t *testing.T) {
	dir := t.TempDir()
	f, err := os.OpenFile(filepath.Join(dir, "pages.db"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(make([]byte, 2*4096)); err != nil {
		t.Fatal(err)
	}
	dec, err := newDecoder()
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	guard := &spaceGuard{dir: dir, next: guardStep}
	old := spaceReserve
	spaceReserve = 1 << 50
	t.Cleanup(func() { spaceReserve = old })

	const pageSize = 4096
	const largest = math.MaxInt64 / pageSize
	cases := []struct {
		name      string
		pageCount int64
		want      error
	}{
		{"a page count whose product wraps to zero", 1 << 52, errMalformedDimensions},
		{"a page count whose product wraps to a negative size", largest + 1, errMalformedDimensions},
		{"the largest page count whose product fits", largest, ErrDiskSpace},
		{"a large page count whose product fits", 1 << 32, ErrDiskSpace},
	}
	for _, tc := range cases {
		delta := buildDelta(t, tc.pageCount, nil)
		_, err := applyPageDelta(f, dec, bytes.NewReader(delta), 1, 1, guard)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: PageCount %d: err = %v, want %v", tc.name, tc.pageCount, err, tc.want)
		}
		info, statErr := f.Stat()
		if statErr != nil {
			t.Fatal(statErr)
		}
		if info.Size() != 2*pageSize {
			t.Fatalf("%s: the file has %d bytes after the refusal, want %d", tc.name, info.Size(), 2*pageSize)
		}
	}
}

func TestPageBytesRefusesAProductThatDoesNotFit(t *testing.T) {
	for _, pageSize := range []int{512, 4096, 65536} {
		largest := math.MaxInt64 / int64(pageSize)
		got, err := pageBytes(largest, pageSize)
		if want := largest * int64(pageSize); err != nil || got != want {
			t.Fatalf("pageBytes(%d, %d) = (%d, %v), want %d", largest, pageSize, got, err, want)
		}
		if _, err := pageBytes(largest+1, pageSize); err == nil {
			t.Fatalf("pageBytes(%d, %d) passed, want a refusal", largest+1, pageSize)
		}
	}
}

const deltasLastResponse = `{"hub_id":"hub-1","generation":3,"format_version":1,"schema_version":7,"from_position":4,"to_position":6,"deltas":[` +
	`{"base_position":4,"position":5,"committed_at_ms":10,"payload_sha256":"aa","payload_bytes":12,"db_sha256":"bb","delta_b64":"QQ=="},` +
	`{"base_position":5,"position":6,"committed_at_ms":0,"payload_sha256":"cc","payload_bytes":3,"db_sha256":"","delta_b64":"Qg=="}]}`

const deltasFirstResponse = `{"deltas":[{"delta_b64":"QQ==","db_sha256":"bb","payload_sha256":"aa","committed_at_ms":10,"position":5,"base_position":4},` +
	`{"delta_b64":"Qg==","db_sha256":"","payload_sha256":"cc","committed_at_ms":0,"position":6,"base_position":5}],` +
	`"format_version":1,"from_position":4,"generation":3,"hub_id":"hub-1","schema_version":7,"to_position":6}`

func TestDecodeDeltasReadsEachOrder(t *testing.T) {
	type wantDelta struct {
		base, position uint64
		committed      int64
		payload, db    string
		b64            string
	}
	interrupted := errors.New("stop after the first delta")
	cases := []struct {
		name   string
		body   string
		env    deltaEnvelope
		deltas []wantDelta
		calls  int
		err    error
	}{
		{name: "deltas last", body: deltasLastResponse, env: deltaEnvelope{HubID: "hub-1", Generation: 3, FormatVersion: 1, SchemaVersion: 7},
			deltas: []wantDelta{{4, 5, 10, "aa", "bb", "QQ=="}, {5, 6, 0, "cc", "", "Qg=="}}},
		{name: "deltas first", body: deltasFirstResponse, env: deltaEnvelope{HubID: "hub-1", Generation: 3, FormatVersion: 1, SchemaVersion: 7},
			deltas: []wantDelta{{4, 5, 10, "aa", "bb", "QQ=="}, {5, 6, 0, "cc", "", "Qg=="}}},
		{name: "empty", body: `{"deltas":[],"hub_id":"hub-1","generation":3}`, env: deltaEnvelope{HubID: "hub-1", Generation: 3}},
		{name: "unknown members", body: `{"later":{"a":[1,{"b":null}]},"hub_id":"hub-1","generation":3,"deltas":[],"end":true}`,
			env: deltaEnvelope{HubID: "hub-1", Generation: 3}},
		{name: "whitespace", body: "\n { \"hub_id\" : \"hub-1\" , \"deltas\" : [ { \"delta_b64\" : \"QQ==\" , \"position\" : 5 } ] }\n",
			env: deltaEnvelope{HubID: "hub-1"}, deltas: []wantDelta{{position: 5, b64: "QQ=="}}},
		{name: "a delta without payload", body: `{"hub_id":"hub-1","generation":3,"deltas":[{"position":5}]}`, err: errAny},
		{name: "a null payload", body: `{"hub_id":"hub-1","generation":3,"deltas":[{"delta_b64":null}]}`, err: errAny},
		{name: "a payload that is a number", body: `{"deltas":[{"delta_b64":5}]}`, err: errAny},
		{name: "a delta that is not an object", body: `{"deltas":[5]}`, err: errAny},
		{name: "not an object", body: `[1]`, err: errAny},
		{name: "deltas is not an array", body: `{"deltas":{}}`, err: errAny},
		{name: "a string for a number", body: `{"hub_id":"hub-1","generation":"3","deltas":[]}`, err: errAny},
		{name: "a number for a digest", body: `{"deltas":[{"delta_b64":"QQ==","payload_sha256":1}]}`, err: errAny},
		{name: "cut in a delta", body: `{"hub_id":"hub-1","deltas":[{"position":5,"delta_b64":"QQ=="`, err: errAny},
		{name: "cut after a delta", body: `{"hub_id":"hub-1","deltas":[{"position":5,"delta_b64":"QQ=="}`, calls: 1, err: errAny},
		{name: "an empty body", body: ``, err: errAny},
		{name: "the reader stops", body: deltasLastResponse, calls: 1, err: interrupted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var env deltaEnvelope
			var got []wantDelta
			err := decodeDeltas(strings.NewReader(tc.body), &env, func(m deltaMeta, b64 string) error {
				got = append(got, wantDelta{m.BasePosition, m.Position, m.CommittedAtMS, m.PayloadSHA256, m.DBSHA256, b64})
				if tc.err == interrupted {
					return interrupted
				}
				return nil
			})
			if tc.err == errAny {
				if err == nil {
					t.Fatalf("the decoder accepted the body: (%+v)", env)
				}
			} else if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if len(got) != max(len(tc.deltas), tc.calls) {
				t.Fatalf("the callback ran for (%+v), want %d deltas", got, max(len(tc.deltas), tc.calls))
			}
			if tc.err != nil {
				return
			}
			if env != tc.env {
				t.Fatalf("envelope = (%+v), want (%+v)", env, tc.env)
			}
			for i := range got {
				if got[i] != tc.deltas[i] {
					t.Fatalf("delta %d = (%+v), want (%+v)", i, got[i], tc.deltas[i])
				}
			}
		})
	}
}

var errAny = errors.New("any error")

func FuzzDecodeDeltas(f *testing.F) {
	f.Add(deltasLastResponse)
	f.Add(deltasFirstResponse)
	f.Add(`{"hub_id":"hub-1","generation":3,"deltas":[{"position":5,"delta_b64":"QQ=="}`)
	f.Fuzz(compareDecodeDeltas)
}

func compareDecodeDeltas(t *testing.T, body string) {
	if hasDuplicateKeys(body) {
		return
	}
	var env deltaEnvelope
	count := 0
	err := decodeDeltas(strings.NewReader(body), &env, func(m deltaMeta, b64 string) error {
		count++
		return nil
	})
	refEnv, refCount, noPayload, refErr := decodeDeltasByElement(body)
	switch {
	case err == nil && refErr != nil:
		t.Fatalf("the stream decoder accepts a body that the standard decoder refuses: %v", refErr)
	case err != nil && refErr == nil && !noPayload:
		t.Fatalf("the stream decoder refuses a body that the standard decoder accepts: %v", err)
	case err == nil:
		if count != refCount || env != refEnv {
			t.Fatalf("the stream decoder saw %d deltas and (%+v); the standard decoder saw %d deltas and (%+v)",
				count, env, refCount, refEnv)
		}
	}
}

const duplicateKeyResponse = `{"deltas":[{"delta_b64":"0000","000000000":"00","00000000000000":"00","committed_at_ms":"","committed_at_ms":0}]}`

func TestCompareDecodeDeltasSkipsABodyWithDuplicateKeys(t *testing.T) {
	if !hasDuplicateKeys(duplicateKeyResponse) {
		t.Fatal("hasDuplicateKeys does not see the two keys committed_at_ms of one delta")
	}
	err := decodeDeltas(strings.NewReader(duplicateKeyResponse), &deltaEnvelope{}, func(deltaMeta, string) error { return nil })
	if err == nil {
		t.Fatal("the stream decoder accepted the empty committed_at_ms of the first key")
	}
	if _, _, noPayload, err := decodeDeltasByElement(duplicateKeyResponse); err != nil || noPayload {
		t.Fatalf("the standard decoder did not take the last committed_at_ms: no payload = %v, err = %v", noPayload, err)
	}
	compareDecodeDeltas(t, duplicateKeyResponse)
}

func TestHasDuplicateKeys(t *testing.T) {
	cases := []struct {
		body string
		want bool
	}{
		{deltasLastResponse, false},
		{deltasFirstResponse, false},
		{`{"hub_id":"hub-1","generation":3,"deltas":[{"position":5,"delta_b64":"QQ=="}`, false},
		{`[{"position":5},{"position":6}]`, false},
		{`{"hub_id":"hub-1","generation":3,"deltas":[{"position":5,"delta`, false},
		{`{"hub_id":"hub-1","hub_id":"hub-2","generation":3}`, true},
		{`{"deltas":[{"position":5,"position":6,"delta_b64":"QQ=="}]}`, true},
		{`{"later":{"a":[1,{"b":null,"b":true}]},"deltas":[]}`, true},
		{`{"hub_id":"hub-1","hub_id":"hub-2","generation":3,"deltas":[`, true},
	}
	for _, c := range cases {
		if got := hasDuplicateKeys(c.body); got != c.want {
			t.Fatalf("hasDuplicateKeys(%s) = %v, want %v", c.body, got, c.want)
		}
	}
}

func decodeDeltasByElement(body string) (deltaEnvelope, int, bool, error) {
	var env deltaEnvelope
	count, noPayload := 0, false
	dec := json.NewDecoder(strings.NewReader(body))
	if tok, err := dec.Token(); err != nil {
		return env, 0, false, err
	} else if d, ok := tok.(json.Delim); !ok || d != '{' {
		return env, 0, false, errAny
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return env, count, noPayload, err
		}
		name, _ := key.(string)
		if name != "deltas" {
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return env, count, noPayload, err
			}
			var target any
			switch name {
			case "hub_id":
				target = &env.HubID
			case "generation":
				target = &env.Generation
			case "format_version":
				target = &env.FormatVersion
			case "schema_version":
				target = &env.SchemaVersion
			}
			if target != nil {
				if err := json.Unmarshal(raw, target); err != nil {
					return env, count, noPayload, err
				}
			}
			continue
		}
		if tok, err := dec.Token(); err != nil {
			return env, count, noPayload, err
		} else if d, ok := tok.(json.Delim); !ok || d != '[' {
			return env, count, noPayload, errAny
		}
		for dec.More() {
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return env, count, noPayload, err
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return env, count, noPayload, err
			}
			var m deltaMeta
			var payload string
			typed := map[string]any{
				"base_position":   &m.BasePosition,
				"position":        &m.Position,
				"committed_at_ms": &m.CommittedAtMS,
				"payload_sha256":  &m.PayloadSHA256,
				"db_sha256":       &m.DBSHA256,
				"delta_b64":       &payload,
			}
			for name, target := range typed {
				if raw, ok := fields[name]; ok {
					if err := json.Unmarshal(raw, target); err != nil {
						return env, count, noPayload, err
					}
				}
			}
			if payload == "" {
				noPayload = true
			}
			count++
		}
		if _, err := dec.Token(); err != nil {
			return env, count, noPayload, err
		}
	}
	if _, err := dec.Token(); err != nil {
		return env, count, noPayload, err
	}
	return env, count, noPayload, nil
}

func hasDuplicateKeys(body string) bool {
	dec := json.NewDecoder(strings.NewReader(body))
	var value func() (bool, error)
	value = func() (bool, error) {
		tok, err := dec.Token()
		if err != nil {
			return false, err
		}
		opened, ok := tok.(json.Delim)
		if !ok {
			return false, nil
		}
		switch opened {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return false, err
				}
				name, _ := key.(string)
				if seen[name] {
					return true, nil
				}
				seen[name] = true
				if dup, err := value(); dup || err != nil {
					return dup, err
				}
			}
		case '[':
			for dec.More() {
				if dup, err := value(); dup || err != nil {
					return dup, err
				}
			}
		default:
			return false, errAny
		}
		_, err = dec.Token()
		return false, err
	}
	dup, _ := value()
	return dup
}

func TestSQLiteHeaderSize(t *testing.T) {
	head := make([]byte, sqliteHeaderLen)
	copy(head, "SQLite format 3\x00")
	head[16], head[17] = 0x10, 0x00
	put32 := func(off int, v uint32) {
		head[off], head[off+1], head[off+2], head[off+3] = byte(v>>24), byte(v>>16), byte(v>>8), byte(v)
	}
	put32(24, 7)
	put32(28, 1000)
	if got, err := sqliteDBBytes(head); err != nil || got != 0 {
		t.Fatalf("size without the valid mark = (%d, %v), want (0, nil)", got, err)
	}
	put32(92, 7)
	if got, err := sqliteDBBytes(head); err != nil || got != 4096000 {
		t.Fatalf("size = (%d, %v), want (4096000, nil)", got, err)
	}
	head[16], head[17] = 0, 1
	if got, err := sqliteDBBytes(head); err != nil || got != 1000*65536 {
		t.Fatalf("size = (%d, %v), want (%d, nil)", got, err, 1000*65536)
	}
	if _, err := sqliteDBBytes(make([]byte, sqliteHeaderLen)); err == nil {
		t.Fatal("a header of zeros is an SQLite database")
	}
}

func TestSpaceGuardWrote(t *testing.T) {
	oldReserve, oldStep := spaceReserve, guardStep
	spaceReserve, guardStep = 1<<50, 4096
	defer func() { spaceReserve, guardStep = oldReserve, oldStep }()

	g := &spaceGuard{dir: t.TempDir(), next: guardStep}
	if err := g.wrote(4095); err != nil {
		t.Fatalf("a write below the step: %v", err)
	}
	if err := g.wrote(1); !errors.Is(err, ErrDiskSpace) {
		t.Fatalf("a write at the step: err = %v, want ErrDiskSpace", err)
	}
	spaceReserve = 0
	if err := g.wrote(guardStep); err != nil {
		t.Fatalf("a write with a reserve of zero: %v", err)
	}
	if got := g.next; got != guardStep {
		t.Fatalf("the next check comes after %d bytes, want %d", got, guardStep)
	}
	if err := g.require(1 << 40); err == nil {
		t.Fatal("a need above the free space passed")
	}
}

func TestSpaceGuardRequireNamesANeedThatFits(t *testing.T) {
	oldReserve := spaceReserve
	t.Cleanup(func() { spaceReserve = oldReserve })
	spaceReserve = 1 << 50
	g := &spaceGuard{dir: t.TempDir(), next: guardStep}

	size, err := pageBytes(math.MaxInt64/4096, 4096)
	if err != nil {
		t.Fatal(err)
	}
	for _, need := range []int64{math.MaxInt64 - spaceReserve + 1, size, math.MaxInt64} {
		err := g.require(need)
		if !errors.Is(err, ErrDiskSpace) {
			t.Fatalf("require(%d) = %v, want ErrDiskSpace", need, err)
		}
		if !strings.Contains(err.Error(), "need 8589934592.0 GB") {
			t.Fatalf("require(%d) = %q; want the largest file size as the need in the text", need, err)
		}
	}
}

func TestIdleCheckOnlyRefreshesLastSync(t *testing.T) {
	ctx := context.Background()
	_, path := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-idle", "tok", 8)
	dir := enrolledDir(t, ts, "hub-idle", "tok")
	if err := srv.publish(ctx, path, false, 1000); err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(2000)
	opts := SyncOptions{Dir: dir, Now: func() time.Time { return now }}
	mustSync(t, ctx, opts, "seeded")
	now = now.Add(time.Hour)
	mustSync(t, ctx, opts, "up_to_date")
	ts.Close()
	now = now.Add(time.Minute)
	if _, err := Sync(ctx, opts); err == nil {
		t.Fatal("offline sync succeeded")
	}
	st, err := LoadState(dir)
	if err != nil || st.AppliedAtMS != 3602000 || st.CommittedAtMS != 1000 || AgeSeconds(st, now) != 3661 {
		t.Fatal(err, st.AppliedAtMS, st.CommittedAtMS)
	}
}
