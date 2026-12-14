package replica

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	_ "github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/store"
)

var emptyZstdFrame = func() []byte {
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		panic(err)
	}
	defer enc.Close()
	return enc.EncodeAll(nil, nil)
}()

type fakeDelta struct {
	BasePos       uint64
	Pos           uint64
	CommittedAtMS int64
	PayloadSHA256 string
	DBSHA256      string
	Compressed    []byte
}

type fakeReplicaServer struct {
	mu          sync.Mutex
	hubID       string
	token       string
	generation  uint64
	position    uint64
	committedMS int64
	pageSize    int
	prevHashes  [][32]byte
	prevCount   int64
	seedComp    []byte
	seedSHA     string
	dbSHA       string
	deltas      []fakeDelta
	minRetained int
	onSeedHook  func()
	duringSeed  func()

	seedRequests    int
	deltaReplies    int
	responseCap     int
	deltasLast      bool
	beforeServe     func(w http.ResponseWriter, r *http.Request) bool
	afterFirstDelta func()
}

func newFakeReplicaServer(t *testing.T, hubID, token string, minRetained int) (*fakeReplicaServer, *httptest.Server) {
	t.Helper()
	f := &fakeReplicaServer{
		hubID:       hubID,
		token:       token,
		generation:  1,
		minRetained: minRetained,
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serveHTTP))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeReplicaServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if f.beforeServe != nil && f.beforeServe(w, r) {
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/v1/replica/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] != f.hubID {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch parts[1] {
	case "status":
		oldest := f.position
		if len(f.deltas) > 0 {
			oldest = f.deltas[0].Pos
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"hub_id":                f.hubID,
			"generation":            f.generation,
			"format_version":        1,
			"schema_version":        1,
			"latest_position":       f.position,
			"oldest_delta_position": oldest,
			"committed_at_ms":       f.committedMS,
		})
	case "seed":
		f.seedRequests++
		if f.onSeedHook != nil {
			hook := f.onSeedHook
			f.mu.Unlock()
			hook()
			f.mu.Lock()
		}
		w.Header().Set("X-Hub-ID", f.hubID)
		w.Header().Set("X-Generation", strconv.FormatUint(f.generation, 10))
		w.Header().Set("X-Format-Version", "1")
		w.Header().Set("X-Schema-Version", "1")
		w.Header().Set("X-Position", strconv.FormatUint(f.position, 10))
		w.Header().Set("X-Committed-At-MS", strconv.FormatInt(f.committedMS, 10))
		payloadSHA := f.seedSHA
		if f.duringSeed != nil {
			sum := sha256.Sum256(append(append([]byte{}, f.seedComp...), emptyZstdFrame...))
			payloadSHA = hex.EncodeToString(sum[:])
		}
		w.Header().Set("X-Payload-SHA256", payloadSHA)
		w.Header().Set("X-DB-SHA256", f.dbSHA)
		if f.duringSeed == nil {
			_, _ = w.Write(f.seedComp)
			return
		}
		_, _ = w.Write(f.seedComp)
		w.(http.Flusher).Flush()
		hook := f.duringSeed
		f.mu.Unlock()
		hook()
		f.mu.Lock()
		_, _ = w.Write(emptyZstdFrame)
	case "deltas":
		f.deltaReplies++
		after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		gen, _ := strconv.ParseUint(r.URL.Query().Get("generation"), 10, 64)
		if gen != f.generation {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if after == f.position {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hub_id": f.hubID, "generation": f.generation, "format_version": 1, "schema_version": 1,
				"from_position": after, "to_position": f.position, "deltas": []any{},
			})
			return
		}
		oldestBase := f.position
		if len(f.deltas) > 0 {
			oldestBase = f.deltas[0].BasePos
		}
		if after < oldestBase || after > f.position {
			w.WriteHeader(http.StatusGone)
			return
		}
		var send []fakeDelta
		for _, d := range f.deltas {
			if d.BasePos < after {
				continue
			}
			send = append(send, d)
			if f.responseCap > 0 && len(send) == f.responseCap {
				break
			}
		}
		if f.deltasLast {
			f.writeDeltasLast(w, after, send)
			return
		}
		out := make([]map[string]any, 0, len(send))
		for _, d := range send {
			out = append(out, map[string]any{
				"base_position":   d.BasePos,
				"position":        d.Pos,
				"committed_at_ms": d.CommittedAtMS,
				"payload_sha256":  d.PayloadSHA256,
				"db_sha256":       d.DBSHA256,
				"delta_b64":       base64.StdEncoding.EncodeToString(d.Compressed),
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"hub_id": f.hubID, "generation": f.generation, "format_version": 1, "schema_version": 1,
			"from_position": after, "to_position": f.position, "deltas": out,
		})
	}
}

