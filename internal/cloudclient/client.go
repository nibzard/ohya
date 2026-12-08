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
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	_ "github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/store"
)

type PlanInfo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	PriceCents    int64  `json:"price_cents"`
	Currency      string `json:"currency"`
	Interval      string `json:"interval"`
	QuotaBytes    int64  `json:"quota_bytes"`
	TaxInclusive  bool   `json:"tax_inclusive"`
	RetentionDays int    `json:"retention_days"`
	ExportDays    int    `json:"export_days"`
	GraceDays     int    `json:"grace_days"`
}

type PlansResponse struct {
	Region string              `json:"region"`
	Plans  map[string]PlanInfo `json:"plans"`
}

type EnrollmentRequest struct {
	AccountID  string `json:"account_id"`
	Email      string `json:"email"`
	Plan       string `json:"plan"`
	Region     string `json:"region,omitempty"`
	LocalBytes int64  `json:"local_bytes,omitempty"`
	SuccessURL string `json:"success_url,omitempty"`
}

type EnrollmentResponse struct {
	EnrollmentID           string   `json:"enrollment_id"`
	PollToken              string   `json:"poll_token"`
	CheckoutID             string   `json:"checkout_id,omitempty"`
	CheckoutURL            string   `json:"checkout_url,omitempty"`
	Region                 string   `json:"region"`
	Plan                   PlanInfo `json:"plan"`
	EstimatedTransferBytes int64    `json:"estimated_transfer_bytes"`
	Status                 string   `json:"status"`
}

type EnrollmentStatus struct {
	EnrollmentID string `json:"enrollment_id"`
	Status       string `json:"status"`
	Plan         string `json:"plan"`
	Region       string `json:"region"`
	HubID        string `json:"hub_id,omitempty"`
	Generation   uint64 `json:"generation,omitempty"`
	ErrorKind    string `json:"error_kind,omitempty"`
	JoinCode     string `json:"join_code,omitempty"`
}

type Estimate struct {
	Region                 string   `json:"region"`
	Plan                   PlanInfo `json:"plan"`
	LocalBytes             int64    `json:"local_bytes"`
	EstimatedTransferBytes int64    `json:"estimated_transfer_bytes"`
	FitsQuota              bool     `json:"fits_quota"`
}

type ExportSummary struct {
	ExportID   string `json:"export_id"`
	HubID      string `json:"hub_id"`
	Generation uint64 `json:"generation"`
	SHA256     string `json:"sha256"`
	OutDir     string `json:"out_dir"`
}

type Client struct {
	Endpoint string
	HTTP     *http.Client
}

func New(endpoint string) (*Client, error) {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if endpoint == "" {
		return nil, errors.New("cloudclient: endpoint URL is required")
	}
	return &Client{
		Endpoint: endpoint,
		HTTP:     &http.Client{Timeout: 60 * time.Second},
	}, nil
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 60 * time.Second}
}

func (c *Client) Plans(ctx context.Context) (PlansResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Endpoint+"/v1/plans", nil)
	if err != nil {
		return PlansResponse{}, err
	}
	var out PlansResponse
	if err := c.doJSON(req, &out); err != nil {
		return PlansResponse{}, err
	}
	return out, nil
}

func (c *Client) Estimate(ctx context.Context, dbPath, planID string) (Estimate, error) {
	plans, err := c.Plans(ctx)
	if err != nil {
		return Estimate{}, err
	}
	plan, ok := plans.Plans[planID]
	if !ok {
		return Estimate{}, fmt.Errorf("cloudclient: unknown plan %q", planID)
	}
	var localBytes int64
	if dbPath != "" {
		if _, err := os.Stat(dbPath); err == nil {
			localBytes, err = store.DatabaseBytes(dbPath)
			if err != nil {
				return Estimate{}, err
			}
		}
	}
	est := localBytes / 4
	if localBytes > 0 && est == 0 {
		est = localBytes
	}
	return Estimate{
		Region:                 plans.Region,
		Plan:                   plan,
		LocalBytes:             localBytes,
		EstimatedTransferBytes: est,
		FitsQuota:              localBytes <= plan.QuotaBytes,
	}, nil
}

func (c *Client) CreateEnrollment(ctx context.Context, body EnrollmentRequest) (EnrollmentResponse, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return EnrollmentResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint+"/v1/enrollments", bytes.NewReader(raw))
	if err != nil {
		return EnrollmentResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	var out EnrollmentResponse
	if err := c.doJSON(req, &out); err != nil {
		return EnrollmentResponse{}, err
	}
	return out, nil
}

