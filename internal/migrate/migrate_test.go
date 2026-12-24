package migrate

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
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
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	_ "github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/cloudclient"
	"github.com/nibzard/ohya/internal/registry"
	"github.com/nibzard/ohya/internal/store"
)

const mockAPI = "/v1/hubs/hub-1/migrations"

type mockMigrationServer struct {
	dir         string
	finalDBPath string
	exportDir   string

	mu           sync.Mutex
	chunkCount   int
	chunks       map[int]string
	nextDelta    uint64
	lastAttempt  uint64
	deltas       map[uint64]string
	attempts     map[uint64]uint64
	status       string
	failChunk    int
	blockChunk   int
	chunkStarted chan struct{}
	drop         string
	dropped      bool
	installs     int
	aborts       int
	replacements int
}

func newMockServer(t *testing.T) (*mockMigrationServer, *httptest.Server) {
	t.Helper()
	mock := &mockMigrationServer{
		dir:         t.TempDir(),
		finalDBPath: filepath.Join(t.TempDir(), "migrated.db"),
		exportDir:   t.TempDir(),
		failChunk:   -1,
		blockChunk:  -1,
	}
	srv := httptest.NewServer(mock.handler())
	t.Cleanup(srv.Close)
	return mock, srv
}

func (m *mockMigrationServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == mockAPI && r.Method == http.MethodPost:
			var req struct {
				ChunkCount int `json:"chunk_count"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.mu.Lock()
			m.chunkCount, m.chunks, m.deltas = req.ChunkCount, map[int]string{}, map[uint64]string{}
			m.attempts, m.nextDelta, m.lastAttempt, m.status = map[uint64]uint64{}, 1, 0, "seeding"
			m.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"migration_id": "mig-1"})

		case strings.HasPrefix(p, mockAPI+"/mig-1/chunks/") && r.Method == http.MethodPut:
			idx, _ := strconv.Atoi(strings.TrimPrefix(p, mockAPI+"/mig-1/chunks/"))
			m.mu.Lock()
			status, fail, block := m.status, m.failChunk == idx, m.blockChunk == idx
			if fail {
				m.failChunk = -1
			}
			if block {
				m.blockChunk = -1
			}
			m.mu.Unlock()
			if status != "seeding" {
				writeMockError(w, http.StatusConflict, "invalid_state", "migration is "+status)
				return
			}
			if block {
				_, _ = io.Copy(io.Discard, r.Body)
				close(m.chunkStarted)
				<-r.Context().Done()
				return
			}
			if fail {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			path := filepath.Join(m.dir, fmt.Sprintf("chunk-%06d.bin", idx))
			sum, err := saveBody(r.Body, path)
			if err != nil || hex.EncodeToString(sum[:]) != r.Header.Get("X-Chunk-SHA256") {
				writeMockError(w, http.StatusBadRequest, "checksum_mismatch", "chunk sha256 mismatch")
				return
			}
			m.mu.Lock()
			m.chunks[idx] = path
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"chunk_index": idx, "status": "ok"})

		case p == mockAPI+"/mig-1/deltas" && r.Method == http.MethodPost:
			path := filepath.Join(m.dir, "incoming.bin")
			sum, err := saveBody(r.Body, path)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			seq, base, headerErr := deltaHeaderOf(path)
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.status != "seeding" {
				writeMockError(w, http.StatusConflict, "invalid_state", "migration is "+m.status)
				return
			}
			if headerErr != nil || hex.EncodeToString(sum[:]) != r.Header.Get("X-Delta-SHA256") {
				writeMockError(w, http.StatusBadRequest, "bad_delta", "the delta or its digest is not valid")
				return
			}
			appends := seq == m.nextDelta && base == seq-1
			replaces := m.nextDelta >= 2 && seq == m.nextDelta-1 && base == m.nextDelta-2
			if !appends && !replaces {
				writeMockError(w, http.StatusConflict, "delta_sequence_conflict",
					fmt.Sprintf("got base=%d seq=%d, want base=%d seq=%d", base, seq, m.nextDelta-1, m.nextDelta))
				return
			}
			attempt, _ := strconv.ParseUint(r.Header.Get("X-Delta-Attempt"), 10, 64)
			if replaces && (attempt == 0 || attempt < m.lastAttempt) {
				writeMockError(w, http.StatusConflict, "stale_delta",
					fmt.Sprintf("delta %d of attempt %d is stored and the request has attempt %d; abort the migration and start it again", seq, m.lastAttempt, attempt))
				return
			}
			stored := filepath.Join(m.dir, fmt.Sprintf("delta-%08d.bin", seq))
			if err := os.Rename(path, stored); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			m.deltas[seq], m.attempts[seq], m.lastAttempt = stored, attempt, attempt
			status := "ok"
			if appends {
				m.nextDelta++
			} else {
				m.replacements++
				status = "replaced"
			}
			if m.drop == "delta" && !m.dropped {
				m.dropped = true
				dropConnection(w)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"seq": seq, "status": status})

		case p == mockAPI+"/mig-1/handoff" && r.Method == http.MethodPost:
			var req struct {
				FinalDeltaB64 string `json:"final_delta_b64"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.status == "completed" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"hub_id": "hub-1", "generation": 2, "join_code": "ohya1.inv.again", "replayed": true,
				})
				return
			}
			if m.status != "seeding" {
				writeMockError(w, http.StatusConflict, "invalid_state", "migration is "+m.status)
				return
			}
			if req.FinalDeltaB64 != "" {
				writeMockError(w, http.StatusBadRequest, "bad_final_delta", "send the final delta as a delta")
				return
			}
			staged := filepath.Join(m.dir, "tenant.db")
			if err := m.build(staged); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if err := os.Rename(staged, m.finalDBPath); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			m.installs++
			m.status = "completed"
			if m.drop == "handoff" && !m.dropped {
				m.dropped = true
				dropConnection(w)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hub_id": "hub-1", "generation": 2, "join_code": "ohya1.inv.addr", "replayed": false,
			})

		case p == mockAPI+"/mig-1/abort" && r.Method == http.MethodPost:
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.status == "completed" {
				writeMockError(w, http.StatusConflict, "already_completed", "cannot abort completed migration")
				return
			}
			m.status, m.aborts = "aborted", m.aborts+1
			_ = json.NewEncoder(w).Encode(map[string]string{"migration_id": "mig-1", "hub_id": "hub-1", "status": "aborted"})

		case p == "/v1/hubs/hub-1/export" && r.Method == http.MethodPost:
			dbRaw, _ := os.ReadFile(m.finalDBPath)
			dbSum := sha256.Sum256(dbRaw)
			manifestRaw, _ := json.Marshal(map[string]any{
				"version": 1,
				"files":   map[string]string{"hub.db": hex.EncodeToString(dbSum[:])},
			})
			var tb bytes.Buffer
			zw, _ := zstd.NewWriter(&tb)
			tw := tar.NewWriter(zw)
			for name, data := range map[string][]byte{"hub.db": dbRaw, "manifest.json": manifestRaw} {
				_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data))})
				_, _ = tw.Write(data)
			}
			_ = tw.Close()
			_ = zw.Close()
			archSum := sha256.Sum256(tb.Bytes())
			_ = os.WriteFile(filepath.Join(m.exportDir, "arch.tar.zst"), tb.Bytes(), 0o600)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"export_id": "exp-1", "hub_id": "hub-1", "generation": 2,
				"sha256": hex.EncodeToString(archSum[:]), "download_url": "/v1/hubs/hub-1/exports/exp-1",
			})

		case p == "/v1/hubs/hub-1/exports/exp-1" && r.Method == http.MethodGet:
			b, _ := os.ReadFile(filepath.Join(m.exportDir, "arch.tar.zst"))
			_, _ = w.Write(b)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func (m *mockMigrationServer) build(staged string) error {
	files := make([]io.Reader, 0, m.chunkCount)
	for i := 0; i < m.chunkCount; i++ {
		f, err := os.Open(m.chunks[i])
		if err != nil {
			return err
		}
		defer f.Close()
		files = append(files, f)
	}
	dec, err := zstd.NewReader(io.MultiReader(files...), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return err
	}
	defer dec.Close()
	out, err := os.OpenFile(staged, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, dec); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	for seq := uint64(1); seq < m.nextDelta; seq++ {
		comp, err := os.ReadFile(m.deltas[seq])
		if err != nil {
			return err
		}
		if err := applyDelta(staged, comp); err != nil {
			return err
		}
	}
	return nil
}

