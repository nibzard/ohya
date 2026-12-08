package migrate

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
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	_ "github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/durablefile"
	"github.com/nibzard/ohya/internal/store"
)

const deltaMagic = "OHYAD1"

type Options struct {
	Endpoint       string
	HubID          string
	Token          string
	DBPath         string
	StateDir       string
	StagingDir     string
	ChunkBytes     int
	MaxBytesPerSec int64
	PauseWriters   func(ctx context.Context) error
	ResumeWriters  func(ctx context.Context) error
	OnLiveWrite    func(ctx context.Context) error
	HTTP           *http.Client
	Resume         bool
}

type PreflightReport struct {
	DBBytes       int64 `json:"db_bytes"`
	SchemaVersion int   `json:"schema_version"`
	SourceCount   int64 `json:"source_count"`
	FreeStaging   int64 `json:"free_staging_bytes"`
	EstTransfer   int64 `json:"estimated_transfer_bytes"`
}

type State struct {
	MigrationID    string `json:"migration_id"`
	HubID          string `json:"hub_id"`
	SeedPath       string `json:"seed_path"`
	SeedSHA256     string `json:"seed_sha256"`
	SeedSize       int64  `json:"seed_size"`
	ChunkBytes     int    `json:"chunk_bytes"`
	ChunkCount     int    `json:"chunk_count"`
	UploadedChunks []bool `json:"uploaded_chunks"`
	PageSize       int    `json:"page_size"`
	DeltaSeq       uint64 `json:"delta_seq"`
	Status         string `json:"status"`
}

type Result struct {
	MigrationID    string `json:"migration_id"`
	HubID          string `json:"hub_id"`
	Generation     uint64 `json:"generation"`
	ChunksUploaded int    `json:"chunks_uploaded"`
	ChunksSkipped  int    `json:"chunks_skipped"`
	DeltasSent     int    `json:"deltas_sent"`
	JoinCode       string `json:"join_code,omitempty"`
}

type pageIndex struct {
	pageSize  int
	pageCount int64
	hashes    [][32]byte
}

