package replica

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

type SyncOptions struct {
	Dir                    string
	HTTP                   *http.Client
	HookBeforeStatePublish func() error
	Now                    func() time.Time
}

type SyncResult struct {
	State         State  `json:"state"`
	Action        string `json:"action"`
	DeltasApplied int    `json:"deltas_applied"`
}

func Enroll(dir, endpoint, hubID, token string) error {
	return SaveConfig(dir, Config{
		EndpointURL: endpoint,
		HubID:       hubID,
		Token:       token,
	})
}

func Sync(ctx context.Context, opts SyncOptions) (SyncResult, error) {
	if opts.Dir == "" {
		return SyncResult{}, errors.New("replica: Dir is required")
	}
	cfg, err := LoadConfig(opts.Dir)
	if err != nil {
		return SyncResult{}, err
	}
	client := opts.HTTP
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	cur, stErr := LoadState(opts.Dir)
	_, dbErr := os.Stat(DBPath(opts.Dir))
	needSeed := stErr != nil || dbErr != nil || cur.HubID != cfg.HubID || cur.Generation == 0
	if !needSeed && cur.DBSHA256 != "" {
		if diskSHA, err := FileSHA256(DBPath(opts.Dir)); err != nil || diskSHA != cur.DBSHA256 {
			needSeed = true
		}
	}

	if needSeed {
		st, err := fetchAndApplySeed(ctx, client, cfg, opts, nowFn)
		if err != nil {
			return SyncResult{}, err
		}
		return SyncResult{State: st, Action: "seeded"}, nil
	}

	url := fmt.Sprintf("%s/v1/replica/%s/deltas?after=%d&generation=%d",
		cfg.EndpointURL, cfg.HubID, cur.AppliedPosition, cur.Generation)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return SyncResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := client.Do(req)
	if err != nil {
		return SyncResult{}, err
	}
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	resp.Body.Close()
	if rerr != nil {
		return SyncResult{}, rerr
	}

	if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusGone {
		st, err := fetchAndApplySeed(ctx, client, cfg, opts, nowFn)
		if err != nil {
			return SyncResult{}, err
		}
		return SyncResult{State: st, Action: "reseeded"}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return SyncResult{}, fmt.Errorf("replica: GET deltas status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var payload struct {
		HubID         string `json:"hub_id"`
		Generation    uint64 `json:"generation"`
		FormatVersion int    `json:"format_version"`
		SchemaVersion int    `json:"schema_version"`
		FromPosition  uint64 `json:"from_position"`
		ToPosition    uint64 `json:"to_position"`
		Deltas        []struct {
			BasePosition  uint64 `json:"base_position"`
			Position      uint64 `json:"position"`
			CommittedAtMS int64  `json:"committed_at_ms"`
			PayloadSHA256 string `json:"payload_sha256"`
			DBSHA256      string `json:"db_sha256"`
			DeltaB64      string `json:"delta_b64"`
		} `json:"deltas"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return SyncResult{}, fmt.Errorf("replica: decode deltas response: %w", err)
	}
	if payload.HubID != cfg.HubID || payload.Generation != cur.Generation {
		st, err := fetchAndApplySeed(ctx, client, cfg, opts, nowFn)
		if err != nil {
			return SyncResult{}, err
		}
		return SyncResult{State: st, Action: "reseeded"}, nil
	}
	if len(payload.Deltas) == 0 {
		cur.AppliedAtMS = nowFn().UnixMilli()
		_ = SaveState(opts.Dir, cur)
		return SyncResult{State: cur, Action: "up_to_date"}, nil
	}

	chunks := make([]DeltaChunk, 0, len(payload.Deltas))
	lastCommittedMS := cur.CommittedAtMS
	lastPos := cur.AppliedPosition
	lastSHA := cur.DBSHA256
	for _, item := range payload.Deltas {
		comp, err := base64.StdEncoding.DecodeString(item.DeltaB64)
		if err != nil {
			return SyncResult{}, fmt.Errorf("replica: decode delta %d: %w", item.Position, err)
		}
		chunks = append(chunks, DeltaChunk{
			BasePosition:  item.BasePosition,
			Position:      item.Position,
			CommittedAtMS: item.CommittedAtMS,
			PayloadSHA256: item.PayloadSHA256,
			DBSHA256:      item.DBSHA256,
			Compressed:    comp,
		})
		lastPos = item.Position
		if item.CommittedAtMS > 0 {
			lastCommittedMS = item.CommittedAtMS
		}
		if item.DBSHA256 != "" {
			lastSHA = item.DBSHA256
		}
	}

	next := cur
	next.SchemaVersion = payload.SchemaVersion
	next.FormatVersion = payload.FormatVersion
	next.AppliedPosition = lastPos
	next.CommittedAtMS = lastCommittedMS
	next.AppliedAtMS = nowFn().UnixMilli()
	next.DBSHA256 = lastSHA

	if err := AtomicApplyDeltas(ctx, opts.Dir, cur, chunks, next, opts.HookBeforeStatePublish); err != nil {
		return SyncResult{}, err
	}
	saved, err := LoadState(opts.Dir)
	if err != nil {
		return SyncResult{}, err
	}
	return SyncResult{
		State:         saved,
		Action:        "updated",
		DeltasApplied: len(chunks),
	}, nil
}

func fetchAndApplySeed(ctx context.Context, client *http.Client, cfg Config, opts SyncOptions, nowFn func() time.Time) (State, error) {
	url := fmt.Sprintf("%s/v1/replica/%s/seed", cfg.EndpointURL, cfg.HubID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return State{}, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := client.Do(req)
	if err != nil {
		return State{}, err
	}
	compSeed, rerr := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
	resp.Body.Close()
	if rerr != nil {
		return State{}, rerr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return State{}, fmt.Errorf("replica: GET seed status %d: %s", resp.StatusCode, strings.TrimSpace(string(compSeed)))
	}

	if gotHub := resp.Header.Get("X-Hub-ID"); gotHub != "" && gotHub != cfg.HubID {
		return State{}, fmt.Errorf("replica: seed hub mismatch %q != %q", gotHub, cfg.HubID)
	}
	if wantPayloadSHA := strings.TrimSpace(resp.Header.Get("X-Payload-SHA256")); wantPayloadSHA != "" {
		sum := sha256.Sum256(compSeed)
		if hex.EncodeToString(sum[:]) != strings.ToLower(wantPayloadSHA) {
			return State{}, errors.New("replica: seed payload sha256 mismatch")
		}
	}

	dec, err := zstd.NewReader(nil)
	if err != nil {
		return State{}, err
	}
	rawDB, err := dec.DecodeAll(compSeed, nil)
	dec.Close()
	if err != nil {
		return State{}, fmt.Errorf("replica: decompress seed: %w", err)
	}

	gen, _ := strconv.ParseUint(resp.Header.Get("X-Generation"), 10, 64)
	if gen == 0 {
		gen = 1
	}
	fmtVer, _ := strconv.Atoi(resp.Header.Get("X-Format-Version"))
	if fmtVer == 0 {
		fmtVer = FormatVersion
	}
	schemaVer, _ := strconv.Atoi(resp.Header.Get("X-Schema-Version"))
	pos, _ := strconv.ParseUint(resp.Header.Get("X-Position"), 10, 64)
	if pos == 0 {
		pos = 1
	}
	committedMS, _ := strconv.ParseInt(resp.Header.Get("X-Committed-At-MS"), 10, 64)
	dbSHA := strings.ToLower(strings.TrimSpace(resp.Header.Get("X-DB-SHA256")))

	st := State{
		HubID:           cfg.HubID,
		EndpointURL:     cfg.EndpointURL,
		Generation:      gen,
		FormatVersion:   fmtVer,
		SchemaVersion:   schemaVer,
		AppliedPosition: pos,
		AppliedAtMS:     nowFn().UnixMilli(),
		CommittedAtMS:   committedMS,
		DBSHA256:        dbSHA,
	}
	if err := AtomicApplySeed(ctx, opts.Dir, rawDB, st, opts.HookBeforeStatePublish); err != nil {
		return State{}, err
	}
	return LoadState(opts.Dir)
}
