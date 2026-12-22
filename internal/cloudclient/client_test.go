package cloudclient

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	_ "github.com/mattn/go-sqlite3"
)

func TestEstimateEnrollAndVerifiedExport(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE sessions (id TEXT PRIMARY KEY); INSERT INTO sessions VALUES ('s1')`)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	dbRaw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	dbSum := sha256.Sum256(dbRaw)
	manifestRaw, _ := json.Marshal(map[string]any{
		"version": 1,
		"files": map[string]string{
			"hub.db": hex.EncodeToString(dbSum[:]),
		},
	})
	var tarBuf bytes.Buffer
	zw, _ := zstd.NewWriter(&tarBuf)
	tw := tar.NewWriter(zw)
	for name, data := range map[string][]byte{
		"hub.db":        dbRaw,
		"manifest.json": manifestRaw,
	} {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data))})
		_, _ = tw.Write(data)
	}
	_ = tw.Close()
	_ = zw.Close()
	archSum := sha256.Sum256(tarBuf.Bytes())
	archHex := hex.EncodeToString(archSum[:])

	var enrollAuth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/plans":
			_ = json.NewEncoder(w).Encode(PlansResponse{
				Region: "eu-central",
				Plans: map[string]PlanInfo{
					"standard_monthly": {ID: "standard_monthly", PriceCents: 500, Currency: "USD", QuotaBytes: 30_000_000_000, TaxInclusive: true},
				},
			})
		case "/v1/enrollments":
			enrollAuth = append(enrollAuth, r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(EnrollmentResponse{
				EnrollmentID: "enr-1", PollToken: "tok-1", CheckoutURL: "https://polar.sh/c/1", Region: "eu-central", Status: "pending_payment",
			})
		case "/v1/enrollments/enr-1":
			_ = json.NewEncoder(w).Encode(EnrollmentStatus{
				EnrollmentID: "enr-1", Status: "ready", HubID: "hub-1", Generation: 1, JoinCode: "ohya1.inv.addr", OwnerToken: "own-1",
			})
		case "/v1/hubs/hub-1/export":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"export_id": "exp-1", "hub_id": "hub-1", "generation": 1, "sha256": archHex,
				"download_url": "/v1/hubs/hub-1/exports/exp-1",
			})
		case "/v1/hubs/hub-1/exports/exp-1":
			_, _ = w.Write(tarBuf.Bytes())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cl, err := New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	est, err := cl.Estimate(ctx, dbPath, "standard_monthly")
	if err != nil || !est.FitsQuota || est.LocalBytes == 0 {
		t.Fatalf("Estimate = (%+v, %v)", est, err)
	}
	enr, err := cl.CreateEnrollment(ctx, EnrollmentRequest{AccountID: "a1", Plan: "standard_monthly"}, "")
	if want := (EnrollmentResponse{EnrollmentID: "enr-1", PollToken: "tok-1", CheckoutURL: "https://polar.sh/c/1",
		Region: "eu-central", Status: "pending_payment"}); err != nil || enr != want {
		t.Fatalf("CreateEnrollment = (%+v, %v); want %+v", enr, err, want)
	}
	st, err := cl.PollEnrollment(ctx, enr.EnrollmentID, enr.PollToken)
	if want := (EnrollmentStatus{EnrollmentID: "enr-1", Status: "ready", HubID: "hub-1", Generation: 1,
		JoinCode: "ohya1.inv.addr", OwnerToken: "own-1"}); err != nil || st != want {
		t.Fatalf("PollEnrollment = (%+v, %v); want %+v", st, err, want)
	}
	if _, err := cl.CreateEnrollment(ctx, EnrollmentRequest{AccountID: "a1", Plan: "standard_monthly"}, st.OwnerToken); err != nil {
		t.Fatal(err)
	}
	if len(enrollAuth) != 2 || enrollAuth[0] != "" || enrollAuth[1] != "Bearer own-1" {
		t.Fatalf("Authorization of the enrollments = %q; want none, then the owner token", enrollAuth)
	}
	if _, err := cl.PollEnrollment(ctx, "enr-missing", enr.PollToken); err == nil || !strings.Contains(err.Error(), "status 404") {
		t.Fatalf("PollEnrollment of an unknown enrollment = %v; want the 404 of the server", err)
	}
	outDir := filepath.Join(t.TempDir(), "exported")
	exp, err := cl.ExportAndVerify(ctx, "hub-1", "tok-1", outDir)
	if err != nil || exp.SHA256 != archHex {
		t.Fatalf("ExportAndVerify = (%+v, %v)", exp, err)
	}
}

type archiveMember struct {
	name string
	data []byte
	kind byte
}

type exportServer struct {
	archive      []byte
	sha          string
	delay        time.Duration
	prefix       int
	hang         bool
	downloadURL  func(hub string) string
	downloadAuth atomic.Value
}

func (s *exportServer) start(t *testing.T) *Client {
	t.Helper()
	if s.downloadURL == nil {
		s.downloadURL = func(string) string { return "/v1/hubs/hub-1/exports/exp-1" }
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/hubs/hub-1/export":
			time.Sleep(s.delay)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"export_id": "exp-1", "hub_id": "hub-1", "generation": 1, "sha256": s.sha,
				"download_url": s.downloadURL("http://" + r.Host),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/hubs/hub-1/exports/exp-1":
			s.downloadAuth.Store(r.Header.Get("Authorization"))
			time.Sleep(s.delay)
			if s.prefix > 0 {
				_, _ = w.Write(s.archive[:s.prefix])
				if s.hang {
					<-r.Context().Done()
				}
				return
			}
			_, _ = w.Write(s.archive)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	cl, err := New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return cl
}

func TestNewRefusesAnEndpointWithoutHTTPS(t *testing.T) {
	for _, endpoint := range []string{"https://cloud.example.com", "https://127.0.0.1", "http://127.0.0.1:8080", "http://[::1]:8080/"} {
		cl, err := New(endpoint)
		if err != nil || cl.Endpoint != strings.TrimRight(endpoint, "/") {
			t.Fatalf("New(%q) = %+v, %v; want a client", endpoint, cl, err)
		}
	}
	for _, tc := range []struct{ endpoint, want string }{
		{"http://cloud.example.com", "https"},
		{"http://localhost:8080", "https"},
		{"ftp://cloud.example.com", "https"},
		{"cloud.example.com", "https"},
		{"https://", "host"},
		{"://cloud.example.com", "endpoint URL"},
		{"", "required"},
	} {
		if cl, err := New(tc.endpoint); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("New(%q) = %+v, %v; want an error with %q", tc.endpoint, cl, err, tc.want)
		}
	}
}

func TestExportSendsTheBearerTokenToTheHubOriginOnly(t *testing.T) {
	archive, sum := writeArchive(t, exportMembers("hub.db", sqliteFile(t), "manifest.json", manifestFor(map[string][]byte{})))
	var otherAuth atomic.Value
	var otherHits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHits.Add(1)
		otherAuth.Store(r.Header.Get("Authorization"))
		_, _ = w.Write(archive)
	}))
	t.Cleanup(other.Close)
	cases := []struct {
		name          string
		download      func(hub string) string
		wantHubAuth   string
		wantOtherHits int32
	}{
		{name: "path on the hub", download: func(string) string { return "/v1/hubs/hub-1/exports/exp-1" }, wantHubAuth: "Bearer tok-1"},
		{name: "absolute URL of the hub", download: func(hub string) string { return hub + "/v1/hubs/hub-1/exports/exp-1" }, wantHubAuth: "Bearer tok-1"},
		{name: "URL with another host name", download: func(hub string) string {
			return strings.Replace(hub, "127.0.0.1", "localhost", 1) + "/v1/hubs/hub-1/exports/exp-1"
		}},
		{name: "URL of another origin", download: func(string) string { return other.URL + "/export" }, wantOtherHits: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &exportServer{archive: archive, sha: sum, downloadURL: tc.download}
			cl := s.start(t)
			if _, err := cl.ExportAndVerify(context.Background(), "hub-1", "tok-1", filepath.Join(t.TempDir(), "export")); err != nil {
				t.Fatalf("ExportAndVerify: %v", err)
			}
			if got, _ := s.downloadAuth.Load().(string); got != tc.wantHubAuth {
				t.Fatalf("the hub received Authorization %q; want %q", got, tc.wantHubAuth)
			}
			if got := otherHits.Load(); got != tc.wantOtherHits {
				t.Fatalf("the other origin got %d requests; want %d", got, tc.wantOtherHits)
			}
			if got, _ := otherAuth.Load().(string); got != "" {
				t.Fatalf("the other origin received Authorization %q", got)
			}
		})
	}
}

func TestExportReportsAMissingDownload(t *testing.T) {
	archive, sum := writeArchive(t, exportMembers("hub.db", sqliteFile(t), "manifest.json", manifestFor(map[string][]byte{})))
	s := &exportServer{archive: archive, sha: sum,
		downloadURL: func(string) string { return "/v1/hubs/hub-1/exports/expired" }}
	cl := s.start(t)
	outDir := filepath.Join(t.TempDir(), "export")

	_, err := cl.ExportAndVerify(context.Background(), "hub-1", "tok-1", outDir)
	if err == nil || !strings.Contains(err.Error(), "download export status 404") {
		t.Fatalf("ExportAndVerify with a missing download = %v; want the 404 of the server", err)
	}
	if entries, _ := os.ReadDir(outDir); len(entries) != 0 {
		t.Fatalf("the output directory holds %d entries after the failed download; want none", len(entries))
	}
}

func sqliteFile(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hub.db")
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE sessions (id TEXT PRIMARY KEY); INSERT INTO sessions VALUES ('s1')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func randomBytes(n int) []byte {
	buf := make([]byte, n)
	rand.NewChaCha8([32]byte{1}).Read(buf)
	return buf
}

func manifestFor(files map[string][]byte) []byte {
	digests := make(map[string]string, len(files))
	for name, data := range files {
		sum := sha256.Sum256(data)
		digests[name] = hex.EncodeToString(sum[:])
	}
	raw, _ := json.Marshal(map[string]any{"version": 1, "files": digests})
	return raw
}

func writeArchive(t *testing.T, members []archiveMember) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for _, m := range members {
		hdr := &tar.Header{Name: m.name, Mode: 0o600, Size: int64(len(m.data)), Typeflag: m.kind}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(m.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), fileDigest(buf.Bytes())
}

func fileDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func exportMembers(pairs ...any) []archiveMember {
	members := make([]archiveMember, 0, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		members = append(members, archiveMember{name: pairs[i].(string), data: pairs[i+1].([]byte)})
	}
	return members
}

func outputDirNames(t *testing.T, outDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names
}

func TestExportVerifiesTheDatabaseOfItsOwnPath(t *testing.T) {
	badDB := []byte("not a sqlite database")
	corrupt, corruptSum := writeArchive(t, exportMembers("hub.db", badDB, "manifest.json", manifestFor(map[string][]byte{"hub.db": badDB})))
	for _, name := range []string{"hash#out", "out%41dir", "plain", "question?out"} {
		base := t.TempDir()
		cl := (&exportServer{archive: corrupt, sha: corruptSum}).start(t)
		outDir := filepath.Join(base, name)
		if _, err := cl.ExportAndVerify(context.Background(), "hub-1", "tok-1", outDir); err == nil || !strings.Contains(err.Error(), "integrity check failed") {
			t.Fatalf("output directory %q: ExportAndVerify = %v; want a failed integrity check", name, err)
		}
		if got := outputDirNames(t, base); !slices.Equal(got, []string{name}) {
			t.Fatalf("the parent of %q holds %v; the integrity check must create no file", name, got)
		}
		if got := outputDirNames(t, outDir); len(got) != 0 {
			t.Fatalf("the output directory holds %v after the failed check", got)
		}
	}
	t.Chdir(t.TempDir())
	cl := (&exportServer{archive: corrupt, sha: corruptSum}).start(t)
	if _, err := cl.ExportAndVerify(context.Background(), "hub-1", "tok-1", "export"); err == nil || !strings.Contains(err.Error(), "integrity check failed") {
		t.Fatalf("ExportAndVerify into a relative path = %v; want a failed integrity check", err)
	}
	sound, soundSum := writeArchive(t, exportMembers("hub.db", sqliteFile(t), "manifest.json", manifestFor(map[string][]byte{})))
	cl = (&exportServer{archive: sound, sha: soundSum}).start(t)
	if _, err := cl.ExportAndVerify(context.Background(), "hub-1", "tok-1", "export"); err != nil {
		t.Fatalf("ExportAndVerify of a sound database into a relative path: %v", err)
	}
	if got := outputDirNames(t, "export"); !slices.Equal(got, []string{"hub.db", "manifest.json"}) {
		t.Fatalf("the output directory holds %v", got)
	}
}

func TestExportKeepsTheOldFilesWhenAMemberIsADirectory(t *testing.T) {
	dbRaw := sqliteFile(t)
	regRaw := randomBytes(64 << 10)
	manifest := manifestFor(map[string][]byte{"hub.db": dbRaw, "registry.db": regRaw})
	archive, sum := writeArchive(t, exportMembers("hub.db", dbRaw, "registry.db", regRaw, "manifest.json", manifest))
	cl := (&exportServer{archive: archive, sha: sum}).start(t)
	outDir := filepath.Join(t.TempDir(), "export")
	if err := os.MkdirAll(filepath.Join(outDir, "registry.db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "registry.db", "keep"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := map[string][]byte{"hub.db": []byte("old hub"), "manifest.json": []byte("old manifest")}
	for name, body := range old {
		if err := os.WriteFile(filepath.Join(outDir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cl.ExportAndVerify(context.Background(), "hub-1", "tok-1", outDir); err == nil ||
		!strings.Contains(err.Error(), "registry.db in the output directory is a directory") {
		t.Fatalf("ExportAndVerify = %v; want an error that names the directory registry.db", err)
	}
	for name, body := range old {
		if got, err := os.ReadFile(filepath.Join(outDir, name)); err != nil || !bytes.Equal(got, body) {
			t.Fatalf("%s changed: %q, %v", name, got, err)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(outDir, "registry.db", "keep")); err != nil || string(raw) != "keep" {
		t.Fatalf("the directory registry.db changed: %q, %v", raw, err)
	}
	if got := outputDirNames(t, outDir); !slices.Equal(got, []string{"hub.db", "manifest.json", "registry.db"}) {
		t.Fatalf("the output directory holds %v", got)
	}
}

func TestExportMovesNoFileWhenAMemberIsADirectory(t *testing.T) {
	base := t.TempDir()
	outDir, stage := filepath.Join(base, "out"), filepath.Join(base, "stage")
	for _, dir := range []string{outDir, stage, filepath.Join(outDir, "registry.db")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	members := []string{"SHA256SUMS", "hub.db", "manifest.json", "registry.db"}
	for _, name := range members {
		if err := os.WriteFile(filepath.Join(stage, name), []byte("new "+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := map[string]string{"hub.db": "old hub", "manifest.json": "old manifest"}
	for name, body := range old {
		if err := os.WriteFile(filepath.Join(outDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := publishExport(stage, outDir, members)
	if err == nil || !strings.Contains(err.Error(), "registry.db in the output directory is a directory") {
		t.Fatalf("publishExport = %v; want the error that names the directory registry.db", err)
	}
	for name, body := range old {
		if got, err := os.ReadFile(filepath.Join(outDir, name)); err != nil || string(got) != body {
			t.Fatalf("%s in the output directory is %q (%v); a refused publish must not change it", name, got, err)
		}
	}
	if got := outputDirNames(t, outDir); !slices.Equal(got, []string{"hub.db", "manifest.json", "registry.db"}) {
		t.Fatalf("the output directory holds %v", got)
	}
	for _, name := range members {
		got, err := os.ReadFile(filepath.Join(stage, name))
		if err != nil || string(got) != "new "+name {
			t.Fatalf("%s in the stage is %q (%v); the check of every name runs before the first move", name, got, err)
		}
	}
	if got := outputDirNames(t, stage); !slices.Equal(got, members) {
		t.Fatalf("the stage holds %v; a refused publish must create no directory for old files", got)
	}
}

func TestPublishExportMovesTheOldFilesBack(t *testing.T) {
	base := t.TempDir()
	outDir, stage := filepath.Join(base, "out"), filepath.Join(base, "stage")
	old := map[string]string{"hub.db": "old hub", "manifest.json": "old manifest", "registry.db": "old registry"}
	staged := map[string]string{"hub.db": "new hub", "registry.db": "new registry"}
	for _, dir := range []string{outDir, stage} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range old {
		if err := os.WriteFile(filepath.Join(outDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range staged {
		if err := os.WriteFile(filepath.Join(stage, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := publishExport(stage, outDir, []string{"hub.db", "manifest.json", "registry.db"})
	if err == nil || !strings.Contains(err.Error(), "manifest.json") {
		t.Fatalf("publishExport = %v; want the error of the missing staged member", err)
	}
	for name, body := range old {
		if got, err := os.ReadFile(filepath.Join(outDir, name)); err != nil || string(got) != body {
			t.Fatalf("%s is %q after the failed publish (%v); want the old file", name, got, err)
		}
	}
	if got := outputDirNames(t, outDir); !slices.Equal(got, []string{"hub.db", "manifest.json", "registry.db"}) {
		t.Fatalf("the output directory holds %v", got)
	}
}

func TestExportStreamsIntoTheOutputDirectory(t *testing.T) {
	dbRaw := sqliteFile(t)
	regRaw := randomBytes(64 << 20)
	manifest := manifestFor(map[string][]byte{"hub.db": dbRaw, "registry.db": regRaw})
	orders := [][]string{
		{"hub.db", "registry.db", "manifest.json", "SHA256SUMS"},
		{"manifest.json", "registry.db", "hub.db", "SHA256SUMS"},
	}
	for _, order := range orders {
		data := map[string][]byte{"hub.db": dbRaw, "registry.db": regRaw, "manifest.json": manifest, "SHA256SUMS": []byte("sums\n")}
		members := make([]archiveMember, 0, len(order))
		for _, name := range order {
			members = append(members, archiveMember{name: name, data: data[name]})
		}
		archive, sum := writeArchive(t, members)
		cl := (&exportServer{archive: archive, sha: sum}).start(t)
		outDir := filepath.Join(t.TempDir(), "export")
		stale := filepath.Join(outDir, exportStagePrefix+"stale")
		if err := os.MkdirAll(stale, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stale, "hub.db"), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}

		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		exp, err := cl.ExportAndVerify(context.Background(), "hub-1", "tok-1", outDir)
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatalf("order %v: ExportAndVerify: %v", order, err)
		}
		allocated := after.TotalAlloc - before.TotalAlloc
		t.Logf("order %v: the export of a file of 64 MiB allocates %d MiB", order, allocated>>20)
		if allocated >= 16<<20 {
			t.Fatalf("order %v: the export of a file of 64 MiB allocates %d MiB", order, allocated>>20)
		}
		if exp.SHA256 != sum || exp.ExportID != "exp-1" || exp.OutDir != outDir {
			t.Fatalf("order %v: ExportAndVerify = %+v", order, exp)
		}
		slices.Sort(order)
		if got := outputDirNames(t, outDir); strings.Join(got, ",") != strings.Join(order, ",") {
			t.Fatalf("order %v: the output directory holds %v", order, got)
		}
		for name, want := range data {
			got, err := os.ReadFile(filepath.Join(outDir, name))
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("order %v: %s differs from the member of the archive (%v)", order, name, err)
			}
		}
	}
}

func headerOnlyArchive(t *testing.T, name string, size int64) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: size}); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = zw.Close()
	return buf.Bytes()
}

func TestExportKeepsTheOutputDirectoryCleanAfterAFailure(t *testing.T) {
	dbRaw := sqliteFile(t)
	regRaw := randomBytes(2 << 20)
	goodManifest := manifestFor(map[string][]byte{"hub.db": dbRaw, "registry.db": regRaw})
	wrongManifest := manifestFor(map[string][]byte{"hub.db": dbRaw, "registry.db": randomBytes(4096)})
	badDB := []byte("not a sqlite database")

	type failure struct {
		name        string
		members     []archiveMember
		raw         []byte
		wrongDigest bool
		prefix      int
		wantText    string
	}
	cases := []failure{
		{name: "wrong archive digest", members: exportMembers("hub.db", dbRaw, "manifest.json", goodManifest), wrongDigest: true, wantText: "archive sha256"},
		{name: "file digest mismatch", members: exportMembers("hub.db", dbRaw, "registry.db", regRaw, "manifest.json", wrongManifest), wantText: "sha256 mismatch"},
		{name: "file of the manifest missing", members: exportMembers("hub.db", dbRaw, "manifest.json", goodManifest), wantText: "export missing registry.db"},
		{name: "manifest missing", members: exportMembers("hub.db", dbRaw, "registry.db", regRaw), wantText: "missing manifest.json"},
		{name: "path with a directory", members: []archiveMember{
			{name: "dir/hub.db", data: dbRaw}, {name: "manifest.json", data: manifestFor(map[string][]byte{"dir/hub.db": dbRaw})},
		}, wantText: "unsafe archive path"},
		{name: "directory member", members: []archiveMember{
			{name: "hub.db", kind: tar.TypeDir}, {name: "manifest.json", data: []byte(`{"files":{}}`)},
		}, wantText: "unsafe archive path"},
		{name: "corrupt database", members: exportMembers("hub.db", badDB, "manifest.json", manifestFor(map[string][]byte{"hub.db": badDB})), wantText: "integrity check failed"},
		{name: "member shorter than its header", members: exportMembers("registry.db", regRaw, "manifest.json", goodManifest), prefix: 64 << 10, wantText: "unexpected EOF"},
		{name: "file larger than the free space", raw: headerOnlyArchive(t, "hub.db", 1<<62), wantText: "free"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.raw
			if raw == nil {
				raw, _ = writeArchive(t, tc.members)
			}
			sum := fileDigest(raw)
			if tc.wrongDigest {
				first := byte('0')
				if sum[0] == '0' {
					first = '1'
				}
				sum = string(first) + sum[1:]
			}
			cl := (&exportServer{archive: raw, sha: sum, prefix: tc.prefix}).start(t)
			outDir := filepath.Join(t.TempDir(), "export")
			if _, err := cl.ExportAndVerify(context.Background(), "hub-1", "tok-1", outDir); err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("ExportAndVerify = %v, want an error with %q", err, tc.wantText)
			}
			if got := outputDirNames(t, outDir); len(got) != 0 {
				t.Fatalf("the output directory holds %v after the failure", got)
			}
		})
	}
}

func TestExportHasNoFixedTimeout(t *testing.T) {
	archive, sum := writeArchive(t, exportMembers("hub.db", sqliteFile(t), "manifest.json", manifestFor(map[string][]byte{})))
	cl := (&exportServer{archive: archive, sha: sum, delay: 150 * time.Millisecond}).start(t)
	cl.HTTP = &http.Client{Timeout: 20 * time.Millisecond}
	outDir := filepath.Join(t.TempDir(), "export")
	if _, err := cl.ExportAndVerify(context.Background(), "hub-1", "tok-1", outDir); err != nil {
		t.Fatalf("ExportAndVerify: %v", err)
	}
	if got := outputDirNames(t, outDir); !slices.Equal(got, []string{"hub.db", "manifest.json"}) {
		t.Fatalf("the output directory holds %v; the download did not finish", got)
	}
}

func TestExportStopsOnAnInterrupt(t *testing.T) {
	archive, sum := writeArchive(t, exportMembers("registry.db", randomBytes(1<<20), "manifest.json", manifestFor(map[string][]byte{})))
	cl := (&exportServer{archive: archive, sha: sum, prefix: 256 << 10, hang: true}).start(t)
	outDir := filepath.Join(t.TempDir(), "export")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var staged atomic.Bool
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if path := stagedFile(t, outDir); path != "" {
				if info, err := os.Stat(path); err == nil && info.Size() > 0 {
					staged.Store(true)
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	if _, err := cl.ExportAndVerify(ctx, "hub-1", "tok-1", outDir); !errors.Is(err, context.Canceled) {
		t.Fatalf("ExportAndVerify = %v, want context.Canceled", err)
	}
	if !staged.Load() {
		t.Fatal("the download did not write a byte before the interrupt")
	}
	if got := outputDirNames(t, outDir); len(got) != 0 {
		t.Fatalf("the output directory holds %v after the interrupt", got)
	}
}

func stagedFile(t *testing.T, outDir string) string {
	t.Helper()
	stages, err := filepath.Glob(filepath.Join(outDir, exportStagePrefix+"*", "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if len(stages) == 0 {
		return ""
	}
	return stages[0]
}

func TestPublishExportRetainsFilesAfterFailedRollback(t *testing.T) {
	out := t.TempDir()
	stage, err := openExportStage(out)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(out, "hub.db")
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	var saved string
	rename := func(from, to string) error {
		if to == target && filepath.Dir(from) != stage {
			saved = from
			return os.ErrPermission
		}
		return os.Rename(from, to)
	}
	err = publishExportWithRename(stage, out, []string{"hub.db"}, rename)
	if !errors.Is(err, os.ErrPermission) || saved == "" || !strings.Contains(err.Error(), filepath.Dir(saved)) {
		t.Fatalf("missing recovery path: %v", err)
	}
	if _, err := openExportStage(out); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(saved); err != nil || string(got) != "original" {
		t.Fatalf("saved file: %q, %v", got, err)
	}
}
