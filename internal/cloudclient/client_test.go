package cloudclient

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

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
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(EnrollmentResponse{
				EnrollmentID: "enr-1", PollToken: "tok-1", CheckoutURL: "https://polar.sh/c/1", Region: "eu-central", Status: "pending_payment",
			})
		case "/v1/enrollments/enr-1":
			_ = json.NewEncoder(w).Encode(EnrollmentStatus{
				EnrollmentID: "enr-1", Status: "ready", HubID: "hub-1", Generation: 1, JoinCode: "ohya1.inv.addr",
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
	enr, err := cl.CreateEnrollment(ctx, EnrollmentRequest{AccountID: "a1", Plan: "standard_monthly"})
	if err != nil || enr.EnrollmentID != "enr-1" {
		t.Fatalf("CreateEnrollment = (%+v, %v)", enr, err)
	}
	st, err := cl.PollEnrollment(ctx, "enr-1", "tok-1")
	if err != nil || st.Status != "ready" || st.HubID != "hub-1" {
		t.Fatalf("PollEnrollment = (%+v, %v)", st, err)
	}
	outDir := filepath.Join(t.TempDir(), "exported")
	exp, err := cl.ExportAndVerify(ctx, "hub-1", "tok-1", outDir)
	if err != nil || exp.SHA256 != archHex {
		t.Fatalf("ExportAndVerify = (%+v, %v)", exp, err)
	}
}