func (m *mockMigrationServer) counters() (installs, aborts, replacements int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.installs, m.aborts, m.replacements
}

func (m *mockMigrationServer) storedAttempt(seq uint64) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.attempts[seq]
}

func (m *mockMigrationServer) unnumberedDeltas() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	var count int
	for _, attempt := range m.attempts {
		if attempt == 0 {
			count++
		}
	}
	return count
}

func (m *mockMigrationServer) pretendStoredAttempt(attempt uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastAttempt = attempt
}

func writeMockError(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func saveBody(r io.Reader, path string) ([32]byte, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return [32]byte{}, err
	}
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, sum), r)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return [32]byte(sum.Sum(nil)), err
}

func dropConnection(w http.ResponseWriter) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		return
	}
	conn.Close()
}

func deltaHeaderOf(path string) (seq, base uint64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	dec, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return 0, 0, err
	}
	defer dec.Close()
	raw := make([]byte, deltaHeaderLen)
	if _, err := io.ReadFull(dec, raw); err != nil {
		return 0, 0, err
	}
	if string(raw[:len(deltaMagic)]) != deltaMagic {
		return 0, 0, errors.New("the delta does not start with the magic")
	}
	return binary.BigEndian.Uint64(raw[22:30]), binary.BigEndian.Uint64(raw[14:22]), nil
}

