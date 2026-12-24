package migrate

import (
	"bufio"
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
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	_ "github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/cloudclient"
	"github.com/nibzard/ohya/internal/durablefile"
	"github.com/nibzard/ohya/internal/store"
)

const deltaMagic = "OHYAD1"

const indexMagic = "OHYAI1"

const DefaultChunkBytes = 8 << 20

const (
	deltaGeneration    = 1
	MaxChunkBytes      = 64 << 20
	deltaBytesMax      = 4 << 30
	deltaHeaderLen     = len(deltaMagic) + 8 + 8 + 8 + 4 + 8 + 8
	indexHeaderLen     = len(indexMagic) + 4 + 8
	stagingMargin      = 64 << 20
	registryMax        = 16 << 20
	responseHeaderWait = time.Hour
	tmpSuffix          = ".tmp"

	seedCompName     = "seed.db.zst"
	seedIndexName    = "seed.idx"
	seedSnapName     = "seed.db"
	catchupSnapName  = "catchup.db"
	finalSnapName    = "final.db"
	registrySnapName = "registry.snap"
)

var (
	ErrNothingToResume   = errors.New("migrate: --resume found no interrupted migration of this hub")
	ErrStagingIncomplete = errors.New("migrate: the staged files of the migration are incomplete")
	ErrStagingShared     = errors.New("migrate: the staging directory holds files that are not staged files of the migration")
	ErrStagingSpace      = errors.New("migrate: insufficient staging space")
	ErrDeltaTooLarge     = errors.New("migrate: a delta is above the limit of the server")
	ErrStaleDelta        = errors.New("migrate: the server stores a delta of a later attempt")
)

var sqliteSidecarSuffixes = []string{"-journal", "-wal", "-shm"}

var snapshotNames = []string{seedSnapName, catchupSnapName, finalSnapName, registrySnapName}

var stagedPatterns = stagedNamePatterns()

func stagedNamePatterns() []string {
	patterns := []string{seedCompName, seedIndexName, "delta-*.bin", "idx-*.idx", "delta-*.list"}
	for _, snap := range snapshotNames {
		patterns = append(patterns, snap)
		for _, suffix := range sqliteSidecarSuffixes {
			patterns = append(patterns, snap+suffix)
		}
	}
	return patterns
}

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
	Attempt        uint64 `json:"attempt,omitempty"`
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
	Replayed       bool   `json:"replayed,omitempty"`
	StagedDir      string `json:"staged_dir,omitempty"`
}

type statusError struct {
	Status  int
	Code    string
	Message string
}