func (f *fakeReplicaServer) writeDeltasLast(w http.ResponseWriter, after uint64, send []fakeDelta) {
	flusher, _ := w.(http.Flusher)
	fmt.Fprintf(w, `{"hub_id":%q,"generation":%d,"format_version":1,"schema_version":1,"from_position":%d,"to_position":%d,"deltas":[`,
		f.hubID, f.generation, after, f.position)
	for i, d := range send {
		if i > 0 {
			_, _ = io.WriteString(w, ",")
		}
		fmt.Fprintf(w, `{"base_position":%d,"position":%d,"committed_at_ms":%d,"payload_sha256":%q,"payload_bytes":%d,"db_sha256":%q,"delta_b64":"`,
			d.BasePos, d.Pos, d.CommittedAtMS, d.PayloadSHA256, len(d.Compressed), d.DBSHA256)
		enc := base64.NewEncoder(base64.StdEncoding, w)
		if _, err := io.Copy(enc, bytes.NewReader(d.Compressed)); err != nil {
			return
		}
		if err := enc.Close(); err != nil {
			return
		}
		_, _ = io.WriteString(w, `"}`)
		if flusher != nil {
			flusher.Flush()
		}
		if i == 0 && f.afterFirstDelta != nil {
			hook := f.afterFirstDelta
			f.mu.Unlock()
			hook()
			f.mu.Lock()
		}
	}
	_, _ = io.WriteString(w, "]}")
}

func (f *fakeReplicaServer) publish(ctx context.Context, dbPath string, bumpGen bool, committedMS int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	snap := dbPath + ".snap"
	_ = os.Remove(snap)
	defer os.Remove(snap)
	if err := store.Backup(ctx, dbPath, snap, nil); err != nil {
		return err
	}
	raw, err := os.ReadFile(snap)
	if err != nil {
		return err
	}
	dbSum := sha256.Sum256(raw)
	dbSHA := hex.EncodeToString(dbSum[:])
	enc, _ := zstd.NewWriter(nil)
	comp := enc.EncodeAll(raw, nil)
	enc.Close()
	seedSum := sha256.Sum256(comp)

	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(snap)+"?mode=ro")
	if err != nil {
		return err
	}
	var ps int
	_ = db.QueryRow(`PRAGMA page_size`).Scan(&ps)
	db.Close()

	count := int64(len(raw) / ps)
	hashes := make([][32]byte, count)
	for i := int64(0); i < count; i++ {
		off := int(i) * ps
		hashes[i] = sha256.Sum256(raw[off : off+ps])
	}

	if f.position == 0 || bumpGen {
		if bumpGen {
			f.generation++
		}
		f.position = 1
		f.deltas = nil
	} else {
		type ch struct {
			no   int64
			data []byte
		}
		var diffs []ch
		for i := int64(0); i < count; i++ {
			if i >= f.prevCount || hashes[i] != f.prevHashes[i] {
				off := int(i) * ps
				diffs = append(diffs, ch{no: i, data: raw[off : off+ps]})
			}
		}
		nextPos := f.position + 1
		var buf bytes.Buffer
		buf.WriteString(deltaMagic)
		buf.Write(binary.BigEndian.AppendUint64(nil, f.generation))
		buf.Write(binary.BigEndian.AppendUint64(nil, f.position))
		buf.Write(binary.BigEndian.AppendUint64(nil, nextPos))
		buf.Write(binary.BigEndian.AppendUint32(nil, uint32(ps)))
		buf.Write(binary.BigEndian.AppendUint64(nil, uint64(count)))
		buf.Write(binary.BigEndian.AppendUint64(nil, uint64(len(diffs))))
		for _, d := range diffs {
			buf.Write(binary.BigEndian.AppendUint64(nil, uint64(d.no)))
			buf.Write(d.data)
		}
		dEnc, _ := zstd.NewWriter(nil)
		dComp := dEnc.EncodeAll(buf.Bytes(), nil)
		dEnc.Close()
		dSum := sha256.Sum256(dComp)
		f.deltas = append(f.deltas, fakeDelta{
			BasePos:       f.position,
			Pos:           nextPos,
			CommittedAtMS: committedMS,
			PayloadSHA256: hex.EncodeToString(dSum[:]),
			DBSHA256:      dbSHA,
			Compressed:    dComp,
		})
		f.position = nextPos
		if f.minRetained > 0 && len(f.deltas) > f.minRetained {
			f.deltas = f.deltas[len(f.deltas)-f.minRetained:]
		}
	}

	f.committedMS = committedMS
	f.pageSize = ps
	f.prevHashes = hashes
	f.prevCount = count
	f.seedComp = comp
	f.seedSHA = hex.EncodeToString(seedSum[:])
	f.dbSHA = dbSHA
	return nil
}