func applyDelta(dbPath string, comp []byte) error {
	dec, err := zstd.NewReader(bytes.NewReader(comp))
	if err != nil {
		return err
	}
	defer dec.Close()
	raw, err := io.ReadAll(dec)
	if err != nil {
		return err
	}
	off := len(deltaMagic) + 24
	pageSize := int(binary.BigEndian.Uint32(raw[off : off+4]))
	pageCount := int64(binary.BigEndian.Uint64(raw[off+4 : off+12]))
	changed := int64(binary.BigEndian.Uint64(raw[off+12 : off+20]))
	off += 20
	f, err := os.OpenFile(dbPath, os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Truncate(pageCount * int64(pageSize)); err != nil {
		return err
	}
	for i := int64(0); i < changed; i++ {
		page := int64(binary.BigEndian.Uint64(raw[off : off+8]))
		off += 8
		if _, err := f.WriteAt(raw[off:off+pageSize], page*int64(pageSize)); err != nil {
			return err
		}
		off += pageSize
	}
	return nil
}

func applyTestDelta(t *testing.T, dbPath string, comp []byte) {
	t.Helper()
	if err := applyDelta(dbPath, comp); err != nil {
		t.Fatalf("apply the delta to %s: %v", dbPath, err)
	}
}

func newHub(t *testing.T, dir string) string {
	t.Helper()
	dbPath := filepath.Join(dir, "hub.db")
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	return dbPath
}

var eventCounter int

func addEvents(t *testing.T, dbPath string, text string) {
	t.Helper()
	ctx := context.Background()
	hub, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	eventCounter++
	source := fmt.Sprintf("src-%d", eventCounter)
	if err := hub.RegisterSource(ctx, source, "dev-1", "claude-code", "/deleted/"+source+".jsonl"); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"type":"user","sessionId":"sess","message":{"role":"user","content":%q}}`, text)
	_, err = hub.Ingest(ctx, store.Batch{
		SourceID: source, DeviceID: "dev-1",
		Events: []store.Event{{
			Offset: 0, End: int64(len(raw)) + 1, NativeID: "sess", Kind: "message", Role: "user",
			Text: text, RawJSON: raw, ParserVersion: 1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func eventTexts(t *testing.T, dbPath string) string {
	t.Helper()
	readers, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(dbPath)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()
	rows, err := readers.Query(`SELECT text FROM events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var texts []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatal(err)
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, "|")
}