func Run(ctx context.Context, opts Options) (Result, error) {
	if opts.Endpoint == "" || opts.HubID == "" || opts.Token == "" || opts.DBPath == "" || opts.StateDir == "" {
		return Result{}, errors.New("migrate: endpoint, hub_id, token, db_path, and state_dir are required")
	}
	if opts.ChunkBytes <= 0 {
		opts.ChunkBytes = 1 << 20
	}
	if opts.StagingDir == "" {
		opts.StagingDir = filepath.Join(opts.StateDir, "migration-staging")
	}
	if err := os.MkdirAll(opts.StagingDir, 0o700); err != nil {
		return Result{}, err
	}
	httpClient := opts.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	endpoint := strings.TrimRight(opts.Endpoint, "/")
	stateFile := filepath.Join(opts.StateDir, "migration_state.json")

	pre, err := preflight(ctx, opts.DBPath, opts.StagingDir)
	if err != nil {
		return Result{}, err
	}

	var st State
	var prevIdx pageIndex
	if opts.Resume {
		raw, rerr := os.ReadFile(stateFile)
		if rerr == nil {
			_ = json.Unmarshal(raw, &st)
		}
	}

	seedSnapPath := filepath.Join(opts.StagingDir, "seed.db")
	seedCompPath := filepath.Join(opts.StagingDir, "seed.db.zst")
	if st.MigrationID == "" || st.HubID != opts.HubID || st.Status != "seeding" {
		_ = os.Remove(seedSnapPath)
		_ = os.Remove(seedCompPath)
		if err := store.BackupWithOptions(ctx, opts.DBPath, seedSnapPath, store.BackupOptions{
			MaxBytesPerSec: opts.MaxBytesPerSec,
		}); err != nil {
			return Result{}, fmt.Errorf("migrate: seed snapshot: %w", err)
		}
		rawSeed, err := os.ReadFile(seedSnapPath)
		if err != nil {
			return Result{}, err
		}
		compSeed, err := compressBytes(rawSeed)
		if err != nil {
			return Result{}, err
		}
		if err := os.WriteFile(seedCompPath, compSeed, 0o600); err != nil {
			return Result{}, err
		}
		seedSum := sha256.Sum256(compSeed)
		chunkCount := (len(compSeed) + opts.ChunkBytes - 1) / opts.ChunkBytes
		if chunkCount == 0 {
			chunkCount = 1
		}
		var initResp struct {
			MigrationID string `json:"migration_id"`
		}
		initReqBody, _ := json.Marshal(map[string]any{
			"db_bytes":       pre.DBBytes,
			"schema_version": pre.SchemaVersion,
			"source_count":   pre.SourceCount,
			"seed_sha256":    hex.EncodeToString(seedSum[:]),
			"seed_size":      len(compSeed),
			"chunk_bytes":    opts.ChunkBytes,
			"chunk_count":    chunkCount,
		})
		if err := doJSON(ctx, httpClient, http.MethodPost, endpoint+"/v1/hubs/"+opts.HubID+"/migrations", opts.Token, initReqBody, &initResp); err != nil {
			return Result{}, err
		}
		pageSize, err := readPageSize(seedSnapPath)
		if err != nil {
			return Result{}, err
		}
		prevIdx, err = buildPageIndex(seedSnapPath, pageSize)
		if err != nil {
			return Result{}, err
		}
		st = State{
			MigrationID:    initResp.MigrationID,
			HubID:          opts.HubID,
			SeedPath:       seedCompPath,
			SeedSHA256:     hex.EncodeToString(seedSum[:]),
			SeedSize:       int64(len(compSeed)),
			ChunkBytes:     opts.ChunkBytes,
			ChunkCount:     chunkCount,
			UploadedChunks: make([]bool, chunkCount),
			PageSize:       pageSize,
			DeltaSeq:       0,
			Status:         "seeding",
		}
		if err := saveState(stateFile, st); err != nil {
			return Result{}, err
		}
	} else {
		var err error
		prevIdx, err = buildPageIndex(seedSnapPath, st.PageSize)
		if err != nil {
			return Result{}, err
		}
	}

	compSeed, err := os.ReadFile(seedCompPath)
	if err != nil {
		return Result{}, err
	}
	uploaded, skipped := 0, 0
	for i := 0; i < st.ChunkCount; i++ {
		if st.UploadedChunks[i] {
			skipped++
			continue
		}
		start := i * st.ChunkBytes
		end := min(start+st.ChunkBytes, len(compSeed))
		chunk := compSeed[start:end]
		csum := sha256.Sum256(chunk)
		url := fmt.Sprintf("%s/v1/hubs/%s/migrations/%s/chunks/%d", endpoint, opts.HubID, st.MigrationID, i)
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(chunk))
		if err != nil {
			return Result{}, err
		}
		req.Header.Set("Authorization", "Bearer "+opts.Token)
		req.Header.Set("X-Chunk-SHA256", hex.EncodeToString(csum[:]))
		resp, err := httpClient.Do(req)
		if err != nil {
			return Result{}, err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return Result{}, fmt.Errorf("migrate: upload chunk %d status %d", i, resp.StatusCode)
		}
		st.UploadedChunks[i] = true
		uploaded++
		if err := saveState(stateFile, st); err != nil {
			return Result{}, err
		}
	}

	deltasSent := 0
	if opts.OnLiveWrite != nil {
		if err := opts.OnLiveWrite(ctx); err != nil {
			return Result{}, err
		}
		catchSnap := filepath.Join(opts.StagingDir, "catchup.db")
		_ = os.Remove(catchSnap)
		if err := store.BackupWithOptions(ctx, opts.DBPath, catchSnap, store.BackupOptions{MaxBytesPerSec: opts.MaxBytesPerSec}); err != nil {
			return Result{}, err
		}
		deltaBytes, nextIdx, err := buildPageDelta(catchSnap, prevIdx, st.DeltaSeq, st.DeltaSeq+1)
		if err != nil {
			return Result{}, err
		}
		if err := sendDelta(ctx, httpClient, endpoint, opts.HubID, st.MigrationID, opts.Token, deltaBytes); err != nil {
			return Result{}, err
		}
		prevIdx = nextIdx
		st.DeltaSeq++
		deltasSent++
		_ = saveState(stateFile, st)
	}

	if opts.PauseWriters != nil {
		if err := opts.PauseWriters(ctx); err != nil {
			return Result{}, err
		}
	}

	finalSnap := filepath.Join(opts.StagingDir, "final.db")
	_ = os.Remove(finalSnap)
	if err := store.BackupWithOptions(ctx, opts.DBPath, finalSnap, store.BackupOptions{MaxBytesPerSec: opts.MaxBytesPerSec}); err != nil {
		return Result{}, err
	}
	finalDelta, _, err := buildPageDelta(finalSnap, prevIdx, st.DeltaSeq, st.DeltaSeq+1)
	if err != nil {
		return Result{}, err
	}

	regSnap := filepath.Join(opts.StagingDir, "registry.db")
	_ = os.Remove(regSnap)
	var regB64 string
	if _, err := os.Stat(filepath.Join(opts.StateDir, "registry.db")); err == nil {
		if err := store.Backup(ctx, filepath.Join(opts.StateDir, "registry.db"), regSnap, nil); err != nil {
			return Result{}, err
		}
		regRaw, err := os.ReadFile(regSnap)
		if err != nil {
			return Result{}, err
		}
		regB64 = base64.StdEncoding.EncodeToString(regRaw)
	}

	var devB64, identB64 string
	if b, err := os.ReadFile(filepath.Join(opts.StateDir, "device.json")); err == nil {
		devB64 = base64.StdEncoding.EncodeToString(b)
	}
	if b, err := os.ReadFile(filepath.Join(opts.StateDir, "tailcat-hub", "identity.json")); err == nil {
		identB64 = base64.StdEncoding.EncodeToString(b)
	}

	handoffBody, _ := json.Marshal(map[string]any{
		"final_delta_b64":   base64.StdEncoding.EncodeToString(finalDelta),
		"registry_db_b64":   regB64,
		"device_json_b64":   devB64,
		"identity_json_b64": identB64,
	})
	var handoffResp struct {
		HubID      string `json:"hub_id"`
		Generation uint64 `json:"generation"`
		JoinCode   string `json:"join_code,omitempty"`
	}
	if err := doJSON(ctx, httpClient, http.MethodPost, endpoint+"/v1/hubs/"+opts.HubID+"/migrations/"+st.MigrationID+"/handoff", opts.Token, handoffBody, &handoffResp); err != nil {
		return Result{}, err
	}
	st.Status = "completed"
	_ = saveState(stateFile, st)

	return Result{
		MigrationID:    st.MigrationID,
		HubID:          handoffResp.HubID,
		Generation:     handoffResp.Generation,
		ChunksUploaded: uploaded,
		ChunksSkipped:  skipped,
		DeltasSent:     deltasSent,
		JoinCode:       handoffResp.JoinCode,
	}, nil
}

