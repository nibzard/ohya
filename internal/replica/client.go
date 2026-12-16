package replica

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
)

const errorBodyMax = 4 << 10

var (
	maxDeltaResponses = 64
	stallLimit        = 2 * time.Minute
	seedWaitTotal     = 30 * time.Minute
	seedRetryDefault  = 30 * time.Second
	seedRetryMax      = 60 * time.Second
)

type SyncOptions struct {
	Dir                    string
	HookBeforeStatePublish func() error
	OnSeedWait             func(wait time.Duration)
	Now                    func() time.Time
}

type SyncResult struct {
	State         State  `json:"state"`
	Action        string `json:"action"`
	DeltasApplied int    `json:"deltas_applied"`
	Reason        string `json:"reason,omitempty"`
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
	client := &http.Client{}
	if cfg.TokenID != "" {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	unlock, err := lockSync(opts.Dir)
	if err != nil {
		return SyncResult{}, err
	}
	defer unlock()
	if err := recoverPendingState(opts.Dir); err != nil {
		return SyncResult{}, err
	}
	removeStaging(opts.Dir)
	c := syncer{ctx: ctx, client: client, cfg: cfg, opts: opts, now: nowFn}
	cur, reason, ok := current(opts.Dir, cfg)
	if !ok {
		return c.seed("seeded", reason)
	}
	cur.EndpointURL = cfg.EndpointURL
	return c.syncDeltas(cur)
}

func removeStaging(dir string) {
	for _, name := range []string{DBPath(dir) + stagingSuffix, DBPath(dir) + stagingSuffix + "-wal", DBPath(dir) + stagingSuffix + "-shm",
		filepath.Join(dir, answerFile)} {
		_ = os.Remove(name)
	}
}

func current(dir string, cfg Config) (State, string, bool) {
	cur, err := LoadState(dir)
	if err != nil || cur.HubID != cfg.HubID || cur.Generation == 0 {
		return State{}, "", false
	}
	info, err := os.Stat(DBPath(dir))
	if err != nil {
		return State{}, "file_missing", false
	}
	if cur.DBSHA256 == "" {
		return State{}, "file_changed", false
	}
	if cur.DBBytes == info.Size() && cur.DBMTimeNS == info.ModTime().UnixNano() {
		return cur, "", true
	}
	sum, err := FileSHA256(DBPath(dir))
	if err != nil || sum != cur.DBSHA256 {
		return State{}, "file_changed", false
	}
	cur.DBBytes, cur.DBMTimeNS = info.Size(), info.ModTime().UnixNano()
	return cur, "", true
}

type syncer struct {
	ctx    context.Context
	client *http.Client
	cfg    Config
	opts   SyncOptions
	now    func() time.Time
}

func (c *syncer) seedURL() string {
	return fmt.Sprintf("%s/v1/replica/%s/seed", c.cfg.EndpointURL, c.cfg.HubID)
}

func (c *syncer) deltasURL(after, generation uint64) string {
	return fmt.Sprintf("%s/v1/replica/%s/deltas?after=%d&generation=%d",
		c.cfg.EndpointURL, c.cfg.HubID, after, generation)
}

func (c *syncer) get(url string) (*http.Response, error) {
	ctx, cancel := context.WithCancel(c.ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	guard := newStallGuard(cancel)
	resp, err := c.client.Do(req)
	if err != nil {
		guard.stop()
		return nil, guard.wrap(err)
	}
	resp.Body = &stallBody{ReadCloser: resp.Body, guard: guard}
	return resp, nil
}

func (c *syncer) seed(action, reason string) (SyncResult, error) {
	resp, err := c.waitSeed()
	if err != nil {
		return SyncResult{}, err
	}
	st, err := c.applySeed(resp)
	if err != nil {
		return SyncResult{}, err
	}
	return SyncResult{State: st, Action: action, Reason: reason}, nil
}

func (c *syncer) waitSeed() (*http.Response, error) {
	deadline := time.Now().Add(seedWaitTotal)
	for {
		resp, err := c.get(c.seedURL())
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusServiceUnavailable {
			return resp, nil
		}
		wait := max(retryAfter(resp.Header), time.Second)
		_ = resp.Body.Close()
		if time.Now().Add(wait).After(deadline) {
			return nil, fmt.Errorf("%w within %s", ErrSeedPending, seedWaitTotal)
		}
		if c.opts.OnSeedWait != nil {
			c.opts.OnSeedWait(wait)
		}
		select {
		case <-c.ctx.Done():
			return nil, c.ctx.Err()
		case <-time.After(wait):
		}
	}
}

func retryAfter(h http.Header) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After"))); err == nil && secs >= 0 {
		return min(time.Duration(secs)*time.Second, seedRetryMax)
	}
	return seedRetryDefault
}