func addBlobs(t *testing.T, dbPath string, mib int) {
	t.Helper()
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS blobs (id INTEGER PRIMARY KEY, data BLOB)`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < mib; i++ {
		if _, err := tx.Exec(`INSERT INTO blobs (data) VALUES (?)`, randomBytes(1<<20)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func readState(t *testing.T, stateDir string) State {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stateDir, "migration_state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func fileSum(t *testing.T, path string) [32]byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		t.Fatal(err)
	}
	return [32]byte(sum.Sum(nil))
}

type memoryUse struct {
	allocated uint64
	peakHeap  uint64
}

func measureBy(run func()) memoryUse {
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

func TestMigrationInterruptResumeAndExport(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	dbPath := newHub(t, localDir)
	addEvents(t, dbPath, "expired historical memory")
	addBlobs(t, dbPath, 1)
	reg, err := registry.Open(filepath.Join(localDir, registry.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	mock, srv := newMockServer(t)
	mock.failChunk = 2

	opts := Options{
		Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
		ChunkBytes: 32 << 10, HTTP: srv.Client(),
	}
	if _, err := Run(ctx, opts); err == nil {
		t.Fatal("expected the first run to fail at chunk 2")
	} else if !strings.Contains(err.Error(), "upload chunk 2") || !strings.Contains(err.Error(), "503") {
		t.Fatalf("the first run failed with another error: %v", err)
	}
	if st := readState(t, localDir); st.Status != "seeding" || st.MigrationID != "mig-1" {
		t.Fatalf("the state after the interrupt is %+v", st)
	}

	resume := opts
	resume.Resume = true
	resume.ChunkBytes = 1 << 20
	resume.OnLiveWrite = func(ctx context.Context) error {
		addEvents(t, dbPath, "live catchup write")
		return nil
	}
	res, err := Run(ctx, resume)
	if err != nil {
		t.Fatalf("the resumed run: %v", err)
	}
	installs, aborts, _ := mock.counters()
	if res.ChunksSkipped < 2 || res.ChunksUploaded < 1 || res.DeltasSent != 2 || res.Generation != 2 ||
		res.JoinCode != "ohya1.inv.addr" || res.Replayed || res.StagedDir != "" || res.MigrationID != "mig-1" {
		t.Fatalf("unexpected migration result: %+v", res)
	}
	if installs != 1 || aborts != 0 {
		t.Fatalf("installs = %d, aborts = %d; want 1 and 0", installs, aborts)
	}
	if got := eventTexts(t, mock.finalDBPath); got != "expired historical memory|live catchup write" {
		t.Fatalf("the installed hub holds %q", got)
	}
	if st := readState(t, localDir); st.Status != "completed" || st.DeltaSeq != 2 || st.ChunkBytes != 32<<10 {
		t.Fatalf("the state after the migration is %+v", st)
	}
	if _, err := os.Stat(filepath.Join(localDir, "migration-staging")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the staging directory stays after the migration: %v", err)
	}

	cl, err := cloudclient.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	exportedDir := filepath.Join(t.TempDir(), "selfhost")
	if _, err := cl.ExportAndVerify(ctx, "hub-1", "tok-1", exportedDir); err != nil {
		t.Fatalf("ExportAndVerify: %v", err)
	}
	expDB, err := store.Open(ctx, filepath.Join(exportedDir, "hub.db"))
	if err != nil {
		t.Fatalf("open exported hub.db: %v", err)
	}
	defer expDB.Close()
	if err := expDB.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent: %v", err)
	}
	if got := eventTexts(t, filepath.Join(exportedDir, "hub.db")); got != "expired historical memory|live catchup write" {
		t.Fatalf("the exported hub holds %q", got)
	}
}

func TestMigrationResumesAfterALostAnswer(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		drop          string
		wantReplayed  bool
		wantReplaced  int
		wantEvents    string
		wantAttempt   uint64
		wantFirstDlta uint64
	}{
		{drop: "delta", wantReplayed: false, wantReplaced: 1, wantEvents: "first run|written between the runs", wantAttempt: 2, wantFirstDlta: 2},
		{drop: "handoff", wantReplayed: true, wantReplaced: 0, wantEvents: "first run", wantAttempt: 2, wantFirstDlta: 1},
	} {
		t.Run(tc.drop, func(t *testing.T) {
			localDir := t.TempDir()
			dbPath := newHub(t, localDir)
			addEvents(t, dbPath, "first run")
			mock, srv := newMockServer(t)
			mock.drop = tc.drop
			opts := Options{
				Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
				ChunkBytes: 64 << 10, HTTP: srv.Client(),
			}
			if _, err := Run(ctx, opts); err == nil {
				t.Fatal("expected the first run to fail when the answer is lost")
			}
			if st := readState(t, localDir); st.Status != "seeding" {
				t.Fatalf("the state after the lost answer is %+v", st)
			}
			addEvents(t, dbPath, "written between the runs")

			opts.Resume = true
			res, err := Run(ctx, opts)
			if err != nil {
				t.Fatalf("the second run: %v", err)
			}
			installs, _, replacements := mock.counters()
			if res.Replayed != tc.wantReplayed || res.JoinCode == "" || res.Generation != 2 || res.StagedDir != "" {
				t.Fatalf("unexpected result of the second run: %+v", res)
			}
			if installs != 1 || replacements != tc.wantReplaced {
				t.Fatalf("installs = %d, replacements = %d; want 1 and %d", installs, replacements, tc.wantReplaced)
			}
			if got := eventTexts(t, mock.finalDBPath); got != tc.wantEvents {
				t.Fatalf("the installed hub holds %q; want %q", got, tc.wantEvents)
			}
			if st := readState(t, localDir); st.Status != "completed" || st.Attempt != tc.wantAttempt {
				t.Fatalf("the state after the second run is %+v; want %d attempts", st, tc.wantAttempt)
			}
			if got := mock.storedAttempt(1); got != tc.wantFirstDlta || mock.unnumberedDeltas() != 0 {
				t.Fatalf("the server stored delta 1 with attempt %d; want %d, and it stores %d deltas without a number",
					got, tc.wantFirstDlta, mock.unnumberedDeltas())
			}
		})
	}
}

func TestMigrationStopsWhenTheServerStoresANewerDelta(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	dbPath := newHub(t, localDir)
	addEvents(t, dbPath, "first run")
	mock, srv := newMockServer(t)
	mock.drop = "delta"
	opts := Options{
		Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
		ChunkBytes: 64 << 10, HTTP: srv.Client(),
	}
	if _, err := Run(ctx, opts); err == nil {
		t.Fatal("expected the first run to fail when the answer is lost")
	}
	addEvents(t, dbPath, "written between the runs")
	mock.pretendStoredAttempt(9)

	opts.Resume = true
	if _, err := Run(ctx, opts); !errors.Is(err, ErrStaleDelta) || !strings.Contains(err.Error(), "abort the migration") {
		t.Fatalf("a delta below the stored attempt returned %v; want ErrStaleDelta with the instruction of the server", err)
	}
	if installs, _, replacements := mock.counters(); installs != 0 || replacements != 0 {
		t.Fatalf("installs = %d, replacements = %d; want 0 and 0", installs, replacements)
	}
	if st := readState(t, localDir); st.Status != "seeding" || st.DeltaSeq != 0 || st.Attempt != 2 {
		t.Fatalf("the state after the refused delta is %+v", st)
	}
	if _, err := os.Stat(filepath.Join(localDir, "migration-staging", seedCompName)); err != nil {
		t.Fatalf("the staged seed must stay for a resume: %v", err)
	}

	mock.pretendStoredAttempt(1)
	res, err := Run(ctx, opts)
	if err != nil {
		t.Fatalf("the resumed run: %v", err)
	}
	if installs, _, replacements := mock.counters(); installs != 1 || replacements != 1 || res.StagedDir != "" {
		t.Fatalf("installs = %d, replacements = %d, result %+v; want 1 and 1", installs, replacements, res)
	}
	if got := eventTexts(t, mock.finalDBPath); got != "first run|written between the runs" {
		t.Fatalf("the installed hub holds %q", got)
	}
}

func TestMigrationStopsOnCancelAndResumes(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	dbPath := newHub(t, localDir)
	addEvents(t, dbPath, "before the interrupt")
	mock, srv := newMockServer(t)
	mock.blockChunk = 0
	mock.chunkStarted = make(chan struct{})
	opts := Options{
		Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
		ChunkBytes: 64 << 10, HTTP: srv.Client(),
	}
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-mock.chunkStarted
		cancel()
	}()
	if _, err := Run(canceled, opts); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run returned %v; want context.Canceled", err)
	}
	st := readState(t, localDir)
	if st.Status != "seeding" || len(st.UploadedChunks) != st.ChunkCount {
		t.Fatalf("the state after the cancel is %+v", st)
	}
	for _, uploaded := range st.UploadedChunks {
		if uploaded {
			t.Fatal("a chunk is marked as uploaded after the cancel")
		}
	}
	staged := filepath.Join(localDir, "migration-staging")
	for _, name := range []string{seedCompName, seedIndexName} {
		if _, err := os.Stat(filepath.Join(staged, name)); err != nil {
			t.Fatalf("%s must stay for a resume: %v", name, err)
		}
	}

	opts.Resume = true
	res, err := Run(ctx, opts)
	if err != nil {
		t.Fatalf("the resumed run: %v", err)
	}
	if res.ChunksSkipped != 0 || res.ChunksUploaded != mock.chunkCount || res.ChunksUploaded < 1 {
		t.Fatalf("unexpected result of the resumed run: %+v with %d chunks", res, mock.chunkCount)
	}
	if got := eventTexts(t, mock.finalDBPath); got != "before the interrupt" {
		t.Fatalf("the installed hub holds %q", got)
	}
}

func TestMigrationAbortEndsTheMigrationAndItsFiles(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	dbPath := newHub(t, localDir)
	addBlobs(t, dbPath, 1)
	mock, srv := newMockServer(t)
	mock.failChunk = 1
	opts := Options{
		Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
		ChunkBytes: 32 << 10, HTTP: srv.Client(),
	}
	if _, err := Run(ctx, opts); err == nil {
		t.Fatal("expected the first run to fail at chunk 1")
	}
	staged := filepath.Join(localDir, "migration-staging")
	if _, err := os.Stat(filepath.Join(staged, seedCompName)); err != nil {
		t.Fatalf("the staged seed must stay for a resume: %v", err)
	}

	var resumed bool
	opts.ResumeWriters = func(ctx context.Context) error {
		resumed = true
		return nil
	}
	if err := Abort(ctx, opts); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if _, aborts, _ := mock.counters(); aborts != 1 || !resumed {
		t.Fatalf("aborts = %d, writers resumed = %v", aborts, resumed)
	}
	if st := readState(t, localDir); st.Status != "aborted" {
		t.Fatalf("the state after the abort is %+v", st)
	}
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the staging directory stays after the abort: %v", err)
	}
	opts.Resume = true
	if _, err := Run(ctx, opts); !errors.Is(err, ErrNothingToResume) {
		t.Fatalf("a resume after an abort returned %v; want ErrNothingToResume", err)
	}
}

func TestMigrationAbortRefusesTheMigrationOfAnotherHub(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	dbPath := newHub(t, localDir)
	addBlobs(t, dbPath, 1)
	mock, srv := newMockServer(t)
	mock.failChunk = 1
	opts := Options{
		Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
		ChunkBytes: 32 << 10, HTTP: srv.Client(),
	}
	if _, err := Run(ctx, opts); err == nil {
		t.Fatal("expected the first run to fail at chunk 1")
	}
	before := readState(t, localDir)
	opts.HubID = "hub-2"
	if err := Abort(ctx, opts); err == nil || !strings.Contains(err.Error(), "hub-1") || !strings.Contains(err.Error(), "hub-2") {
		t.Fatalf("Abort for hub-2 = %v; want a refusal that names hub-1 and hub-2", err)
	}
	if _, aborts, _ := mock.counters(); aborts != 0 {
		t.Fatalf("aborts = %d; the server must not end the migration of another hub", aborts)
	}
	if st := readState(t, localDir); !reflect.DeepEqual(st, before) {
		t.Fatalf("the refused abort changed the state from %+v to %+v", before, st)
	}
}

func TestMigrationAbortKeepsTheFilesOfASharedStagingDirectory(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	dbPath := newHub(t, localDir)
	addBlobs(t, dbPath, 1)
	mock, srv := newMockServer(t)
	mock.failChunk = 1
	opts := Options{
		Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
		ChunkBytes: 32 << 10, HTTP: srv.Client(),
	}
	if _, err := Run(ctx, opts); err == nil {
		t.Fatal("expected the first run to fail at chunk 1")
	}
	staged := filepath.Join(localDir, "migration-staging")
	if err := os.WriteFile(filepath.Join(staged, "notes.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Abort(ctx, opts)
	if !errors.Is(err, ErrStagingShared) || !strings.Contains(err.Error(), "notes.txt") {
		t.Fatalf("Abort returned %v; want ErrStagingShared with the name of the other file", err)
	}
	if _, aborts, _ := mock.counters(); aborts != 1 {
		t.Fatalf("aborts = %d; the server must end the migration before the removal runs", aborts)
	}
	if st := readState(t, localDir); st.Status != "aborted" {
		t.Fatalf("the state after the abort is %+v", st)
	}
	want := []string{"notes.txt", seedCompName, seedIndexName}
	if got := dirNames(t, staged); !slices.Equal(got, want) {
		t.Fatalf("the staging directory holds %v; the refused removal must keep every file", got)
	}
}

func TestMigrationStartsAfterAKilledSnapshot(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		left []string
	}{
		{name: "rollback journal", left: []string{"seed.db", "seed.db-journal"}},
		{name: "write-ahead log", left: []string{"seed.db", "seed.db-wal", "seed.db-shm"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			localDir := t.TempDir()
			dbPath := newHub(t, localDir)
			addEvents(t, dbPath, "the hub stays in place")
			mock, srv := newMockServer(t)
			staged := filepath.Join(localDir, "migration-staging")
			writeStagedFiles(t, staged, tc.left)
			opts := Options{
				Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
				ChunkBytes: 64 << 10, HTTP: srv.Client(),
			}
			res, err := Run(ctx, opts)
			if err != nil || res.StagedDir != "" {
				t.Fatalf("the start after a killed snapshot returned %+v, %v; want a completed migration", res, err)
			}
			if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the staging directory stays after the migration: %v", err)
			}
			if got := eventTexts(t, mock.finalDBPath); got != "the hub stays in place" {
				t.Fatalf("the installed hub holds %q", got)
			}
		})
	}
}

func TestMigrationAbortRemovesTheFilesOfAKilledSnapshot(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		left []string
	}{
		{name: "rollback journal", left: []string{"final.db", "final.db-journal"}},
		{name: "write-ahead log", left: []string{"registry.snap", "registry.snap-wal", "registry.snap-shm"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			localDir := t.TempDir()
			dbPath := newHub(t, localDir)
			addBlobs(t, dbPath, 1)
			mock, srv := newMockServer(t)
			mock.failChunk = 1
			opts := Options{
				Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
				ChunkBytes: 32 << 10, HTTP: srv.Client(),
			}
			if _, err := Run(ctx, opts); err == nil {
				t.Fatal("expected the first run to fail at chunk 1")
			}
			staged := filepath.Join(localDir, "migration-staging")
			writeStagedFiles(t, staged, tc.left)
			if err := Abort(ctx, opts); err != nil {
				t.Fatalf("Abort returned %v; the SQLite files of a killed snapshot are staged files", err)
			}
			if _, aborts, _ := mock.counters(); aborts != 1 {
				t.Fatalf("aborts = %d; want 1", aborts)
			}
			if st := readState(t, localDir); st.Status != "aborted" {
				t.Fatalf("the state after the abort is %+v", st)
			}
			if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the staging directory stays after the abort: %v", err)
			}
		})
	}
}

func TestMigrationRefusesAStagingDirectoryOfAnotherUse(t *testing.T) {
	ctx := context.Background()
	stagedNames := []string{seedCompName, seedIndexName, deltaName(1)}
	cases := []struct {
		name  string
		path  string
		entry string
	}{
		{name: "another file", path: "notes.txt", entry: "notes.txt"},
		{name: "registry", path: "registry.db", entry: "registry.db"},
		{name: "device", path: "device.json", entry: "device.json"},
		{name: "hub database", path: "hub.db", entry: "hub.db"},
		{name: "credential", path: "credential.json", entry: "credential.json"},
		{name: "directory of the state", path: filepath.Join("tailcat-hub", "identity.json"), entry: "tailcat-hub"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			localDir := t.TempDir()
			dbPath := newHub(t, localDir)
			addEvents(t, dbPath, "the hub stays in place")
			staged := filepath.Join(t.TempDir(), "staged")
			writeStagedFiles(t, staged, stagedNames)
			foreign := filepath.Join(staged, tc.path)
			if err := os.MkdirAll(filepath.Dir(foreign), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(foreign, []byte("not a staged file"), 0o600); err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			mock, srv := newMockServer(t)
			handler := srv.Config.Handler
			srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				handler.ServeHTTP(w, r)
			})
			opts := Options{
				Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
				StagingDir: staged, ChunkBytes: 64 << 10, HTTP: srv.Client(),
			}
			if _, err := Run(ctx, opts); !errors.Is(err, ErrStagingShared) || !strings.Contains(err.Error(), tc.entry) {
				t.Fatalf("Run returned %v; want ErrStagingShared with the name of %s", err, tc.entry)
			}
			if requests.Load() != 0 {
				t.Fatalf("the device sent %d requests after it refused the staging directory", requests.Load())
			}
			if _, err := os.Stat(filepath.Join(localDir, "migration_state.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the refused run wrote a state file: %v", err)
			}
			for _, name := range append(slices.Clone(stagedNames), tc.path) {
				if _, err := os.Stat(filepath.Join(staged, name)); err != nil {
					t.Fatalf("%s is gone from the refused staging directory: %v", name, err)
				}
			}
			if err := os.RemoveAll(filepath.Join(staged, tc.entry)); err != nil {
				t.Fatal(err)
			}
			res, err := Run(ctx, opts)
			if err != nil || res.StagedDir != "" {
				t.Fatalf("the run in the directory that holds staged files only returned %+v, %v", res, err)
			}
			if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the staging directory stays after the migration: %v", err)
			}
			if got := eventTexts(t, mock.finalDBPath); got != "the hub stays in place" {
				t.Fatalf("the installed hub holds %q", got)
			}
		})
	}
}

func TestMigrationResumesTheStateOfTheReleasedDevice(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	dbPath := newHub(t, localDir)
	addEvents(t, dbPath, "a hub of the released device")
	addBlobs(t, dbPath, 1)
	mock, srv := newMockServer(t)
	mock.failChunk = 1
	opts := Options{
		Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
		ChunkBytes: 32 << 10, HTTP: srv.Client(),
	}
	if _, err := Run(ctx, opts); err == nil {
		t.Fatal("expected the first run to fail at chunk 1")
	}
	staged := filepath.Join(localDir, "migration-staging")
	seedIndex := filepath.Join(staged, seedIndexName)
	seedSnap := filepath.Join(staged, seedSnapName)

	opts.Resume = true
	if err := os.Remove(seedIndex); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, opts); !errors.Is(err, ErrStagingIncomplete) {
		t.Fatalf("a resume without a page index and without the seed snapshot returned %v", err)
	}
	if err := store.Backup(ctx, dbPath, seedSnap, nil); err != nil {
		t.Fatal(err)
	}
	res, err := Run(ctx, opts)
	if err != nil {
		t.Fatalf("the resumed run: %v", err)
	}
	if res.ChunksSkipped != 1 || res.StagedDir != "" {
		t.Fatalf("unexpected result of the resumed run: %+v", res)
	}
	if got := eventTexts(t, mock.finalDBPath); got != "a hub of the released device" {
		t.Fatalf("the installed hub holds %q", got)
	}
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the staging directory stays after the migration: %v", err)
	}
}

func TestMigrationRefusesWhatItCannotSend(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	dbPath := newHub(t, localDir)
	mock, srv := newMockServer(t)
	if _, err := Run(ctx, Options{
		Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
		ChunkBytes: MaxChunkBytes + 1, HTTP: srv.Client(),
	}); err == nil || !strings.Contains(err.Error(), "a chunk is at most") {
		t.Fatalf("a chunk above the limit returned %v", err)
	}
	mock.failChunk = 0
	opts := Options{
		Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
		ChunkBytes: 64 << 10, HTTP: srv.Client(),
	}
	if _, err := Run(ctx, opts); err == nil {
		t.Fatal("expected the run to fail at chunk 0")
	}
	seed := filepath.Join(localDir, "migration-staging", seedCompName)
	if err := os.Remove(seed); err != nil {
		t.Fatal(err)
	}
	opts.Resume = true
	if _, err := Run(ctx, opts); !errors.Is(err, ErrStagingIncomplete) {
		t.Fatalf("a resume without the staged seed returned %v; want ErrStagingIncomplete", err)
	}
	if _, err := Run(ctx, Options{
		Endpoint: srv.URL, HubID: "hub-2", Token: "tok-1", DBPath: dbPath, StateDir: t.TempDir(),
		ChunkBytes: 64 << 10, HTTP: srv.Client(), Resume: true,
	}); !errors.Is(err, ErrNothingToResume) {
		t.Fatalf("--resume without a state returned %v; want ErrNothingToResume", err)
	}
}

type countingTransport struct{ requests atomic.Int32 }

func (c *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.requests.Add(1)
	return nil, errors.New("the test server is not reachable")
}

func TestMigrationRefusesAnEndpointWithoutHTTPS(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	opts := Options{HubID: "hub-1", Token: "tok-1", DBPath: newHub(t, localDir), StateDir: localDir}
	for _, endpoint := range []string{"http://cloud.example.com", "http://localhost:8080", "ftp://cloud.example.com"} {
		transport := &countingTransport{}
		opts.Endpoint, opts.HTTP = endpoint, &http.Client{Transport: transport}
		if _, err := Run(ctx, opts); err == nil || !strings.Contains(err.Error(), "https") {
			t.Fatalf("Run with the endpoint %q returned %v; want the refusal of the scheme", endpoint, err)
		}
		if err := Abort(ctx, opts); err == nil || !strings.Contains(err.Error(), "https") {
			t.Fatalf("Abort with the endpoint %q returned %v; want the refusal of the scheme", endpoint, err)
		}
		if got := transport.requests.Load(); got != 0 {
			t.Fatalf("the device sent %d requests with the bearer token to %q", got, endpoint)
		}
		if _, err := os.Stat(filepath.Join(localDir, "migration-staging")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the device created the staging directory before it refused the endpoint %q", endpoint)
		}
		if _, err := os.Stat(filepath.Join(localDir, "migration_state.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the device wrote a state file before it refused the endpoint %q", endpoint)
		}
	}
	for _, endpoint := range []string{"https://cloud.example.com", "http://127.0.0.1:1", "http://[::1]:1"} {
		transport := &countingTransport{}
		opts.Endpoint, opts.HTTP = endpoint, &http.Client{Transport: transport}
		if _, err := Run(ctx, opts); err == nil || !strings.Contains(err.Error(), "not reachable") {
			t.Fatalf("Run with the endpoint %q returned %v; want the error of the request", endpoint, err)
		}
		if err := Abort(ctx, opts); err == nil || strings.Contains(err.Error(), "https") {
			t.Fatalf("Abort with the endpoint %q returned %v; want the error of the missing state file", endpoint, err)
		}
		if transport.requests.Load() == 0 {
			t.Fatalf("the device sent no request to %q", endpoint)
		}
	}
}

func TestMigrationStreamsAHubWithLargeBlobs(t *testing.T) {
	ctx := context.Background()
	var peaks [2]uint64
	for i, mib := range []int{16, 64} {
		dir := t.TempDir()
		dbPath := newHub(t, dir)
		addEvents(t, dbPath, "one event next to large blobs")
		addBlobs(t, dbPath, mib)
		mock, srv := newMockServer(t)
		opts := Options{
			Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: dir,
			HTTP: srv.Client(),
		}
		var (
			res Result
			err error
			use memoryUse
		)
		use = measureBy(func() {
			res, err = Run(ctx, opts)
		})
		if err != nil {
			t.Fatalf("hub of %d MiB: Run: %v", mib, err)
		}
		peaks[i] = use.peakHeap
		t.Logf("the migration of a hub of %d MiB allocates %d MiB in total and keeps the heap at most %d MiB above the start; it sends %d chunks",
			mib, use.allocated>>20, use.peakHeap>>20, res.ChunksUploaded)
		if use.peakHeap >= 96<<20 {
			t.Fatalf("the migration of a hub of %d MiB keeps the heap %d MiB above the start", mib, use.peakHeap>>20)
		}
		if res.ChunksUploaded != mock.chunkCount || res.ChunksUploaded < mib/8 {
			t.Fatalf("hub of %d MiB: %d chunks sent, the start declared %d", mib, res.ChunksUploaded, mock.chunkCount)
		}
		fresh := filepath.Join(dir, "fresh.db")
		if err := store.Backup(ctx, dbPath, fresh, nil); err != nil {
			t.Fatal(err)
		}
		if fileSum(t, fresh) != fileSum(t, mock.finalDBPath) {
			t.Fatalf("hub of %d MiB: the installed database differs from the hub", mib)
		}
		if got := eventTexts(t, mock.finalDBPath); got != "one event next to large blobs" {
			t.Fatalf("hub of %d MiB: the installed hub holds %q", mib, got)
		}
	}
	if growth := int64(peaks[1]) - int64(peaks[0]); growth >= 16<<20 {
		t.Fatalf("the heap grows with the size of the hub: %d MiB for 16 MiB and %d MiB for 64 MiB", peaks[0]>>20, peaks[1]>>20)
	}
}

func TestHandoffBodyReturnsReadAndStatErrorsWhileKeepingMissingFilesOptional(t *testing.T) {
	ctx := context.Background()

	t.Run("missing optional files succeed", func(t *testing.T) {
		stateDir := t.TempDir()
		stagingDir := t.TempDir()
		s := &session{opts: Options{StateDir: stateDir, StagingDir: stagingDir}}
		raw, err := s.handoffBody(ctx)
		if err != nil {
			t.Fatalf("handoffBody with missing files = %v; want nil", err)
		}
		var payload struct {
			RegistryDBB64   string `json:"registry_db_b64"`
			DeviceJSONB64   string `json:"device_json_b64"`
			IdentityJSONB64 string `json:"identity_json_b64"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.RegistryDBB64 != "" || payload.DeviceJSONB64 != "" || payload.IdentityJSONB64 != "" {
			t.Fatalf("payload = %+v; want empty optional fields", payload)
		}
	})

	t.Run("present optional files are included", func(t *testing.T) {
		stateDir := t.TempDir()
		stagingDir := t.TempDir()
		reg, err := registry.Open(filepath.Join(stateDir, registry.FileName))
		if err != nil {
			t.Fatal(err)
		}
		reg.Close()
		if err := os.WriteFile(filepath.Join(stateDir, "device.json"), []byte(`{"id":"dev-1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(stateDir, "tailcat-hub"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stateDir, "tailcat-hub", "identity.json"), []byte(`{"node":"n-1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		s := &session{opts: Options{StateDir: stateDir, StagingDir: stagingDir}}
		raw, err := s.handoffBody(ctx)
		if err != nil {
			t.Fatalf("handoffBody = %v; want nil", err)
		}
		var payload struct {
			RegistryDBB64   string `json:"registry_db_b64"`
			DeviceJSONB64   string `json:"device_json_b64"`
			IdentityJSONB64 string `json:"identity_json_b64"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.RegistryDBB64 == "" || payload.DeviceJSONB64 == "" || payload.IdentityJSONB64 == "" {
			t.Fatalf("payload = %+v; want all three optional files populated", payload)
		}
	})

	t.Run("registry stat error fails handoff", func(t *testing.T) {
		stateDir := t.TempDir()
		stagingDir := t.TempDir()
		regPath := filepath.Join(stateDir, "registry.db")
		if err := os.Symlink(regPath, regPath); err != nil {
			t.Fatal(err)
		}
		s := &session{opts: Options{StateDir: stateDir, StagingDir: stagingDir}}
		if _, err := s.handoffBody(ctx); err == nil {
			t.Fatal("handoffBody with broken registry symlink loop = nil; want error")
		}
	})

	t.Run("permission errors fail handoff", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores file permission bits")
		}
		for _, tc := range []struct {
			name string
			rel  string
		}{
			{name: "device.json", rel: "device.json"},
			{name: "tailcat-hub identity.json", rel: filepath.Join("tailcat-hub", "identity.json")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				stateDir := t.TempDir()
				stagingDir := t.TempDir()
				target := filepath.Join(stateDir, tc.rel)
				if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, []byte(`{"secret":1}`), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(target, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(target, 0o600) })

				s := &session{opts: Options{StateDir: stateDir, StagingDir: stagingDir}}
				_, err := s.handoffBody(ctx)
				if !errors.Is(err, fs.ErrPermission) {
					t.Fatalf("handoffBody(%s) error = %v; want fs.ErrPermission", tc.rel, err)
				}
			})
		}
	})

	t.Run("unreadable device.json fails Run before handoff", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores file permission bits")
		}
		localDir := t.TempDir()
		dbPath := newHub(t, localDir)
		addEvents(t, dbPath, "handoff permission regression")
		devicePath := filepath.Join(localDir, "device.json")
		if err := os.WriteFile(devicePath, []byte(`{"id":"dev-1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(devicePath, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(devicePath, 0o600) })

		mock, srv := newMockServer(t)
		opts := Options{
			Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", DBPath: dbPath, StateDir: localDir,
			ChunkBytes: 64 << 10, HTTP: srv.Client(),
		}
		_, err := Run(ctx, opts)
		if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("Run error = %v; want fs.ErrPermission", err)
		}
		installs, _, _ := mock.counters()
		if installs != 0 {
			t.Fatalf("mock installs = %d; want 0 when handoffBody fails", installs)
		}
	})
}