func (e *statusError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("status %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("status %d %s: %s", e.Status, e.Code, e.Message)
}

type session struct {
	opts          Options
	client        *http.Client
	api           string
	stateFile     string
	st            State
	uploaded      int
	skipped       int
	deltasSent    int
	endedOnServer bool
}

func Run(ctx context.Context, opts Options) (Result, error) {
	if opts.Endpoint == "" || opts.HubID == "" || opts.Token == "" || opts.DBPath == "" || opts.StateDir == "" {
		return Result{}, errors.New("migrate: endpoint, hub_id, token, db_path, and state_dir are required")
	}
	if err := cloudclient.ValidateEndpoint(opts.Endpoint); err != nil {
		return Result{}, err
	}
	if opts.ChunkBytes > MaxChunkBytes {
		return Result{}, fmt.Errorf("migrate: a chunk is at most %d bytes, got %d", MaxChunkBytes, opts.ChunkBytes)
	}
	if opts.ChunkBytes <= 0 {
		opts.ChunkBytes = DefaultChunkBytes
	}
	opts.StagingDir = stagingDirOf(opts)
	if err := os.MkdirAll(opts.StagingDir, 0o700); err != nil {
		return Result{}, err
	}
	s := session{
		opts:      opts,
		client:    opts.HTTP,
		api:       strings.TrimRight(opts.Endpoint, "/") + "/v1/hubs/" + opts.HubID,
		stateFile: filepath.Join(opts.StateDir, "migration_state.json"),
	}
	if s.client == nil {
		s.client = newHTTPClient()
	}
	if raw, err := os.ReadFile(s.stateFile); err == nil {
		_ = json.Unmarshal(raw, &s.st)
	}
	resumable := s.st.MigrationID != "" && s.st.HubID == opts.HubID && s.st.Status == "seeding"
	if opts.Resume && !resumable {
		return Result{}, ErrNothingToResume
	}

	pre, err := preflight(ctx, opts.DBPath)
	if err != nil {
		return Result{}, err
	}
	if opts.Resume {
		err = s.resumeStaged(ctx)
	} else {
		err = s.start(ctx, pre)
	}
	if err != nil {
		return Result{}, err
	}
	if err := s.uploadChunks(ctx); err != nil {
		return Result{}, err
	}
	if err := s.sendDeltas(ctx); err != nil {
		return Result{}, err
	}
	return s.handoff(ctx)
}

func Abort(ctx context.Context, opts Options) error {
	if err := cloudclient.ValidateEndpoint(opts.Endpoint); err != nil {
		return err
	}
	stateFile := filepath.Join(opts.StateDir, "migration_state.json")
	raw, err := os.ReadFile(stateFile)
	if err != nil {
		return err
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	if st.HubID != opts.HubID {
		return fmt.Errorf("migrate: %s records a migration of hub %s, not of hub %s", stateFile, st.HubID, opts.HubID)
	}
	httpClient := opts.HTTP
	if httpClient == nil {
		httpClient = newHTTPClient()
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
		if err := opts.ResumeWriters(ctx); err != nil {
			return err
		}
	}
	return removeStagingDir(stagingDirOf(opts))
}

func stagingDirOf(opts Options) string {
	if opts.StagingDir == "" {
		return filepath.Join(opts.StateDir, "migration-staging")
	}
	return opts.StagingDir
}

func stagingNeed(dbBytes int64) uint64 {
	return uint64(dbBytes)*2 + uint64(dbBytes)/64 + stagingMargin
}

func (s *session) start(ctx context.Context, pre PreflightReport) error {
	if err := removeStagedFiles(s.opts.StagingDir); err != nil {
		return err
	}
	if err := requireSpace(s.opts.StagingDir, stagingNeed(pre.DBBytes)); err != nil {
		return err
	}
	snap := filepath.Join(s.opts.StagingDir, seedSnapName)
	if err := store.BackupWithOptions(ctx, s.opts.DBPath, snap, store.BackupOptions{MaxBytesPerSec: s.opts.MaxBytesPerSec}); err != nil {
		return fmt.Errorf("migrate: seed snapshot: %w", err)
	}
	seed, err := writeSeedFiles(ctx, snap, filepath.Join(s.opts.StagingDir, seedCompName), filepath.Join(s.opts.StagingDir, seedIndexName))
	os.Remove(snap)
	if err != nil {
		return err
	}
	chunkCount := chunkCountFor(seed.size, int64(s.opts.ChunkBytes))
	var started struct {
		MigrationID string `json:"migration_id"`
	}
	body, err := json.Marshal(map[string]any{
		"db_bytes":       seed.dbBytes,
		"schema_version": pre.SchemaVersion,
		"source_count":   pre.SourceCount,
		"seed_sha256":    hex.EncodeToString(seed.sum[:]),
		"seed_size":      seed.size,
		"chunk_bytes":    s.opts.ChunkBytes,
		"chunk_count":    chunkCount,
	})
	if err != nil {
		return err
	}
	if err := doJSON(ctx, s.client, http.MethodPost, s.api+"/migrations", s.opts.Token, body, &started); err != nil {
		return err
	}
	s.st = State{
		MigrationID:    started.MigrationID,
		HubID:          s.opts.HubID,
		SeedPath:       filepath.Join(s.opts.StagingDir, seedCompName),
		SeedSHA256:     hex.EncodeToString(seed.sum[:]),
		SeedSize:       seed.size,
		ChunkBytes:     s.opts.ChunkBytes,
		ChunkCount:     chunkCount,
		UploadedChunks: make([]bool, chunkCount),
		PageSize:       seed.pageSize,
		Status:         "seeding",
	}
	return saveState(s.stateFile, s.st)
}

func (s *session) resumeStaged(ctx context.Context) error {
	st := &s.st
	if st.ChunkBytes <= 0 || st.ChunkCount <= 0 || st.SeedSize <= 0 || len(st.UploadedChunks) != st.ChunkCount {
		return fmt.Errorf("%w: the state file of the migration is not complete", ErrStagingIncomplete)
	}
	if info, err := os.Stat(filepath.Join(s.opts.StagingDir, seedCompName)); err != nil || info.Size() != st.SeedSize {
		return fmt.Errorf("%w: the staged seed is missing or has another size", ErrStagingIncomplete)
	}
	base := indexPath(s.opts.StagingDir, st.DeltaSeq)
	if _, _, err := readIndexHeader(base); err == nil {
		return nil
	}
	if st.DeltaSeq > 0 {
		return fmt.Errorf("%w: the page index of delta %d is missing", ErrStagingIncomplete, st.DeltaSeq)
	}
	snap := filepath.Join(s.opts.StagingDir, seedSnapName)
	pageSize, _, err := indexSnapshot(ctx, snap, base, nil)
	if err != nil || pageSize != st.PageSize {
		return fmt.Errorf("%w: the page index of the seed is missing and the seed snapshot cannot supply it", ErrStagingIncomplete)
	}
	os.Remove(snap)
	return nil
}

func (s *session) uploadChunks(ctx context.Context) error {
	seed, err := os.Open(filepath.Join(s.opts.StagingDir, seedCompName))
	if err != nil {
		return err
	}
	defer seed.Close()
	for idx := range s.st.ChunkCount {
		if s.st.UploadedChunks[idx] {
			s.skipped++
			continue
		}
		if err := s.putChunk(ctx, seed, idx); err != nil {
			return err
		}
		s.st.UploadedChunks[idx] = true
		s.uploaded++
		if err := saveState(s.stateFile, s.st); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) putChunk(ctx context.Context, seed *os.File, idx int) error {
	start := int64(idx) * int64(s.st.ChunkBytes)
	length := min(int64(s.st.ChunkBytes), s.st.SeedSize-start)
	sum := sha256.New()
	if _, err := seed.Seek(start, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.CopyN(sum, seed, length); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		s.api+"/migrations/"+s.st.MigrationID+"/chunks/"+strconv.Itoa(idx), nil)
	if err != nil {
		return err
	}
	req.ContentLength = length
	req.Body = io.NopCloser(io.NewSectionReader(seed, start, length))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(io.NewSectionReader(seed, start, length)), nil
	}
	digest := hex.EncodeToString(sum.Sum(nil))
	req.Header.Set("Authorization", "Bearer "+s.opts.Token)
	req.Header.Set("X-Chunk-SHA256", digest)
	req.Header.Set("X-Idempotency-Key", digest)
	return s.do(req, fmt.Sprintf("upload chunk %d", idx))
}

func (s *session) sendDeltas(ctx context.Context) error {
	if s.opts.OnLiveWrite != nil {
		if err := s.opts.OnLiveWrite(ctx); err != nil {
			return err
		}
		sent, err := s.sendSnapshotDelta(ctx, catchupSnapName)
		if err != nil {
			return err
		}
		if !sent {
			return nil
		}
	}
	if s.opts.PauseWriters != nil {
		if err := s.opts.PauseWriters(ctx); err != nil {
			return err
		}
	}
	_, err := s.sendSnapshotDelta(ctx, finalSnapName)
	return err
}

func (s *session) sendSnapshotDelta(ctx context.Context, snapName string) (bool, error) {
	d, err := s.snapshotDelta(ctx, snapName)
	if err != nil {
		return false, err
	}
	s.st.Attempt++
	if err := saveState(s.stateFile, s.st); err != nil {
		return false, err
	}
	err = s.sendDelta(ctx, d, s.st.Attempt)
	var refused *statusError
	if errors.As(err, &refused) && refused.Status == http.StatusConflict {
		if refused.Code == "invalid_state" {
			s.endedOnServer = true
			return false, nil
		}
		if refused.Code == "stale_delta" {
			return false, fmt.Errorf("%w: %s", ErrStaleDelta, refused.Message)
		}
	}
	if err != nil {
		return false, err
	}
	s.st.DeltaSeq = d.seq
	s.deltasSent++
	return true, saveState(s.stateFile, s.st)
}

func (s *session) snapshotDelta(ctx context.Context, snapName string) (stagedDelta, error) {
	dbBytes, err := store.DatabaseBytes(s.opts.DBPath)
	if err != nil {
		return stagedDelta{}, err
	}
	if err := requireSpace(s.opts.StagingDir, uint64(dbBytes)+uint64(dbBytes)/128+stagingMargin); err != nil {
		return stagedDelta{}, err
	}
	snap := filepath.Join(s.opts.StagingDir, snapName)
	os.Remove(snap)
	if err := store.BackupWithOptions(ctx, s.opts.DBPath, snap, store.BackupOptions{MaxBytesPerSec: s.opts.MaxBytesPerSec}); err != nil {
		return stagedDelta{}, fmt.Errorf("migrate: %s snapshot: %w", snapName, err)
	}
	d, err := writeDelta(ctx, s.opts.StagingDir, snap, indexPath(s.opts.StagingDir, s.st.DeltaSeq), s.st.DeltaSeq+1)
	os.Remove(snap)
	return d, err
}

func (s *session) sendDelta(ctx context.Context, d stagedDelta, attempt uint64) error {
	f, err := os.Open(d.path)
	if err != nil {
		return err
	}
	defer f.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.api+"/migrations/"+s.st.MigrationID+"/deltas", nil)
	if err != nil {
		return err
	}
	req.ContentLength = d.size
	req.Body = io.NopCloser(f)
	req.Header.Set("Authorization", "Bearer "+s.opts.Token)
	req.Header.Set("X-Delta-SHA256", hex.EncodeToString(d.sum[:]))
	req.Header.Set("X-Delta-Attempt", strconv.FormatUint(attempt, 10))
	return s.do(req, fmt.Sprintf("upload delta %d", d.seq))
}

func (s *session) handoff(ctx context.Context) (Result, error) {
	body, err := s.handoffBody(ctx)
	if err != nil {
		return Result{}, err
	}
	var answer struct {
		HubID      string `json:"hub_id"`
		Generation uint64 `json:"generation"`
		JoinCode   string `json:"join_code,omitempty"`
		Replayed   bool   `json:"replayed"`
	}
	url := s.api + "/migrations/" + s.st.MigrationID + "/handoff"
	if err := doJSON(ctx, s.client, http.MethodPost, url, s.opts.Token, body, &answer); err != nil {
		return Result{}, err
	}
	s.st.Status = "completed"
	_ = saveState(s.stateFile, s.st)
	res := Result{
		MigrationID:    s.st.MigrationID,
		HubID:          answer.HubID,
		Generation:     answer.Generation,
		ChunksUploaded: s.uploaded,
		ChunksSkipped:  s.skipped,
		DeltasSent:     s.deltasSent,
		JoinCode:       answer.JoinCode,
		Replayed:       answer.Replayed || s.endedOnServer,
	}
	if err := removeStagingDir(s.opts.StagingDir); err != nil {
		res.StagedDir = s.opts.StagingDir
	}
	return res, nil
}

func (s *session) handoffBody(ctx context.Context) ([]byte, error) {
	var files struct {
		RegistryDBB64   string `json:"registry_db_b64"`
		DeviceJSONB64   string `json:"device_json_b64"`
		IdentityJSONB64 string `json:"identity_json_b64"`
	}
	registryPath := filepath.Join(s.opts.StateDir, "registry.db")
	_, err := os.Stat(registryPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("migrate: stat %s: %w", registryPath, err)
	}
	if err == nil {
		snap := filepath.Join(s.opts.StagingDir, registrySnapName)
		os.Remove(snap)
		if err := store.Backup(ctx, registryPath, snap, nil); err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(snap)
		os.Remove(snap)
		if err != nil {
			return nil, err
		}
		if len(raw) > registryMax {
			return nil, fmt.Errorf("migrate: the registry is above %d bytes and cannot travel in the handoff", registryMax)
		}
		files.RegistryDBB64 = base64.StdEncoding.EncodeToString(raw)
	}
	if files.DeviceJSONB64, err = readOptionalBase64(filepath.Join(s.opts.StateDir, "device.json")); err != nil {
		return nil, err
	}
	if files.IdentityJSONB64, err = readOptionalBase64(filepath.Join(s.opts.StateDir, "tailcat-hub", "identity.json")); err != nil {
		return nil, err
	}
	return json.Marshal(files)
}

func readOptionalBase64(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("migrate: read %s: %w", path, err)
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

func (s *session) do(req *http.Request, what string) error {
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("migrate: %s: %w", what, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("migrate: %s: %w", what, responseError(resp))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return nil
}

func preflight(ctx context.Context, dbPath string) (PreflightReport, error) {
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
	return PreflightReport{
		DBBytes:       dbBytes,
		SchemaVersion: ver,
		SourceCount:   sourceCount,
	}, nil
}

func requireSpace(dir string, need uint64) error {
	free, err := store.FreeBytes(dir)
	if err != nil {
		return err
	}
	if free < need {
		return fmt.Errorf("%w: need %s in the staging directory, have %s", ErrStagingSpace, store.FormatBytes(int64(need)), store.FormatBytes(int64(free)))
	}
	return nil
}

func responseError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return statusErrorOf(resp.StatusCode, raw)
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
		return fmt.Errorf("migrate: %s %s: %w", method, url, statusErrorOf(resp.StatusCode, raw))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func statusErrorOf(status int, raw []byte) error {
	e := &statusError{Status: status, Message: strings.TrimSpace(string(raw))}
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &body) == nil && body.Error.Code != "" {
		e.Code, e.Message = body.Error.Code, body.Error.Message
	}
	return e
}

func newHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = responseHeaderWait
	return &http.Client{Transport: tr}
}

func chunkCountFor(seedSize, chunkBytes int64) int {
	return int((seedSize + chunkBytes - 1) / chunkBytes)
}

func deltaName(seq uint64) string { return fmt.Sprintf("delta-%d.bin", seq) }

func indexName(seq uint64) string { return fmt.Sprintf("idx-%d.idx", seq) }

func listName(seq uint64) string { return fmt.Sprintf("delta-%d.list", seq) }

func indexPath(dir string, seq uint64) string {
	if seq == 0 {
		return filepath.Join(dir, seedIndexName)
	}
	return filepath.Join(dir, indexName(seq))
}

func removeStagedFiles(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var others []string
	for _, entry := range entries {
		if entry.IsDir() || !stagedName(entry.Name()) {
			others = append(others, entry.Name())
		}
	}
	if len(others) > 0 {
		return fmt.Errorf("%w: %s: %s", ErrStagingShared, dir, strings.Join(others, ", "))
	}
	for _, entry := range entries {
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func stagedName(name string) bool {
	name = strings.TrimSuffix(name, tmpSuffix)
	for _, pattern := range stagedPatterns {
		match, err := filepath.Match(pattern, name)
		if err == nil && match {
			return true
		}
	}
	return false
}

func removeStagingDir(dir string) error {
	if err := removeStagedFiles(dir); err != nil {
		return err
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func saveState(path string, st State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return durablefile.Write(path, b)
}

type compressedSeed struct {
	pageSize int
	size     int64
	dbBytes  int64
	sum      [32]byte
}

func writeSeedFiles(ctx context.Context, snapPath, compPath, indexPath string) (seed compressedSeed, err error) {
	compTmp := compPath + tmpSuffix
	comp, err := os.OpenFile(compTmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return seed, err
	}
	defer func() {
		comp.Close()
		if err != nil {
			os.Remove(compTmp)
			os.Remove(indexPath)
		}
	}()
	sum := sha256.New()
	enc, err := zstd.NewWriter(io.MultiWriter(comp, sum), zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return seed, err
	}
	pageSize, dbBytes, err := indexSnapshot(ctx, snapPath, indexPath, func(block []byte) error {
		_, err := enc.Write(block)
		return err
	})
	if err != nil {
		_ = enc.Close()
		return seed, err
	}
	if err = enc.Close(); err != nil {
		return seed, err
	}
	if err = syncClose(comp); err != nil {
		return seed, err
	}
	if err = os.Rename(compTmp, compPath); err != nil {
		return seed, err
	}
	info, err := os.Stat(compPath)
	if err != nil {
		return seed, err
	}
	return compressedSeed{pageSize: pageSize, size: info.Size(), dbBytes: dbBytes, sum: [32]byte(sum.Sum(nil))}, nil
}

func indexSnapshot(ctx context.Context, snapPath, indexPath string, with func(block []byte) error) (pageSize int, dbBytes int64, err error) {
	snap, err := os.Open(snapPath)
	if err != nil {
		return 0, 0, err
	}
	defer snap.Close()
	pageSize, err = readPageSize(snapPath)
	if err != nil {
		return 0, 0, err
	}
	info, err := snap.Stat()
	if err != nil {
		return 0, 0, err
	}
	pageCount, err := wholePages(info.Size(), pageSize)
	if err != nil {
		return 0, 0, err
	}
	idxTmp := indexPath + tmpSuffix
	idx, err := os.OpenFile(idxTmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, 0, err
	}
	defer func() {
		idx.Close()
		if err != nil {
			os.Remove(idxTmp)
		}
	}()
	w := bufio.NewWriter(idx)
	if _, err = w.Write(indexHeader(pageSize, pageCount)); err != nil {
		return 0, 0, err
	}
	err = scanPages(ctx, snap, pageSize, pageCount, func(block []byte) error {
		for off := 0; off < len(block); off += pageSize {
			h := sha256.Sum256(block[off : off+pageSize])
			if _, err := w.Write(h[:]); err != nil {
				return err
			}
		}
		if with != nil {
			return with(block)
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	if err = w.Flush(); err != nil {
		return 0, 0, err
	}
	if err = syncClose(idx); err != nil {
		return 0, 0, err
	}
	if err = os.Rename(idxTmp, indexPath); err != nil {
		return 0, 0, err
	}
	return pageSize, info.Size(), nil
}

type stagedDelta struct {
	path string
	seq  uint64
	size int64
	sum  [32]byte
}

func writeDelta(ctx context.Context, dir, snapPath, basePath string, seq uint64) (d stagedDelta, err error) {
	basePageSize, baseCount, err := readIndexHeader(basePath)
	if err != nil {
		return d, err
	}
	snap, err := os.Open(snapPath)
	if err != nil {
		return d, err
	}
	defer snap.Close()
	pageSize, err := readPageSize(snapPath)
	if err != nil {
		return d, err
	}
	if pageSize != basePageSize {
		return d, fmt.Errorf("migrate: the page size of the hub changed from %d to %d bytes; abort the migration and start it again", basePageSize, pageSize)
	}
	info, err := snap.Stat()
	if err != nil {
		return d, err
	}
	pageCount, err := wholePages(info.Size(), pageSize)
	if err != nil {
		return d, err
	}
	base, err := os.Open(basePath)
	if err != nil {
		return d, err
	}
	defer base.Close()
	if _, err := base.Seek(int64(indexHeaderLen), io.SeekStart); err != nil {
		return d, err
	}
	baseHashes := bufio.NewReaderSize(base, 1<<20)

	listPath := filepath.Join(dir, listName(seq))
	deltaPath := filepath.Join(dir, deltaName(seq))
	deltaTmp := deltaPath + tmpSuffix
	idxTmp := filepath.Join(dir, indexName(seq)) + tmpSuffix
	defer func() {
		if err != nil {
			os.Remove(listPath)
			os.Remove(deltaTmp)
			os.Remove(idxTmp)
		}
	}()
	list, err := os.OpenFile(listPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return d, err
	}
	defer list.Close()
	idx, err := os.OpenFile(idxTmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return d, err
	}
	defer idx.Close()
	listW := bufio.NewWriter(list)
	idxW := bufio.NewWriter(idx)
	var changed, page int64
	var baseHash [32]byte
	var number [8]byte
	if _, err = idxW.Write(indexHeader(pageSize, pageCount)); err != nil {
		return d, err
	}
	err = scanPages(ctx, snap, pageSize, pageCount, func(block []byte) error {
		for off := 0; off < len(block); off += pageSize {
			h := sha256.Sum256(block[off : off+pageSize])
			if _, err := idxW.Write(h[:]); err != nil {
				return err
			}
			same := false
			if page < baseCount {
				if _, err := io.ReadFull(baseHashes, baseHash[:]); err != nil {
					return err
				}
				same = baseHash == h
			}
			if !same {
				changed++
				binary.BigEndian.PutUint64(number[:], uint64(page))
				if _, err := listW.Write(number[:]); err != nil {
					return err
				}
			}
			page++
		}
		return nil
	})
	if err != nil {
		return d, err
	}
	if err = errors.Join(listW.Flush(), idxW.Flush(), syncClose(list), syncClose(idx)); err != nil {
		return d, err
	}
	rawBytes := changed * int64(pageSize)
	if err = requireSpace(dir, uint64(rawBytes)+uint64(rawBytes)/64+(4<<20)); err != nil {
		return d, err
	}
	delta, err := os.OpenFile(deltaTmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return d, err
	}
	defer delta.Close()
	sum := sha256.New()
	enc, err := zstd.NewWriter(io.MultiWriter(delta, sum), zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return d, err
	}
	if _, err = enc.Write(deltaHeader(pageSize, pageCount, seq-1, seq, changed)); err != nil {
		_ = enc.Close()
		return d, err
	}
	if err = writeChangedPages(ctx, snap, listPath, pageSize, changed, enc); err != nil {
		_ = enc.Close()
		return d, err
	}
	if err = enc.Close(); err != nil {
		return d, err
	}
	if err = syncClose(delta); err != nil {
		return d, err
	}
	deltaInfo, err := os.Stat(deltaTmp)
	if err != nil {
		return d, err
	}
	if deltaInfo.Size() > deltaBytesMax {
		return d, fmt.Errorf("%w: delta %d has %s; abort the migration and start it again", ErrDeltaTooLarge, seq, store.FormatBytes(deltaInfo.Size()))
	}
	if err = os.Rename(deltaTmp, deltaPath); err != nil {
		return d, err
	}
	if err = os.Rename(idxTmp, filepath.Join(dir, indexName(seq))); err != nil {
		return d, err
	}
	os.Remove(listPath)
	return stagedDelta{path: deltaPath, seq: seq, size: deltaInfo.Size(), sum: [32]byte(sum.Sum(nil))}, nil
}

func writeChangedPages(ctx context.Context, snap *os.File, listPath string, pageSize int, changed int64, w io.Writer) error {
	list, err := os.Open(listPath)
	if err != nil {
		return err
	}
	defer list.Close()
	r := bufio.NewReaderSize(list, 64<<10)
	var number [8]byte
	page := make([]byte, pageSize)
	for i := int64(0); i < changed; i++ {
		if i%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if _, err := io.ReadFull(r, number[:]); err != nil {
			return err
		}
		offset := int64(binary.BigEndian.Uint64(number[:])) * int64(pageSize)
		if _, err := snap.ReadAt(page, offset); err != nil {
			return err
		}
		if _, err := w.Write(number[:]); err != nil {
			return err
		}
		if _, err := w.Write(page); err != nil {
			return err
		}
	}
	return nil
}

func deltaHeader(pageSize int, pageCount int64, baseSeq, seq uint64, changed int64) []byte {
	raw := make([]byte, 0, deltaHeaderLen)
	raw = append(raw, deltaMagic...)
	raw = binary.BigEndian.AppendUint64(raw, deltaGeneration)
	raw = binary.BigEndian.AppendUint64(raw, baseSeq)
	raw = binary.BigEndian.AppendUint64(raw, seq)
	raw = binary.BigEndian.AppendUint32(raw, uint32(pageSize))
	raw = binary.BigEndian.AppendUint64(raw, uint64(pageCount))
	return binary.BigEndian.AppendUint64(raw, uint64(changed))
}

func indexHeader(pageSize int, pageCount int64) []byte {
	raw := make([]byte, 0, indexHeaderLen)
	raw = append(raw, indexMagic...)
	raw = binary.BigEndian.AppendUint32(raw, uint32(pageSize))
	return binary.BigEndian.AppendUint64(raw, uint64(pageCount))
}

func readIndexHeader(path string) (pageSize int, pageCount int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	raw := make([]byte, indexHeaderLen)
	if _, err := io.ReadFull(f, raw); err != nil {
		return 0, 0, fmt.Errorf("migrate: read the page index %s: %w", filepath.Base(path), err)
	}
	if string(raw[:len(indexMagic)]) != indexMagic {
		return 0, 0, fmt.Errorf("migrate: the page index %s is not valid", filepath.Base(path))
	}
	pageSize = int(binary.BigEndian.Uint32(raw[6:10]))
	pageCount = int64(binary.BigEndian.Uint64(raw[10:18]))
	info, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	if pageSize <= 0 || info.Size() != int64(indexHeaderLen)+pageCount*sha256.Size {
		return 0, 0, fmt.Errorf("%w: the page index %s has another size than its header says", ErrStagingIncomplete, filepath.Base(path))
	}
	return pageSize, pageCount, nil
}

func scanPages(ctx context.Context, r io.Reader, pageSize int, pageCount int64, visit func(block []byte) error) error {
	block := make([]byte, int64(pagesPerRead(pageSize))*int64(pageSize))
	for left := pageCount; left > 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		pages := min(left, int64(pagesPerRead(pageSize)))
		buf := block[:pages*int64(pageSize)]
		if _, err := io.ReadFull(r, buf); err != nil {
			return err
		}
		if err := visit(buf); err != nil {
			return err
		}
		left -= pages
	}
	return nil
}

func pagesPerRead(pageSize int) int {
	return max(1, 1<<20/pageSize)
}

func wholePages(size int64, pageSize int) (int64, error) {
	if pageSize <= 0 || size%int64(pageSize) != 0 {
		return 0, fmt.Errorf("migrate: the snapshot has %d bytes, which is not a whole number of pages of %d bytes", size, pageSize)
	}
	return size / int64(pageSize), nil
}

func syncClose(f *os.File) error {
	return errors.Join(f.Sync(), f.Close())
}

func readPageSize(dbPath string) (int, error) {
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return 0, err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite3", u.String())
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