func (c *syncer) applySeed(resp *http.Response) (State, error) {
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return State{}, c.statusError("GET seed", resp)
	}
	h := resp.Header
	if gotHub := h.Get("X-Hub-ID"); gotHub != "" && gotHub != c.cfg.HubID {
		return State{}, fmt.Errorf("replica: seed hub mismatch %q != %q", gotHub, c.cfg.HubID)
	}
	gen, _ := strconv.ParseUint(h.Get("X-Generation"), 10, 64)
	if gen == 0 {
		gen = 1
	}
	fmtVer, _ := strconv.Atoi(h.Get("X-Format-Version"))
	if fmtVer == 0 {
		fmtVer = FormatVersion
	}
	schemaVer, _ := strconv.Atoi(h.Get("X-Schema-Version"))
	pos, _ := strconv.ParseUint(h.Get("X-Position"), 10, 64)
	if pos == 0 {
		pos = 1
	}
	committedMS, _ := strconv.ParseInt(h.Get("X-Committed-At-MS"), 10, 64)
	wantPayload := strings.ToLower(strings.TrimSpace(h.Get("X-Payload-SHA256")))
	wantDB := strings.ToLower(strings.TrimSpace(h.Get("X-DB-SHA256")))

	st := State{
		HubID:           c.cfg.HubID,
		EndpointURL:     c.cfg.EndpointURL,
		Generation:      gen,
		FormatVersion:   fmtVer,
		SchemaVersion:   schemaVer,
		AppliedPosition: pos,
		CommittedAtMS:   committedMS,
	}
	if err := os.MkdirAll(c.opts.Dir, 0o700); err != nil {
		return State{}, err
	}
	staged, err := createStaging(DBPath(c.opts.Dir)+stagingSuffix, 0)
	if err != nil {
		return State{}, err
	}
	defer staged.discard()
	dec, err := newDecoder()
	if err != nil {
		return State{}, err
	}
	defer dec.Close()
	payload := sha256.New()
	src := &hashReader{r: resp.Body, h: payload}
	if err := dec.Reset(src); err != nil {
		return State{}, fmt.Errorf("replica: decompress seed: %w", err)
	}
	w := &seedWriter{file: staged.file, sum: sha256.New(), guard: staged.guard}
	if _, err := io.CopyBuffer(w, dec, make([]byte, streamBufBytes)); err != nil {
		return State{}, err
	}
	if _, err := io.Copy(io.Discard, src); err != nil {
		return State{}, err
	}
	if err := staged.file.Sync(); err != nil {
		return State{}, err
	}
	gotPayload := hex.EncodeToString(payload.Sum(nil))
	if wantPayload != "" && gotPayload != wantPayload {
		return State{}, errors.New("replica: seed payload sha256 mismatch")
	}
	gotDB := hex.EncodeToString(w.sum.Sum(nil))
	if wantDB != "" && gotDB != wantDB {
		return State{}, fmt.Errorf("replica: seed sha256 %s != %s", gotDB, wantDB)
	}
	if wantState := h.Get("X-State-SHA256"); wantState != "" {
		disk, state, err := stagedDigests(c.ctx, staged.path)
		if err != nil {
			return State{}, err
		}
		if disk != gotDB || state != wantState {
			return State{}, errDigestMismatch
		}
	}
	if wantDB == "" {
		if err := VerifySQLiteAndFTS(c.ctx, staged.path); err != nil {
			return State{}, err
		}
		for _, suffix := range []string{"-wal", "-shm"} {
			if err := os.Remove(staged.path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return State{}, err
			}
		}
		if gotDB, err = FileSHA256(staged.path); err != nil {
			return State{}, err
		}
	}
	st.AppliedAtMS = c.now().UnixMilli()
	st.DBSHA256 = gotDB
	if err := staged.publish(st, c.opts.HookBeforeStatePublish); err != nil {
		return State{}, err
	}
	return LoadState(c.opts.Dir)
}