func createTestPrimaryDB(t *testing.T, dir string) (*sql.DB, string) {
	t.Helper()
	p := filepath.Join(dir, "primary.db")
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(p)+"?_journal_mode=WAL&_synchronous=FULL")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`
		CREATE TABLE events (id TEXT PRIMARY KEY, body TEXT);
		CREATE VIRTUAL TABLE events_fts USING fts5(body, content='events', content_rowid='rowid');
		CREATE TRIGGER events_ai AFTER INSERT ON events BEGIN
			INSERT INTO events_fts(rowid, body) VALUES (new.rowid, new.body);
		END;
		INSERT INTO events VALUES ('e1', 'alpha initial memory');
	`); err != nil {
		t.Fatal(err)
	}
	return db, p
}

func TestOpenReaderSupportsArchiveView(t *testing.T) {
	dir := t.TempDir()
	hub, err := store.Open(t.Context(), DBPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if err := hub.EnableArchiveStorage(t.Context()); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReader(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var n int
	if err := reader.QueryRow("SELECT count(raw_json) FROM events").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Exec("CREATE TEMP TABLE forbidden (id INTEGER)"); err == nil {
		t.Fatal("replica reader allowed a temporary table")
	}
}

func queryReplicaCount(t *testing.T, replicaDir, match string) int {
	t.Helper()
	r, err := OpenReader(replicaDir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var cnt int
	if err := r.QueryRow(`SELECT count(*) FROM events_fts WHERE events_fts MATCH ?`, match).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	return cnt
}

func TestOpenReaderServesTheFunctionsOfTheStore(t *testing.T) {
	ctx := context.Background()
	_, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-reader-functions", "tok", 8)
	dir := enrolledDir(t, ts, "hub-reader-functions", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	r, err := OpenReader(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const word = "認証処理"
	var got string
	if err := r.QueryRow(`SELECT cjk_bigrams(?)`, word).Scan(&got); err != nil {
		t.Fatalf("the reader of the replica has no cjk_bigrams: %v", err)
	}
	if want := store.CJKBigrams(word); got != want {
		t.Fatalf("cjk_bigrams(%s) = %q, want %q", word, got, want)
	}
	if _, err := r.Exec(`CREATE TABLE written_by_the_reader(a INTEGER)`); err == nil {
		t.Fatal("the reader of the replica wrote to the database")
	}
}

func TestStatDBFileChangesOnlyWithAPublish(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-db-file", "tok", 8)
	dir := enrolledDir(t, ts, "hub-db-file", "tok")
	if err := srv.publish(ctx, primaryPath, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	held, err := OpenReader(dir)
	if err != nil {
		t.Fatal(err)
	}
	seeded, err := StatDBFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if seeded == (DBFileID{}) {
		t.Fatalf("StatDBFile = %+v, want the identity of the published file", seeded)
	}

	mustSync(t, ctx, SyncOptions{Dir: dir}, "up_to_date")
	if got, err := StatDBFile(dir); err != nil || got != seeded {
		t.Fatalf("StatDBFile = (%+v, %v) after a sync without a publish, want %+v", got, err, seeded)
	}

	addEvent(t, primaryDB, "e2", "stat after a delta")
	if err := srv.publish(ctx, primaryPath, false, 2000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "updated")
	updated, err := StatDBFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if updated == seeded {
		t.Fatalf("StatDBFile = %+v after a publish by deltas, want another file than %+v", updated, seeded)
	}
	next, err := OpenReader(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}

	srv.beforeServe = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/deltas") {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGone)
		_, _ = io.WriteString(w, `{"error":{"code":"delta_history_expired"}}`)
		return true
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "reseeded")
	reseeded, err := StatDBFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reseeded == updated {
		t.Fatalf("StatDBFile = %+v after a publish by a seed, want another file than %+v", reseeded, updated)
	}

	if err := os.Remove(DBPath(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := StatDBFile(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("StatDBFile on a removed file = %v, want the error of the missing file", err)
	}
}

func readLiveReplica(replicaDir, match string) error {
	staging := DBPath(replicaDir) + stagingSuffix
	deadline := time.Now().Add(5 * time.Second)
	for {
		if info, err := os.Stat(staging); err == nil && info.Size() > 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the download wrote nothing to %s", staging)
		}
		time.Sleep(2 * time.Millisecond)
	}
	r, err := OpenReader(replicaDir)
	if err != nil {
		return err
	}
	defer r.Close()
	var cnt int
	if err := r.QueryRow(`SELECT count(*) FROM events_fts WHERE events_fts MATCH ?`, match).Scan(&cnt); err != nil {
		return err
	}
	if cnt != 1 {
		return fmt.Errorf("the live replica holds %d rows for %q during the download; want 1", cnt, match)
	}
	return nil
}

func TestReplicaSeedDeltaOfflineReseed410Conflict409AndCrashRecovery(t *testing.T) {
	ctx := context.Background()
	primaryDB, primaryPath := createTestPrimaryDB(t, t.TempDir())
	fakeSrv, ts := newFakeReplicaServer(t, "hub-rep-1", "ohya_rep_tok", 2)

	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if err := fakeSrv.publish(ctx, primaryPath, false, t0.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	repDir := t.TempDir()
	if err := Enroll(repDir, ts.URL, "hub-rep-1", "ohya_rep_tok"); err != nil {
		t.Fatal(err)
	}

	res1, err := Sync(ctx, SyncOptions{Dir: repDir, Now: func() time.Time { return t0.Add(5 * time.Second) }})
	if err != nil || res1.Action != "seeded" || res1.State.AppliedPosition != 1 {
		t.Fatalf("seed sync = (%+v, %v)", res1, err)
	}
	if cnt := queryReplicaCount(t, repDir, "alpha"); cnt != 1 {
		t.Fatalf("expected alpha count 1, got %d", cnt)
	}

	_, _ = primaryDB.Exec(`INSERT INTO events VALUES ('e2', 'beta incremental delta')`)
	if err := fakeSrv.publish(ctx, primaryPath, false, t0.Add(10*time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}

	res2, err := Sync(ctx, SyncOptions{Dir: repDir, Now: func() time.Time { return t0.Add(12 * time.Second) }})
	if err != nil || res2.Action != "updated" || res2.DeltasApplied != 1 || res2.State.AppliedPosition != 2 {
		t.Fatalf("delta sync = (%+v, %v)", res2, err)
	}
	if cnt := queryReplicaCount(t, repDir, "beta"); cnt != 1 {
		t.Fatalf("expected beta count 1, got %d", cnt)
	}

	resUp, err := Sync(ctx, SyncOptions{Dir: repDir, Now: func() time.Time { return t0.Add(15 * time.Second) }})
	if err != nil || resUp.Action != "up_to_date" {
		t.Fatalf("up-to-date sync = (%+v, %v)", resUp, err)
	}

	_, _ = primaryDB.Exec(`INSERT INTO events VALUES ('e3', 'gamma crash test')`)
	if err := fakeSrv.publish(ctx, primaryPath, false, t0.Add(20*time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	_, err = Sync(ctx, SyncOptions{
		Dir: repDir,
		Now: func() time.Time { return t0.Add(22 * time.Second) },
		HookBeforeStatePublish: func() error {
			return errors.New("simulated crash before state publish")
		},
	})
	if err == nil {
		t.Fatalf("expected simulated crash error")
	}
	if cnt := queryReplicaCount(t, repDir, "gamma"); cnt != 1 {
		t.Fatalf("expected consistent committed replica db after atomic rename, got %d", cnt)
	}
	stCrash, err := LoadState(repDir)
	if err != nil || stCrash.AppliedPosition != 2 {
		t.Fatalf("expected state file to still point to pos 2 before publish, got %+v err=%v", stCrash, err)
	}
	seedsBefore := fakeSrv.seedRequests
	resRec, err := Sync(ctx, SyncOptions{Dir: repDir, Now: func() time.Time { return t0.Add(25 * time.Second) }})
	if err != nil || resRec.Action != "up_to_date" || resRec.State.AppliedPosition != 3 {
		t.Fatalf("crash recovery sync = (%+v, %v); want the committed position 3 and no transfer", resRec, err)
	}
	if got := fakeSrv.seedRequests - seedsBefore; got != 0 {
		t.Fatalf("the sync after a crash asked for a seed %d times; the published database must need none", got)
	}

	for _, id := range []string{"e4", "e5", "e6"} {
		_, _ = primaryDB.Exec(fmt.Sprintf(`INSERT INTO events VALUES ('%s', 'gone %s')`, id, id))
		if err := fakeSrv.publish(ctx, primaryPath, false, t0.Add(30*time.Second).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	liveDuringDownload := make(chan error, 1)
	fakeSrv.duringSeed = func() {
		liveDuringDownload <- readLiveReplica(repDir, "gamma")
	}
	res410, err := Sync(ctx, SyncOptions{Dir: repDir, Now: func() time.Time { return t0.Add(35 * time.Second) }})
	fakeSrv.duringSeed = nil
	var live error
	select {
	case live = <-liveDuringDownload:
	default:
		t.Fatal("the server did not read the live replica during the download")
	}
	if err != nil || res410.Action != "reseeded" || live != nil {
		t.Fatalf("expected staged reseed after 410 Gone with readable prior db, got (%+v, read during the download=%v, err=%v)", res410, live, err)
	}
	if cnt := queryReplicaCount(t, repDir, "e6"); cnt != 1 {
		t.Fatalf("expected reseeded record e6, got %d", cnt)
	}

	_, _ = primaryDB.Exec(`INSERT INTO events VALUES ('e7', 'restored gen two')`)
	if err := fakeSrv.publish(ctx, primaryPath, true, t0.Add(40*time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	res409, err := Sync(ctx, SyncOptions{Dir: repDir, Now: func() time.Time { return t0.Add(45 * time.Second) }})
	if err != nil || res409.Action != "reseeded" || res409.State.Generation != 2 {
		t.Fatalf("expected reseed to generation 2 on 409 Conflict, got (%+v, %v)", res409, err)
	}

	ts.Close()
	if _, err := Sync(ctx, SyncOptions{Dir: repDir}); err == nil {
		t.Fatalf("expected sync error when offline")
	}
	offlineState, err := LoadState(repDir)
	if err != nil {
		t.Fatal(err)
	}
	if age := AgeSeconds(offlineState, t0.Add(100*time.Second)); age != 60 {
		t.Fatalf("expected age=60s while offline, got %ds", age)
	}
	if cnt := queryReplicaCount(t, repDir, "restored"); cnt != 1 {
		t.Fatalf("expected offline replica query to succeed, got %d", cnt)
	}
	_ = io.Discard
}
