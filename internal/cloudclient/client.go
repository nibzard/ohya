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
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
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
	OwnerToken   string `json:"owner_token,omitempty"`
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

const (
	exportStagePrefix = ".ohya-export-"
	previousDirPrefix = ".ohya-previous-"
	manifestMax       = 1 << 20
)

type Client struct {
	Endpoint string
	HTTP     *http.Client
}

func New(endpoint string) (*Client, error) {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if err := ValidateEndpoint(endpoint); err != nil {
		return nil, err
	}
	return &Client{
		Endpoint: endpoint,
		HTTP:     &http.Client{Timeout: 60 * time.Second},
	}, nil
}

func ValidateEndpoint(endpoint string) error {
	if endpoint == "" {
		return errors.New("cloudclient: endpoint URL is required")
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("cloudclient: endpoint URL: %w", err)
	}
	if !safeEndpointScheme(u) {
		return fmt.Errorf("cloudclient: endpoint scheme %q is not allowed; use https, or http on a loopback IP address", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("cloudclient: endpoint URL has no host")
	}
	return nil
}

func safeEndpointScheme(u *url.URL) bool {
	if u.Scheme == "https" {
		return true
	}
	return u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback()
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

func (c *Client) CreateEnrollment(ctx context.Context, body EnrollmentRequest, ownerToken string) (EnrollmentResponse, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return EnrollmentResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint+"/v1/enrollments", bytes.NewReader(raw))
	if err != nil {
		return EnrollmentResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if ownerToken != "" {
		req.Header.Set("Authorization", "Bearer "+ownerToken)
	}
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
	long := *c.httpClient()
	long.Timeout = 0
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
	if err := sendJSON(&long, req, &created); err != nil {
		return ExportSummary{}, err
	}

	base, err := url.Parse(c.Endpoint)
	if err != nil {
		return ExportSummary{}, err
	}
	ref, err := url.Parse(created.DownloadURL)
	if err != nil {
		return ExportSummary{}, err
	}
	download := base.ResolveReference(ref)
	dlReq, err := http.NewRequestWithContext(ctx, http.MethodGet, download.String(), nil)
	if err != nil {
		return ExportSummary{}, err
	}
	if download.Scheme == base.Scheme && download.Host == base.Host {
		dlReq.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := long.Do(dlReq)
	if err != nil {
		return ExportSummary{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return ExportSummary{}, fmt.Errorf("cloudclient: download export status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	stage, err := openExportStage(outDir)
	if err != nil {
		return ExportSummary{}, err
	}
	defer os.RemoveAll(stage)
	archiveHash := sha256.New()
	files, err := extractArchive(ctx, io.TeeReader(resp.Body, archiveHash), stage)
	if err != nil {
		return ExportSummary{}, err
	}
	gotSHA := hex.EncodeToString(archiveHash.Sum(nil))
	if gotSHA != created.SHA256 {
		return ExportSummary{}, fmt.Errorf("cloudclient: export archive sha256 %s != expected %s", gotSHA, created.SHA256)
	}
	if err := verifyStagedExport(ctx, files, stage); err != nil {
		return ExportSummary{}, err
	}
	if err := publishExport(stage, outDir, slices.Sorted(maps.Keys(files))); err != nil {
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

func openExportStage(outDir string) (string, error) {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), exportStagePrefix) {
			if err := os.RemoveAll(filepath.Join(outDir, entry.Name())); err != nil {
				return "", err
			}
		}
	}
	return os.MkdirTemp(outDir, exportStagePrefix+"-")
}

func publishExport(stage, outDir string, names []string) error {
	return publishExportWithRename(stage, outDir, names, os.Rename)
}

func publishExportWithRename(stage, outDir string, names []string, rename func(string, string) error) error {
	for _, name := range names {
		info, err := os.Lstat(filepath.Join(outDir, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && info.IsDir() {
			return fmt.Errorf("cloudclient: %s in the output directory is a directory", name)
		}
	}
	previous, err := os.MkdirTemp(outDir, previousDirPrefix)
	if err != nil {
		return err
	}
	replaced := make(map[string]bool)
	var touched []string
	restore := func(cause error) error {
		var failures []error
		for _, name := range touched {
			target := filepath.Join(outDir, name)
			if replaced[name] {
				if err := rename(filepath.Join(previous, name), target); err != nil {
					failures = append(failures, err)
				}
			} else if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, err)
			}
		}
		if len(failures) > 0 {
			return errors.Join(cause, fmt.Errorf("cloudclient: rollback failed, recover previous files from %s: %w", previous, errors.Join(failures...)))
		}
		return errors.Join(cause, os.Remove(previous))
	}
	for _, name := range names {
		target := filepath.Join(outDir, name)
		if err := rename(target, filepath.Join(previous, name)); err == nil {
			replaced[name] = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return restore(err)
		}
		touched = append(touched, name)
		if err := rename(filepath.Join(stage, name), target); err != nil {
			return restore(err)
		}
	}
	return os.RemoveAll(previous)
}

func extractArchive(ctx context.Context, r io.Reader, stage string) (map[string]string, error) {
	zr, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	files := map[string]string{}
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg || !safeMemberName(hdr.Name) {
			return nil, fmt.Errorf("cloudclient: unsafe archive path %q", hdr.Name)
		}
		free, err := store.FreeBytes(stage)
		if err != nil {
			return nil, err
		}
		if uint64(hdr.Size) > free {
			return nil, fmt.Errorf("cloudclient: %s needs %d bytes and the export directory has %d free", hdr.Name, hdr.Size, free)
		}
		digest, err := writeMember(filepath.Join(stage, hdr.Name), tr, hdr.Size)
		if err != nil {
			return nil, err
		}
		files[hdr.Name] = digest
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		return nil, err
	}
	return files, nil
}

func safeMemberName(name string) bool {
	base := filepath.Base(name)
	return base != "." && base != ".." && base == name
}

func writeMember(path string, r io.Reader, size int64) (string, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, copyErr := io.CopyBuffer(io.MultiWriter(f, h), r, make([]byte, 64<<10))
	if err := f.Close(); copyErr == nil {
		copyErr = err
	}
	if copyErr != nil {
		return "", copyErr
	}
	if n != size {
		return "", fmt.Errorf("cloudclient: archive member %s has %d bytes and its header says %d", filepath.Base(path), n, size)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verifyStagedExport(ctx context.Context, files map[string]string, stage string) error {
	if _, ok := files["manifest.json"]; !ok {
		return errors.New("cloudclient: export missing manifest.json")
	}
	manifestRaw, err := readManifest(filepath.Join(stage, "manifest.json"))
	if err != nil {
		return err
	}
	var manifest struct {
		Files map[string]string `json:"files"`
	}
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return err
	}
	for name, wantSHA := range manifest.Files {
		gotSHA, ok := files[name]
		if !ok {
			return fmt.Errorf("cloudclient: export missing %s", name)
		}
		if gotSHA != wantSHA {
			return fmt.Errorf("cloudclient: export file %s sha256 mismatch", name)
		}
	}
	if _, ok := files["hub.db"]; !ok {
		return nil
	}
	path, err := filepath.Abs(filepath.Join(stage, "hub.db"))
	if err != nil {
		return err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	var check string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		return fmt.Errorf("cloudclient: exported hub.db integrity check failed (%q, %v)", check, err)
	}
	return nil
}

func readManifest(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, manifestMax+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > manifestMax {
		return nil, fmt.Errorf("cloudclient: manifest.json is larger than %d bytes", manifestMax)
	}
	return raw, nil
}

func (c *Client) doJSON(req *http.Request, out any) error {
	return sendJSON(c.httpClient(), req, out)
}

func sendJSON(client *http.Client, req *http.Request, out any) error {
	resp, err := client.Do(req)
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