type deltaEnvelope struct {
	HubID         string
	Generation    uint64
	FormatVersion int
	SchemaVersion int
}

func (e *deltaEnvelope) set(name string, raw json.RawMessage) error {
	switch name {
	case "hub_id":
		return json.Unmarshal(raw, &e.HubID)
	case "generation":
		return json.Unmarshal(raw, &e.Generation)
	case "format_version":
		return json.Unmarshal(raw, &e.FormatVersion)
	case "schema_version":
		return json.Unmarshal(raw, &e.SchemaVersion)
	}
	return nil
}

type deltaMeta struct {
	BasePosition  uint64
	Position      uint64
	CommittedAtMS int64
	PayloadSHA256 string
	DBSHA256      string
	StateSHA256   string
}

func (m *deltaMeta) set(name string, raw json.RawMessage) error {
	switch name {
	case "base_position":
		return json.Unmarshal(raw, &m.BasePosition)
	case "position":
		return json.Unmarshal(raw, &m.Position)
	case "committed_at_ms":
		return json.Unmarshal(raw, &m.CommittedAtMS)
	case "payload_sha256":
		return json.Unmarshal(raw, &m.PayloadSHA256)
	case "state_sha256":
		return json.Unmarshal(raw, &m.StateSHA256)
	case "db_sha256":
		return json.Unmarshal(raw, &m.DBSHA256)
	}
	return nil
}

type deltaSession struct {
	dir       string
	base      State
	staged    *stagedFile
	dec       *zstd.Decoder
	pos       uint64
	committed int64
	dbSHA     string
	stateSHA  string
}

func openDeltaSession(ctx context.Context, dir string, cur State) (*deltaSession, error) {
	info, err := os.Stat(DBPath(dir))
	if err != nil {
		return nil, err
	}
	staged, err := createStaging(DBPath(dir)+stagingSuffix, info.Size())
	if err != nil {
		return nil, err
	}
	if err := staged.copyFrom(ctx, DBPath(dir)); err != nil {
		staged.discard()
		return nil, err
	}
	dec, err := newDecoder()
	if err != nil {
		staged.discard()
		return nil, err
	}
	return &deltaSession{dir: dir, base: cur, staged: staged, dec: dec,
		pos: cur.AppliedPosition, committed: cur.CommittedAtMS}, nil
}

func (s *deltaSession) apply(m deltaMeta, b64 string) error {
	if m.BasePosition != s.pos {
		return fmt.Errorf("replica: delta base_position %d != expected %d", m.BasePosition, s.pos)
	}
	if m.Position <= s.pos {
		return fmt.Errorf("replica: delta position %d does not follow %d", m.Position, s.pos)
	}
	sum := sha256.New()
	dec := io.Reader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(b64)))
	hdr, err := applyPageDelta(s.staged.file, s.dec,
		bufio.NewReaderSize(&hashReader{r: dec, h: sum}, streamBufBytes),
		s.base.Generation, s.pos, s.staged.guard)
	if err != nil {
		return fmt.Errorf("replica: delta %d: %w", m.Position, err)
	}
	if hdr.Seq != m.Position {
		return fmt.Errorf("replica: delta header seq %d != %d", hdr.Seq, m.Position)
	}
	if m.PayloadSHA256 != "" && hex.EncodeToString(sum.Sum(nil)) != m.PayloadSHA256 {
		return fmt.Errorf("replica: delta pos=%d sha256 mismatch", m.Position)
	}
	s.pos = m.Position
	if m.CommittedAtMS > 0 {
		s.committed = m.CommittedAtMS
	}
	s.dbSHA = m.DBSHA256
	s.stateSHA = m.StateSHA256
	return nil
}

func (s *deltaSession) discard() {
	s.dec.Close()
	s.staged.discard()
}