func Abort(ctx context.Context, opts Options) error {
	stateFile := filepath.Join(opts.StateDir, "migration_state.json")
	raw, err := os.ReadFile(stateFile)
	if err != nil {
		return err
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	httpClient := opts.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	url := fmt.Sprintf("%s/v1/hubs/%s/migrations/%s/abort", strings.TrimRight(opts.Endpoint, "/"), st.HubID, st.MigrationID)
	if err := doJSON(ctx, httpClient, http.MethodPost, url, opts.Token, nil, nil); err != nil {
		return err
	}
	st.Status = "aborted"
	if err := saveState(stateFile, st); err != nil {
		return err
	}
	if opts.ResumeWriters != nil {
		return opts.ResumeWriters(ctx)
	}
	return nil
}

func preflight(ctx context.Context, dbPath, stagingDir string) (PreflightReport, error) {
	dbBytes, err := store.DatabaseBytes(dbPath)
	if err != nil {
		return PreflightReport{}, err
	}
	hub, err := store.OpenReadOnly(dbPath)
	if err != nil {
		return PreflightReport{}, err
	}
	defer hub.Close()
	ver, _, err := hub.AppliedSchemaVersion(ctx)
	if err != nil {
		return PreflightReport{}, err
	}
	readers, err := hub.Reader()
	if err != nil {
		return PreflightReport{}, err
	}
	defer readers.Close()
	var sourceCount int64
	if err := readers.QueryRowContext(ctx, `SELECT count(*) FROM sources`).Scan(&sourceCount); err != nil {
		return PreflightReport{}, err
	}
	free, err := store.FreeBytes(stagingDir)
	if err != nil {
		return PreflightReport{}, err
	}
	need := uint64(dbBytes)*2 + (8 << 20)
	if free < need {
		return PreflightReport{}, fmt.Errorf("migrate: insufficient staging space: need %d, have %d", need, free)
	}
	return PreflightReport{
		DBBytes:       dbBytes,
		SchemaVersion: ver,
		SourceCount:   sourceCount,
		FreeStaging:   int64(free),
		EstTransfer:   max(dbBytes/4, 1),
	}, nil
}

func sendDelta(ctx context.Context, client *http.Client, endpoint, hubID, mid, token string, delta []byte) error {
	sum := sha256.Sum256(delta)
	url := fmt.Sprintf("%s/v1/hubs/%s/migrations/%s/deltas", endpoint, hubID, mid)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(delta))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Delta-SHA256", hex.EncodeToString(sum[:]))
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("migrate: delta status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

func doJSON(ctx context.Context, client *http.Client, method, url, token string, body []byte, out any) error {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("migrate: %s %s status %d: %s", method, url, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func saveState(path string, st State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return durablefile.Write(path, b)
}

func readPageSize(dbPath string) (int, error) {
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(dbPath)+"?mode=ro")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var ps int
	if err := db.QueryRow(`PRAGMA page_size`).Scan(&ps); err != nil {
		return 0, err
	}
	return ps, nil
}

func buildPageIndex(dbPath string, pageSize int) (pageIndex, error) {
	f, err := os.Open(dbPath)
	if err != nil {
		return pageIndex{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return pageIndex{}, err
	}
	count := info.Size() / int64(pageSize)
	hashes := make([][32]byte, count)
	buf := make([]byte, pageSize)
	for i := int64(0); i < count; i++ {
		if _, err := io.ReadFull(f, buf); err != nil {
			return pageIndex{}, err
		}
		hashes[i] = sha256.Sum256(buf)
	}
	return pageIndex{pageSize: pageSize, pageCount: count, hashes: hashes}, nil
}

func buildPageDelta(dbPath string, prev pageIndex, baseSeq, seq uint64) ([]byte, pageIndex, error) {
	f, err := os.Open(dbPath)
	if err != nil {
		return nil, pageIndex{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, pageIndex{}, err
	}
	count := info.Size() / int64(prev.pageSize)
	hashes := make([][32]byte, count)
	type ch struct {
		no   int64
		data []byte
	}
	var diffs []ch
	buf := make([]byte, prev.pageSize)
	for i := int64(0); i < count; i++ {
		if _, err := io.ReadFull(f, buf); err != nil {
			return nil, pageIndex{}, err
		}
		h := sha256.Sum256(buf)
		hashes[i] = h
		if i >= prev.pageCount || h != prev.hashes[i] {
			cp := make([]byte, prev.pageSize)
			copy(cp, buf)
			diffs = append(diffs, ch{no: i, data: cp})
		}
	}
	var raw bytes.Buffer
	raw.WriteString(deltaMagic)
	raw.Write(binary.BigEndian.AppendUint64(nil, 1))
	raw.Write(binary.BigEndian.AppendUint64(nil, baseSeq))
	raw.Write(binary.BigEndian.AppendUint64(nil, seq))
	raw.Write(binary.BigEndian.AppendUint32(nil, uint32(prev.pageSize)))
	raw.Write(binary.BigEndian.AppendUint64(nil, uint64(count)))
	raw.Write(binary.BigEndian.AppendUint64(nil, uint64(len(diffs))))
	for _, d := range diffs {
		raw.Write(binary.BigEndian.AppendUint64(nil, uint64(d.no)))
		raw.Write(d.data)
	}
	comp, err := compressBytes(raw.Bytes())
	if err != nil {
		return nil, pageIndex{}, err
	}
	return comp, pageIndex{pageSize: prev.pageSize, pageCount: count, hashes: hashes}, nil
}

func compressBytes(raw []byte) ([]byte, error) {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return nil, err
	}
	defer enc.Close()
	return enc.EncodeAll(raw, nil), nil
}

func ParseIdx(s string) (int, error) {
	return strconv.Atoi(s)
}
