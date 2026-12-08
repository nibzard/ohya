package migrate

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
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
	"github.com/nibzard/ohya/internal/cloudclient"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/registry"
	"github.com/nibzard/ohya/internal/store"
)

type mockMigrationServer struct {
	mu          sync.Mutex
	seedSHA     string
	chunkCount  int
	chunks      map[int][]byte
	deltas      [][]byte
	failChunk2  bool
	aborted     bool
	handedOff   bool
	finalDBPath string
	exportDir   string
}

func (m *mockMigrationServer) handler(t *testing.T) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/v1/hubs/hub-1/migrations" && r.Method == http.MethodPost:
			var req struct {
				SeedSHA256 string `json:"seed_sha256"`
				ChunkCount int    `json:"chunk_count"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.mu.Lock()
			m.seedSHA = req.SeedSHA256
			m.chunkCount = req.ChunkCount
			m.chunks = map[int][]byte{}
			m.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"migration_id": "mig-1"})

		case strings.HasPrefix(p, "/v1/hubs/hub-1/migrations/mig-1/chunks/") && r.Method == http.MethodPut:
			idxStr := strings.TrimPrefix(p, "/v1/hubs/hub-1/migrations/mig-1/chunks/")
			idx, _ := strconv.Atoi(idxStr)
			body, _ := io.ReadAll(r.Body)
			m.mu.Lock()
			if m.failChunk2 && idx == 2 {
				m.failChunk2 = false
				m.mu.Unlock()
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			m.chunks[idx] = body
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"chunk_idx": idx, "received": true})

		case p == "/v1/hubs/hub-1/migrations/mig-1/deltas" && r.Method == http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			m.mu.Lock()
			m.deltas = append(m.deltas, body)
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"applied": true})

		case p == "/v1/hubs/hub-1/migrations/mig-1/abort" && r.Method == http.MethodPost:
			m.mu.Lock()
			m.aborted = true
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "aborted"})

		case p == "/v1/hubs/hub-1/migrations/mig-1/handoff" && r.Method == http.MethodPost:
			var req struct {
				FinalDeltaB64 string `json:"final_delta_b64"`
				RegistryB64   string `json:"registry_db_b64"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.mu.Lock()
			var compressed bytes.Buffer
			for i := 0; i < m.chunkCount; i++ {
				compressed.Write(m.chunks[i])
			}
			dec, _ := zstd.NewReader(&compressed)
			rawSeed, _ := io.ReadAll(dec)
			dec.Close()
			_ = os.WriteFile(m.finalDBPath, rawSeed, 0o600)
			for _, d := range m.deltas {
				applyTestDelta(t, m.finalDBPath, d)
			}
			finalDelta, _ := base64.StdEncoding.DecodeString(req.FinalDeltaB64)
			applyTestDelta(t, m.finalDBPath, finalDelta)
			m.handedOff = true
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hub_id": "hub-1", "generation": 2, "join_code": "ohya1.inv.addr",
			})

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

func applyTestDelta(t *testing.T, dbPath string, comp []byte) {
	t.Helper()
	dec, _ := zstd.NewReader(bytes.NewReader(comp))
	raw, err := io.ReadAll(dec)
	dec.Close()
	if err != nil {
		t.Fatal(err)
	}
	off := len(deltaMagic) + 24
	ps := int(binary.BigEndian.Uint32(raw[off : off+4]))
	pc := int64(binary.BigEndian.Uint64(raw[off+4 : off+12]))
	dc := int64(binary.BigEndian.Uint64(raw[off+12 : off+20]))
	off += 20
	f, err := os.OpenFile(dbPath, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	_ = f.Truncate(pc * int64(ps))
	for i := int64(0); i < dc; i++ {
		pno := int64(binary.BigEndian.Uint64(raw[off : off+8]))
		off += 8
		_, _ = f.WriteAt(raw[off:off+ps], pno*int64(ps))
		off += ps
	}
}

func TestMigrationResumeExpiredHistoryRollbackAndExport(t *testing.T) {
	ctx := context.Background()
	localDir := t.TempDir()
	dbPath := filepath.Join(localDir, "hub.db")
	db, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	reg, err := registry.Open(filepath.Join(localDir, registry.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	if err := db.RegisterSource(ctx, "src-expired", "dev-1", "claude-code", "/deleted/expired.jsonl"); err != nil {
		t.Fatal(err)
	}
	rawExpired := `{"type":"user","sessionId":"expired-sess","message":{"role":"user","content":"expired historical memory"}}`
	if _, err := db.Ingest(ctx, store.Batch{
		SourceID: "src-expired", DeviceID: "dev-1",
		Events: []store.Event{{
			Offset: 0, End: int64(len(rawExpired)) + 1,
			NativeID: "expired-sess", Kind: "message", Role: "user",
			Text: "expired historical memory", RawJSON: rawExpired, ParserVersion: 1,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Annotate(ctx, "dev-1", []store.AnnotationOp{{
		Op: "upsert", EventID: 1, Namespace: "tags", Key: "migrated", Value: `{"keep":true}`,
	}}); err != nil {
		t.Fatal(err)
	}

	mock := &mockMigrationServer{
		failChunk2:  true,
		finalDBPath: filepath.Join(t.TempDir(), "migrated.db"),
		exportDir:   t.TempDir(),
	}
	srv := httptest.NewServer(mock.handler(t))
	defer srv.Close()

	abortOpts := Options{
		Endpoint:   srv.URL,
		HubID:      "hub-1",
		Token:      "tok-1",
		DBPath:     dbPath,
		StateDir:   localDir,
		ChunkBytes: 512,
	}
	if _, err := Run(ctx, abortOpts); err == nil {
		t.Fatal("expected first run to fail at chunk 2")
	}

	abortDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(abortDir, "migration_state.json"), []byte(`{"migration_id":"mig-1","hub_id":"hub-1","status":"seeding"}`), 0o600)
	if err := Abort(ctx, Options{Endpoint: srv.URL, HubID: "hub-1", Token: "tok-1", StateDir: abortDir}); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if !mock.aborted {
		t.Fatal("expected abort endpoint to be called")
	}

	resumeOpts := abortOpts
	resumeOpts.Resume = true
	resumeOpts.OnLiveWrite = func(ctx context.Context) error {
		rawLive := `{"type":"user","sessionId":"live-sess","message":{"role":"user","content":"live catchup write"}}`
		_, err := db.Ingest(ctx, store.Batch{
			SourceID: "src-expired", DeviceID: "dev-1",
			Events: []store.Event{{
				Offset: int64(len(rawExpired)) + 1, End: int64(len(rawExpired)+len(rawLive)) + 2,
				NativeID: "live-sess", Kind: "message", Role: "user",
				Text: "live catchup write", RawJSON: rawLive, ParserVersion: 1,
			}},
		})
		return err
	}
	res, err := Run(ctx, resumeOpts)
	if err != nil {
		t.Fatalf("Resume Run: %v", err)
	}
	if res.ChunksSkipped < 2 || res.DeltasSent != 1 || res.Generation != 2 {
		t.Fatalf("unexpected migration result: %+v", res)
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
	readers, err := expDB.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()
	eng := memory.New(readers, expDB, memory.Options{WriterID: "dev-1"})
	qres, err := eng.Query(ctx, `SELECT e.text FROM events_fts JOIN events e ON e.id = events_fts.rowid WHERE events_fts MATCH 'expired'`)
	if err != nil || qres.RowCount != 1 {
		t.Fatalf("search expired session on exported DB: res=%+v err=%v", qres, err)
	}
	_ = sql.ErrNoRows
	_ = errors.New("")
	_ = time.Now()
}