func (s *deltaSession) publish(ctx context.Context, env deltaEnvelope, hook func() error, now time.Time) (State, error) {
	var got, state string
	var err error
	if s.stateSHA != "" {
		got, state, err = stagedDigests(ctx, s.staged.path)
	} else if s.dbSHA != "" {
		got, err = FileSHA256(s.staged.path)
	}
	if err != nil {
		return State{}, err
	}
	if state != s.stateSHA || (s.dbSHA != "" && got != s.dbSHA) {
		return State{}, errDigestMismatch
	}
	if s.dbSHA == "" && s.stateSHA == "" {
		if err := VerifySQLiteAndFTS(ctx, s.staged.path); err != nil {
			return State{}, err
		}
		for _, suffix := range []string{"-wal", "-shm"} {
			if err := os.Remove(s.staged.path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return State{}, err
			}
		}
		if got, err = FileSHA256(s.staged.path); err != nil {
			return State{}, err
		}
	}
	next := s.base
	next.FormatVersion, next.SchemaVersion = env.FormatVersion, env.SchemaVersion
	next.AppliedPosition = s.pos
	next.CommittedAtMS = s.committed
	next.AppliedAtMS = now.UnixMilli()
	next.DBSHA256 = got
	if err := s.staged.publish(next, hook); err != nil {
		return State{}, err
	}
	return LoadState(s.dir)
}

func (c *syncer) syncDeltas(cur State) (SyncResult, error) {
	var sess *deltaSession
	drop := func() {
		if sess != nil {
			sess.discard()
			sess = nil
		}
	}
	defer drop()
	spool, err := createStaging(filepath.Join(c.opts.Dir, answerFile), 0)
	if err != nil {
		return SyncResult{}, err
	}
	defer spool.discard()
	reseedNow := func(reason string) (SyncResult, error) {
		drop()
		spool.discard()
		return c.seed("reseeded", reason)
	}
	pos, applied := cur.AppliedPosition, 0
	var env deltaEnvelope
	for round := 0; ; round++ {
		var count int
		var reseed string
		var err error
		env, count, reseed, err = c.readDeltas(pos, cur, &sess, spool)
		if err != nil {
			return SyncResult{}, err
		}
		if reseed != "" {
			return reseedNow(reseed)
		}
		applied += count
		if count == 0 || round+1 == maxDeltaResponses {
			break
		}
		pos = sess.pos
	}
	spool.discard()
	if sess == nil {
		cur.AppliedAtMS = c.now().UnixMilli()
		if err := SaveState(c.opts.Dir, cur); err != nil {
			return SyncResult{}, err
		}
		return SyncResult{State: cur, Action: "up_to_date"}, nil
	}
	st, err := sess.publish(c.ctx, env, c.opts.HookBeforeStatePublish, c.now())
	if err != nil {
		if errors.Is(err, errDigestMismatch) {
			return reseedNow("digest_mismatch")
		}
		return SyncResult{}, err
	}
	return SyncResult{State: st, Action: "updated", DeltasApplied: applied}, nil
}

func (c *syncer) readDeltas(pos uint64, cur State, sess **deltaSession, spool *stagedFile) (deltaEnvelope, int, string, error) {
	var env deltaEnvelope
	resp, err := c.get(c.deltasURL(pos, cur.Generation))
	if err != nil {
		return env, 0, "", err
	}
	if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusGone {
		e := c.statusError("GET deltas", resp)
		return env, 0, e.reason(), nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return env, 0, "", c.statusError("GET deltas", resp)
	}
	err = spool.absorb(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return deltaEnvelope{}, 0, "", err
	}
	count := 0
	err = decodeDeltas(spool.file, &env, func(m deltaMeta, b64 string) error {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		if *sess == nil {
			s, err := openDeltaSession(c.ctx, c.opts.Dir, cur)
			if err != nil {
				return err
			}
			*sess = s
		}
		if err := (*sess).apply(m, b64); err != nil {
			return err
		}
		count++
		return nil
	})
	if err != nil {
		return deltaEnvelope{}, 0, "", err
	}
	if env.HubID != c.cfg.HubID || env.Generation != cur.Generation {
		return deltaEnvelope{}, 0, "generation_mismatch", nil
	}
	return env, count, "", nil
}