func (c *Client) PollEnrollment(ctx context.Context, enrollmentID, pollToken string) (EnrollmentStatus, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Endpoint+"/v1/enrollments/"+enrollmentID, nil)
	if err != nil {
		return EnrollmentStatus{}, err
	}
	req.Header.Set("Authorization", "Bearer "+pollToken)
	var out EnrollmentStatus
	if err := c.doJSON(req, &out); err != nil {
		return EnrollmentStatus{}, err
	}
	return out, nil
}

func (c *Client) HubStatus(ctx context.Context, hubID, token string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Endpoint+"/v1/hubs/"+hubID+"/status", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var out map[string]any
	if err := c.doJSON(req, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) ExportAndVerify(ctx context.Context, hubID, token, outDir string) (ExportSummary, error) {
	if outDir == "" {
		return ExportSummary{}, errors.New("cloudclient: outDir is required")
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return ExportSummary{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint+"/v1/hubs/"+hubID+"/export", nil)
	if err != nil {
		return ExportSummary{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var created struct {
		ExportID    string `json:"export_id"`
		HubID       string `json:"hub_id"`
		Generation  uint64 `json:"generation"`
		SHA256      string `json:"sha256"`
		DownloadURL string `json:"download_url"`
	}
	if err := c.doJSON(req, &created); err != nil {
		return ExportSummary{}, err
	}

	dlURL := created.DownloadURL
	if strings.HasPrefix(dlURL, "/") {
		dlURL = c.Endpoint + dlURL
	}
	dlReq, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return ExportSummary{}, err
	}
	dlReq.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.httpClient().Do(dlReq)
	if err != nil {
		return ExportSummary{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return ExportSummary{}, fmt.Errorf("cloudclient: download export status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	archiveBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return ExportSummary{}, err
	}
	sum := sha256.Sum256(archiveBytes)
	gotSHA := hex.EncodeToString(sum[:])
	if gotSHA != created.SHA256 {
		return ExportSummary{}, fmt.Errorf("cloudclient: export archive sha256 %s != expected %s", gotSHA, created.SHA256)
	}

	if err := extractAndVerifyTarZst(ctx, archiveBytes, outDir); err != nil {
		return ExportSummary{}, err
	}
	return ExportSummary{
		ExportID:   created.ExportID,
		HubID:      created.HubID,
		Generation: created.Generation,
		SHA256:     gotSHA,
		OutDir:     outDir,
	}, nil
}

func extractAndVerifyTarZst(ctx context.Context, archiveBytes []byte, outDir string) error {
	zr, err := zstd.NewReader(bytes.NewReader(archiveBytes))
	if err != nil {
		return err
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	files := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := filepath.Base(hdr.Name)
		if name == "." || name == ".." || name != hdr.Name {
			return fmt.Errorf("cloudclient: unsafe archive path %q", hdr.Name)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		files[name] = data
	}
	manifestRaw, ok := files["manifest.json"]
	if !ok {
		return errors.New("cloudclient: export missing manifest.json")
	}
	var manifest struct {
		Files map[string]string `json:"files"`
	}
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return err
	}
	for name, wantSHA := range manifest.Files {
		data, ok := files[name]
		if !ok {
			return fmt.Errorf("cloudclient: export missing %s", name)
		}
		s := sha256.Sum256(data)
		if hex.EncodeToString(s[:]) != wantSHA {
			return fmt.Errorf("cloudclient: export file %s sha256 mismatch", name)
		}
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(outDir, name), data, 0o600); err != nil {
			return err
		}
	}
	dbPath := filepath.Join(outDir, "hub.db")
	if _, ok := files["hub.db"]; ok {
		db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(dbPath)+"?mode=ro")
		if err != nil {
			return err
		}
		defer db.Close()
		var check string
		if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
			return fmt.Errorf("cloudclient: exported hub.db integrity check failed (%q, %v)", check, err)
		}
	}
	return nil
}

func (c *Client) doJSON(req *http.Request, out any) error {
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Error.Message != "" {
			return fmt.Errorf("cloudclient: %s (%s)", apiErr.Error.Message, apiErr.Error.Code)
		}
		return fmt.Errorf("cloudclient: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(body, out)
}