func decodeDeltas(r io.Reader, env *deltaEnvelope, onDelta func(deltaMeta, string) error) error {
	dec := json.NewDecoder(r)
	if err := expectDelim(dec, '{'); err != nil {
		return decodeError(err)
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return decodeError(err)
		}
		name, _ := key.(string)
		if name != "deltas" {
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return decodeError(err)
			}
			if err := env.set(name, raw); err != nil {
				return decodeError(err)
			}
			continue
		}
		if err := decodeDeltaArray(dec, onDelta); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return decodeError(err)
	}
	return nil
}

func decodeDeltaArray(dec *json.Decoder, onDelta func(deltaMeta, string) error) error {
	if err := expectDelim(dec, '['); err != nil {
		return decodeError(err)
	}
	for dec.More() {
		if err := expectDelim(dec, '{'); err != nil {
			return decodeError(err)
		}
		var m deltaMeta
		var b64 string
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return decodeError(err)
			}
			name, _ := key.(string)
			if name == "delta_b64" {
				tok, err := dec.Token()
				if err != nil {
					return decodeError(err)
				}
				b64, _ = tok.(string)
				continue
			}
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return decodeError(err)
			}
			if err := m.set(name, raw); err != nil {
				return decodeError(err)
			}
		}
		if _, err := dec.Token(); err != nil {
			return decodeError(err)
		}
		if b64 == "" {
			return errors.New("replica: decode deltas response: a delta has no payload")
		}
		if err := onDelta(m, b64); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return decodeError(err)
	}
	return nil
}

func expectDelim(dec *json.Decoder, want json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if got, ok := tok.(json.Delim); !ok || got != want {
		return fmt.Errorf("expected %c, got %v", want, tok)
	}
	return nil
}

func decodeError(err error) error {
	return fmt.Errorf("replica: decode deltas response: %w", err)
}

type StatusError struct {
	Op     string
	Status int
	Code   string
	Body   string
}

func (e *StatusError) Unwrap() error { return ErrServer }

func (c *syncer) statusError(op string, resp *http.Response) *StatusError {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, errorBodyMax))
	_ = resp.Body.Close()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &body)
	if c.cfg.TokenID != "" {
		raw = nil
		if strings.Contains(body.Error.Code, c.cfg.Token) {
			body.Error.Code = ""
		}
	}
	return &StatusError{Op: op, Status: resp.StatusCode, Code: body.Error.Code,
		Body: strings.TrimSpace(string(raw))}
}

func (e *StatusError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("replica: %s status %d", e.Op, e.Status)
	}
	return fmt.Sprintf("replica: %s status %d: %s", e.Op, e.Status, e.Body)
}

func (e *StatusError) reason() string {
	if e.Code != "" {
		return e.Code
	}
	return fmt.Sprintf("status_%d", e.Status)
}

type stallGuard struct {
	mu      sync.Mutex
	cancel  context.CancelFunc
	last    time.Time
	stalled bool
	timer   *time.Timer
}

func newStallGuard(cancel context.CancelFunc) *stallGuard {
	g := &stallGuard{cancel: cancel, last: time.Now()}
	g.timer = time.AfterFunc(stallLimit, g.check)
	return g
}

func (g *stallGuard) check() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cancel == nil {
		return
	}
	if wait := stallLimit - time.Since(g.last); wait > 0 {
		g.timer.Reset(wait)
		return
	}
	g.stalled = true
	g.cancel()
}

func (g *stallGuard) stop() {
	g.mu.Lock()
	if g.cancel != nil {
		g.timer.Stop()
		g.cancel()
		g.cancel = nil
	}
	g.mu.Unlock()
}

func (g *stallGuard) wrap(err error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.failed(err)
}

func (g *stallGuard) failed(err error) error {
	if g.stalled && err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w for %s", ErrStalled, stallLimit)
	}
	return err
}

type stallBody struct {
	io.ReadCloser
	guard *stallGuard
}

func (b *stallBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.guard.mu.Lock()
	defer b.guard.mu.Unlock()
	b.guard.last = time.Now()
	return n, b.guard.failed(err)
}

func (b *stallBody) Close() error {
	b.guard.stop()
	return b.ReadCloser.Close()
}
