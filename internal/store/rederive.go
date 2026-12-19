package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"syscall"
	"time"

	"github.com/mattn/go-sqlite3"
)

type DeriveInput struct {
	Agent         string
	SourceID      string
	SourcePath    string
	SourceOffset  int64
	RawJSON       string
	FirstNativeID string
}

type Deriver func(DeriveInput) (Event, error)

type ParserDeriver struct {
	Agent         string
	OutputVersion int
	Derive        Deriver
}

type ReDeriveResult struct {
	Events       int
	Sessions     int
	Chunks       int
	Expansions   int
	StaleSources int
}

var ErrReDeriveStopped = errors.New("stopped with committed chunks; rerun to continue")

var ErrReDeriveWALBlocked = errors.New("a reader keeps the write-ahead log from truncating")

type ReDeriveProgress func(stage string, done, total int)

type rebuiltSession struct {
	id string

	sessionDelta

	workspace    string
	promptSource string
}

type rederiveChunking struct {
	events  int
	sources int
	bytes   int64
	hold    time.Duration
	pause   time.Duration
	walCap  int64
}

var defaultReDeriveChunking = rederiveChunking{
	events:  5000,
	sources: 64,
	bytes:   64 << 20,
	hold:    2 * time.Second,
	pause:   250 * time.Millisecond,
	walCap:  2 << 30,
}

const rederiveCheckpointWait = 250 * time.Millisecond

const (
	rederiveReadRows  = 128
	rederiveReadBytes = 1 << 20
)

func (d *DB) ReDerive(ctx context.Context, parsers []ParserDeriver) (ReDeriveResult, error) {
	return d.ReDeriveWithProgress(ctx, parsers, nil)
}

func (d *DB) ReDeriveWithProgress(ctx context.Context, parsers []ParserDeriver, progress ReDeriveProgress) (ReDeriveResult, error) {
	byAgent, err := rederiveBindings(parsers)
	if err != nil {
		return ReDeriveResult{}, err
	}
	if progress == nil {
		progress = func(string, int, int) {}
	}
	plans, err := d.planReDerive(ctx, byAgent)
	if err != nil {
		return ReDeriveResult{}, err
	}
	result := ReDeriveResult{}
	total := 0
	for _, queue := range plans {
		for _, s := range queue {
			total += s.events
		}
	}
	sessions := map[string]struct{}{}
	pacer := newReDerivePacer(d.chunking)
	for _, agent := range slices.Sorted(maps.Keys(plans)) {
		report := rederiveReport{stage: "re-deriving " + agent + " events", done: result.Events, total: total, progress: progress}
		err := d.rederiveAgent(ctx, byAgent[agent], plans[agent], &pacer, &report, &result, sessions)
		result.Sessions = len(sessions)
		if err != nil {
			return result, result.stopped(err)
		}
	}
	if result.Chunks > 0 {
		remaining, err := d.planReDerive(context.WithoutCancel(ctx), byAgent)
		if err != nil {
			return result, result.stopped(err)
		}
		for _, queue := range remaining {
			result.StaleSources += len(queue)
		}
	}
	return result, nil
}

func (r ReDeriveResult) stopped(err error) error {
	if r.Chunks == 0 {
		return err
	}
	return fmt.Errorf("store: re-derive: %w (%d chunks, %d events, %d sessions): %w",
		ErrReDeriveStopped, r.Chunks, r.Events, r.Sessions, err)
}

func diskFull(err error, where string) error {
	var sqliteErr sqlite3.Error
	if !errors.As(err, &sqliteErr) {
		return err
	}
	full := sqliteErr.Code&0xff == sqlite3.ErrFull ||
		sqliteErr.SystemErrno == syscall.ENOSPC || sqliteErr.SystemErrno == syscall.EDQUOT
	if !full {
		return err
	}
	return fmt.Errorf("%w: SQLite stopped a write %s: %w", ErrReDeriveSpace, where, err)
}

func rederiveBindings(parsers []ParserDeriver) (map[string]ParserDeriver, error) {
	byAgent := make(map[string]ParserDeriver, len(parsers))
	for _, p := range parsers {
		switch {
		case !agentNameRE.MatchString(p.Agent):
			return nil, fmt.Errorf("store: re-derive: agent name %q is not a lowercase slug", p.Agent)
		case p.OutputVersion < 1:
			return nil, fmt.Errorf("store: re-derive agent %s: parser output version %d is below 1", p.Agent, p.OutputVersion)
		case p.Derive == nil:
			return nil, fmt.Errorf("store: re-derive agent %s: no derive function", p.Agent)
		}
		if _, dup := byAgent[p.Agent]; dup {
			return nil, fmt.Errorf("store: re-derive: agent %s is bound twice", p.Agent)
		}
		byAgent[p.Agent] = p
	}
	if len(byAgent) == 0 {
		return nil, fmt.Errorf("store: re-derive: no parsers given")
	}
	return byAgent, nil
}

type rederiveReport struct {
	stage    string
	done     int
	total    int
	progress ReDeriveProgress
}

func (r *rederiveReport) walking(walked int) {
	r.progress(r.stage, r.done+walked, r.total)
}

func (r *rederiveReport) note(text string) {
	r.progress(text, r.done, r.total)
}

func (d *DB) rederiveAgent(ctx context.Context, p ParserDeriver, queue []staleSource, pacer *rederivePacer,
	report *rederiveReport, result *ReDeriveResult, sessions map[string]struct{}) error {
	next := 0
	var component []string
	for next < len(queue) || component != nil {
		report.walking(0)
		chunk, rest, err := d.rederiveChunk(ctx, p, queue, &next, component, pacer, report)
		if err != nil {
			return err
		}
		component = rest
		if component != nil {
			result.Expansions++
			if err := d.pauseReDerive(ctx); err != nil {
				return err
			}
			continue
		}
		if !chunk.committed {
			continue
		}
		result.Events += chunk.events
		result.Chunks++
		report.done = result.Events
		pacer.learned(chunk.walked, chunk.bytes, chunk.held)
		for _, sid := range chunk.sessions {
			sessions[sid] = struct{}{}
		}
		if err := d.pauseReDerive(ctx); err != nil {
			return err
		}
		busy, err := d.truncateWAL(ctx)
		if err != nil {
			return diskFull(fmt.Errorf("store: re-derive: the chunk is committed, but the WAL checkpoint failed: %w", err), "at the checkpoint after a chunk")
		}
		if busy {
			size := walSize(d.path)
			report.note(fmt.Sprintf("another connection still holds the database, which keeps %s of the write-ahead log until a later checkpoint", FormatBytes(size)))
			if size >= d.chunking.walCap {
				return fmt.Errorf("store: re-derive: %w at %s; rerun when that reader is gone", ErrReDeriveWALBlocked, FormatBytes(size))
			}
		}
	}
	return nil
}

type chunkResult struct {
	committed bool
	events    int
	walked    int
	sessions  []string
	bytes     int64
	held      time.Duration
}

func (d *DB) rederiveChunk(ctx context.Context, p ParserDeriver, queue []staleSource, next *int, component []string,
	pacer *rederivePacer, report *rederiveReport) (chunkResult, []string, error) {
	if err := ctx.Err(); err != nil {
		return chunkResult{}, nil, err
	}
	var (
		chunk   chunkResult
		walked  []rederiveSource
		outside []string
		held    time.Duration
	)
	entry := *next
	err := d.retryWriteLock(ctx, func() error {
		chunk, walked, outside = chunkResult{}, nil, nil
		*next = entry
		tx, err := d.writer.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: re-derive: begin chunk: %w", err)
		}
		defer tx.Rollback()
		began := time.Now()
		defer func() { held = time.Since(began) }()

		var pending []rederiveSource
		if component != nil {
			if pending, err = staleComponent(ctx, tx, p, component); err != nil {
				return err
			}
			if len(pending) == 0 {
				return nil
			}
			if err := d.requireReDeriveRoom(sourceBytes(pending)); err != nil {
				return err
			}
		}
		archive := d.ArchiveEnabled()
		w, err := prepareReDeriveWriter(ctx, tx, archive)
		if err != nil {
			return err
		}
		defer w.Close()

		for {
			var src rederiveSource
			var ok bool
			if component != nil {
				ok = len(walked) < len(pending)
				if ok {
					src = pending[len(walked)]
				}
			} else {
				src, ok, err = d.pullSeed(ctx, tx, p.OutputVersion, queue, next, pacer, rederiveChunkState{
					sources: len(walked), events: chunk.walked, bytes: chunk.bytes, elapsed: time.Since(began),
				})
				if err != nil {
					return err
				}
			}
			if !ok {
				break
			}
			counted, before := src.stale, chunk.events
			n, err := walkSource(ctx, w, p, &src, func(rows int) {
				if !counted {
					rows = 0
				}
				report.walking(before + rows)
			})
			if err != nil {
				return err
			}
			walked = append(walked, src)
			chunk.walked += n
			if counted {
				chunk.events += n
			}
			chunk.bytes += src.bytes
		}
		if len(walked) == 0 {
			return nil
		}
		outside, err = w.outsideSources(ctx, walked)
		if err != nil {
			return err
		}
		if len(outside) > 0 {
			return nil
		}
		if chunk.sessions, err = w.finishSessions(ctx, tx); err != nil {
			return err
		}
		if archive {
			for _, src := range walked {
				if _, err := tx.ExecContext(ctx,
					`DELETE FROM event_blocks WHERE source_id = ? AND NOT EXISTS (SELECT 1 FROM event_records r WHERE r.block_id = event_blocks.id)`,
					src.id); err != nil {
					return fmt.Errorf("store: re-derive source %s: reclaim archive blocks: %w", src.id, err)
				}
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: re-derive: commit chunk: %w", err)
		}
		if archive {
			invalidateArchiveCache()
		}
		chunk.committed = true
		return nil
	})
	chunk.held = held
	if err != nil {
		return chunkResult{}, nil, diskFull(err, "inside a chunk")
	}
	if chunk.committed || len(outside) == 0 {
		return chunk, nil, nil
	}
	expanded := slices.Compact(slices.Sorted(slices.Values(slices.Concat(sourceIDs(walked), outside))))
	if slices.Equal(expanded, component) {
		return chunkResult{}, nil, fmt.Errorf("store: re-derive agent %s: sessions hold rows from sources %v, which the chunk cannot absorb", p.Agent, outside)
	}
	report.note(fmt.Sprintf("expanding a chunk with %d more sources that share its sessions", len(expanded)-len(walked)))
	return chunkResult{}, expanded, nil
}

func (d *DB) pauseReDerive(ctx context.Context) error {
	timer := time.NewTimer(d.chunking.pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func walSize(database string) int64 {
	info, err := os.Stat(database + "-wal")
	if err != nil {
		return 0
	}
	return info.Size()
}

func (d *DB) truncateWAL(ctx context.Context) (bool, error) {
	conn, err := d.writer.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	ctx = context.WithoutCancel(ctx)
	if _, err := conn.ExecContext(ctx, fmt.Sprintf(`PRAGMA busy_timeout = %d`, rederiveCheckpointWait.Milliseconds())); err != nil {
		return false, fmt.Errorf("store: re-derive: shorten the checkpoint wait: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), fmt.Sprintf(`PRAGMA busy_timeout = %d`, busyTimeoutMs))
	}()
	var busy, logged, checkpointed int
	err = conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logged, &checkpointed)
	if err != nil && !busyDatabase(err) {
		return false, err
	}
	blocked := err != nil || busy != 0
	if blocked {
		d.observer.Add("sqlite_outcomes", 1, "busy")
	}
	return blocked, nil
}

type sourceVersions struct {
	oldest int
	newest int
	events int
}

type staleSource struct {
	id     string
	events int
	bytes  int64
}

func (d *DB) planReDerive(ctx context.Context, byAgent map[string]ParserDeriver) (map[string][]staleSource, error) {
	tx, err := d.readerPool().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("store: re-derive: begin the parser version scan: %w", err)
	}
	defer tx.Rollback()

	hasArchive, err := detectArchiveSchema(ctx, tx)
	if err != nil {
		return nil, err
	}
	table := "events"
	if hasArchive {
		table = "event_records"
	}
	query := fmt.Sprintf(
		`SELECT source_id, min(parser_version), max(parser_version), count(*) FROM %s INDEXED BY events_source_parser_version GROUP BY source_id`,
		table)
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("store: re-derive: read parser versions: %w", err)
	}
	versions := map[string]sourceVersions{}
	for rows.Next() {
		var id string
		var v sourceVersions
		if err := rows.Scan(&id, &v.oldest, &v.newest, &v.events); err != nil {
			rows.Close()
			return nil, fmt.Errorf("store: re-derive: read parser versions: %w", err)
		}
		versions[id] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: re-derive: read parser versions: %w", err)
	}

	rows, err = tx.QueryContext(ctx, `SELECT id, agent, cursor_bytes FROM sources`)
	if err != nil {
		return nil, fmt.Errorf("store: re-derive: list sources: %w", err)
	}
	plans := map[string][]staleSource{}
	for rows.Next() {
		var id, agent string
		var bytes int64
		if err := rows.Scan(&id, &agent, &bytes); err != nil {
			rows.Close()
			return nil, fmt.Errorf("store: re-derive: list sources: %w", err)
		}
		p, bound := byAgent[agent]
		if !bound {
			continue
		}
		v, stored := versions[id]
		if !stored {
			continue
		}
		if v.newest > p.OutputVersion {
			rows.Close()
			return nil, fmt.Errorf("store: re-derive agent %s: stored rows carry parser output version %d above this build's %d; upgrade before re-deriving",
				agent, v.newest, p.OutputVersion)
		}
		if v.oldest < p.OutputVersion {
			plans[agent] = append(plans[agent], staleSource{id: id, events: v.events, bytes: bytes})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: re-derive: list sources: %w", err)
	}
	for _, queue := range plans {
		slices.SortFunc(queue, func(a, b staleSource) int { return cmp.Compare(a.id, b.id) })
	}
	return plans, nil
}

type rederiveChunkState struct {
	sources int
	events  int
	bytes   int64
	elapsed time.Duration
}

type rederivePacer struct {
	bounds     rederiveChunking
	msPerEvent float64
	msPerMiB   float64
}

func newReDerivePacer(bounds rederiveChunking) rederivePacer {
	return rederivePacer{bounds: bounds, msPerEvent: 1, msPerMiB: 100}
}

func (p *rederivePacer) admit(seed staleSource, soFar rederiveChunkState) bool {
	if soFar.sources >= p.bounds.sources || soFar.events+seed.events > p.bounds.events || soFar.bytes+seed.bytes > p.bounds.bytes {
		return false
	}
	predicted := time.Duration(math.Max(float64(seed.events)*p.msPerEvent, float64(seed.bytes)*p.msPerMiB/(1<<20)) * float64(time.Millisecond))
	return soFar.elapsed+predicted <= p.bounds.hold
}

func (p *rederivePacer) learned(events int, bytes int64, held time.Duration) {
	if events == 0 || held <= 0 {
		return
	}
	ms := float64(held) / float64(time.Millisecond)
	p.msPerEvent = ms / float64(events)
	if bytes > 0 {
		p.msPerMiB = ms * (1 << 20) / float64(bytes)
	}
}

func (d *DB) pullSeed(ctx context.Context, tx *sql.Tx, version int, queue []staleSource, next *int,
	pacer *rederivePacer, soFar rederiveChunkState) (rederiveSource, bool, error) {
	for *next < len(queue) {
		seed := queue[*next]
		stale, err := sourceIsStale(ctx, tx, version, seed.id)
		if err != nil {
			return rederiveSource{}, false, err
		}
		if !stale {
			*next++
			continue
		}
		if soFar.sources > 0 && !pacer.admit(seed, soFar) {
			break
		}
		chunkBytes := uint64(max(soFar.bytes, 0)) + uint64(max(seed.bytes, 0))
		free, err := d.reDeriveFree()
		if err != nil {
			return rederiveSource{}, false, err
		}
		if free < reDeriveChunkNeed(chunkBytes) {
			if soFar.sources == 0 {
				return rederiveSource{}, false, insufficientReDeriveSpace(d.path, chunkBytes, free)
			}
			break
		}
		src, found, err := loadSource(ctx, tx, seed.id)
		if err != nil {
			return rederiveSource{}, false, err
		}
		*next++
		if !found {
			continue
		}
		src.stale = true
		return src, true, nil
	}
	return rederiveSource{}, false, nil
}

type rederiveSource struct {
	id          string
	device      string
	path        string
	firstNative string
	workspace   string
	bytes       int64
	stale       bool
}

const rederiveSourceColumns = `id, device_id, path, first_native_id, workspace_path, cursor_bytes`

func staleComponent(ctx context.Context, tx *sql.Tx, p ParserDeriver, ids []string) ([]rederiveSource, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT `+rederiveSourceColumns+` FROM sources WHERE agent = ? AND id IN (`+
			placeholders(len(ids))+`) ORDER BY id`, stringArgs(append([]string{p.Agent}, ids...))...)
	if err != nil {
		return nil, fmt.Errorf("store: re-derive agent %s: list sources: %w", p.Agent, err)
	}
	sources, err := scanSources(rows)
	if err != nil {
		return nil, fmt.Errorf("store: re-derive agent %s: list sources: %w", p.Agent, err)
	}
	stale := false
	for i := range sources {
		sources[i].stale, err = sourceIsStale(ctx, tx, p.OutputVersion, sources[i].id)
		if err != nil {
			return nil, err
		}
		stale = stale || sources[i].stale
	}
	if !stale {
		return nil, nil
	}
	return sources, nil
}

func loadSource(ctx context.Context, tx *sql.Tx, id string) (rederiveSource, bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+rederiveSourceColumns+` FROM sources WHERE id = ?`, id)
	if err != nil {
		return rederiveSource{}, false, fmt.Errorf("store: re-derive: read source: %w", err)
	}
	sources, err := scanSources(rows)
	if err != nil {
		return rederiveSource{}, false, fmt.Errorf("store: re-derive: read source: %w", err)
	}
	if len(sources) == 0 {
		return rederiveSource{}, false, nil
	}
	return sources[0], true, nil
}

func scanSources(rows *sql.Rows) ([]rederiveSource, error) {
	defer rows.Close()
	var sources []rederiveSource
	for rows.Next() {
		var s rederiveSource
		var firstNative, workspace sql.NullString
		if err := rows.Scan(&s.id, &s.device, &s.path, &firstNative, &workspace, &s.bytes); err != nil {
			return nil, err
		}
		s.firstNative = firstNative.String
		s.workspace = workspace.String
		sources = append(sources, s)
	}
	return sources, rows.Err()
}

func sourceIsStale(ctx context.Context, tx *sql.Tx, version int, sourceID string) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx,
		`SELECT 1 FROM events WHERE source_id = ? AND parser_version < ? LIMIT 1`, sourceID, version).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: re-derive source %s: read parser versions: %w", sourceID, err)
	}
	return true, nil
}

func sourceBytes(sources []rederiveSource) uint64 {
	var total uint64
	for _, src := range sources {
		total += uint64(max(src.bytes, 0))
	}
	return total
}

func sourceIDs(sources []rederiveSource) []string {
	ids := make([]string, len(sources))
	for i, src := range sources {
		ids[i] = src.id
	}
	return ids
}

const rederiveRewriteQuery = `UPDATE events SET
  time_ms = ?, kind = ?, role = ?, tool_name = ?, text = ?,
  metadata = ?, ordinal = ?, parser_version = ?
WHERE id = ?`

const rederiveMoveQuery = `UPDATE events SET
  session_id = ?, time_ms = ?, kind = ?, role = ?, tool_name = ?, text = ?,
  metadata = ?, ordinal = ?, duplicate_of = ?, parser_version = ?
WHERE id = ?`

const archiveRederiveRewriteQuery = `UPDATE event_records SET
  time_ms = ?, kind = ?, role = ?, tool_name = ?, text = ?, raw_json = ?,
  metadata = ?, ordinal = ?, parser_version = ?, block_id = NULL, block_slot = NULL
WHERE id = ?`

const archiveRederiveMoveQuery = `UPDATE event_records SET
  session_id = ?, time_ms = ?, kind = ?, role = ?, tool_name = ?, text = ?, raw_json = ?,
  metadata = ?, ordinal = ?, duplicate_of = ?, parser_version = ?, block_id = NULL, block_slot = NULL
WHERE id = ?`

type touchedSession struct {
	state   *rebuiltSession
	written int
}

type rederiveWriter struct {
	*eventWriter

	archive        bool
	refill         *sql.Stmt
	firstNativeOf  *sql.Stmt
	setFirstNative *sql.Stmt
	ftsDelete      *sql.Stmt
	ftsInsert      *sql.Stmt
	cjkDelete      *sql.Stmt
	cjkInsert      *sql.Stmt
	clearUsage     *sql.Stmt
	sessionRows    *sql.Stmt
	sessionSources *sql.Stmt

	sessions map[string]*touchedSession
}

func prepareReDeriveWriter(ctx context.Context, tx *sql.Tx, archive bool) (*rederiveWriter, error) {
	payloads, err := prepareRederivePayloadReader(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("store: re-derive: prepare statement: %w", err)
	}
	rewriteQuery := rederiveRewriteQuery
	moveQuery := rederiveMoveQuery
	if archive {
		rewriteQuery = archiveRederiveRewriteQuery
		moveQuery = archiveRederiveMoveQuery
	}
	w, err := prepareEventWriter(ctx, tx, payloads, moveQuery)
	if err != nil {
		payloads.Close()
		return nil, fmt.Errorf("store: re-derive: prepare statement: %w", err)
	}
	rw := &rederiveWriter{
		eventWriter: w,
		archive:     archive,
		sessions:    map[string]*touchedSession{},
	}
	stmts := []struct {
		dst   **sql.Stmt
		query string
	}{
		{&rw.refill, rewriteQuery},
		{&rw.firstNativeOf, `SELECT s.native_id FROM events e JOIN sessions s ON s.id = e.session_id WHERE e.id = ?`},
		{&rw.setFirstNative, `UPDATE sources SET first_native_id = ? WHERE id = ?`},
		{&rw.ftsDelete, `INSERT INTO events_fts(events_fts, rowid, text) VALUES ('delete', ?, ?)`},
		{&rw.ftsInsert, `INSERT INTO events_fts(rowid, text) VALUES (?, ?)`},
		{&rw.cjkDelete, `DELETE FROM event_cjk WHERE event_id = ?`},
		{&rw.cjkInsert, `INSERT INTO event_cjk(event_id, bigrams) VALUES (?, ?)`},
		{&rw.clearUsage, `DELETE FROM session_token_usage WHERE session_id = ?`},
		{&rw.sessionRows, `SELECT count(*) FROM events WHERE session_id = ?`},
		{&rw.sessionSources, `SELECT DISTINCT source_id FROM events WHERE session_id = ?`},
	}
	for i, s := range stmts {
		stmt, err := tx.PrepareContext(ctx, s.query)
		if err != nil {
			rw.Close()
			return nil, fmt.Errorf("store: re-derive: prepare statement %d: %w", i+1, err)
		}
		*s.dst = stmt
	}
	return rw, nil
}

func (w *rederiveWriter) Close() {
	for _, stmt := range []*sql.Stmt{
		w.refill, w.firstNativeOf, w.setFirstNative, w.ftsDelete, w.ftsInsert,
		w.cjkDelete, w.cjkInsert, w.clearUsage, w.sessionRows, w.sessionSources,
	} {
		if stmt != nil {
			stmt.Close()
		}
	}
	w.eventWriter.Close()
	if w.payloads != nil {
		w.payloads.Close()
	}
}

func (w *rederiveWriter) touch(ctx context.Context, sid string) (*touchedSession, error) {
	if st, ok := w.sessions[sid]; ok {
		return st, nil
	}
	if _, err := w.clearUsage.ExecContext(ctx, sid); err != nil {
		return nil, fmt.Errorf("store: re-derive session %s: clear token totals: %w", sid, err)
	}
	st := &touchedSession{}
	w.sessions[sid] = st
	return st, nil
}

type storedEvent struct {
	id        int64
	offset    int64
	session   string
	text      sql.NullString
	duplicate sql.NullInt64
	version   int
	raw       string
}

func walkSource(ctx context.Context, w *rederiveWriter, p ParserDeriver, src *rederiveSource, progress func(int)) (int, error) {
	native := src.firstNative
	lastOffset := int64(-1)
	walked := 0
	for {
		page, exhausted, err := w.readPage(ctx, src.id, lastOffset)
		if err != nil {
			return 0, fmt.Errorf("store: re-derive source %s: read records: %w", src.id, err)
		}
		if len(page) == 0 {
			break
		}
		if lastOffset == -1 && page[0].offset > 0 && native == "" {
			if err := w.firstNativeOf.QueryRowContext(ctx, page[0].id).Scan(&native); err != nil {
				return 0, fmt.Errorf("store: re-derive source %s: read first retained native ID: %w", src.id, err)
			}
			if _, err := w.setFirstNative.ExecContext(ctx, native, src.id); err != nil {
				return 0, fmt.Errorf("store: re-derive source %s: update first native ID: %w", src.id, err)
			}
		}
		for i := range page {
			e := page[i]
			if e.version > p.OutputVersion {
				return 0, fmt.Errorf("store: re-derive agent %s: record %d carries parser output version %d above this build's %d; upgrade before re-deriving",
					p.Agent, e.id, e.version, p.OutputVersion)
			}
			firstNative := native
			if e.offset == 0 {
				firstNative = ""
			}
			ev, err := p.Derive(DeriveInput{
				Agent: p.Agent, SourceID: src.id, SourcePath: src.path, SourceOffset: e.offset,
				RawJSON: e.raw, FirstNativeID: firstNative,
			})
			if err != nil {
				return 0, fmt.Errorf("store: re-derive source %s: record at offset %d: %w", src.id, e.offset, err)
			}
			if err := checkDerived(p, ev, e.id, e.offset, e.raw); err != nil {
				return 0, fmt.Errorf("store: re-derive source %s: %w", src.id, err)
			}
			if e.offset == 0 && ev.NativeID != src.firstNative {
				if _, err := w.setFirstNative.ExecContext(ctx, ev.NativeID, src.id); err != nil {
					return 0, fmt.Errorf("store: re-derive source %s: update first native ID: %w", src.id, err)
				}
				src.firstNative = ev.NativeID
			}
			native = ev.NativeID
			lastOffset = e.offset
			if err := w.rewrite(ctx, src, p, e, ev); err != nil {
				return 0, err
			}
			walked++
		}
		progress(walked)
		if exhausted {
			break
		}
	}
	return walked, nil
}

func (w *rederiveWriter) readPage(ctx context.Context, sourceID string, after int64) ([]storedEvent, bool, error) {
	return w.payloads.readRederivePage(ctx, sourceID, after, rederiveReadRows, rederiveReadBytes)
}

func checkDerived(p ParserDeriver, ev Event, id, offset int64, raw string) error {
	switch {
	case ev.Offset != offset:
		return fmt.Errorf("record %d: parser output starts at offset %d, but the stored record starts at %d: %w",
			id, ev.Offset, offset, ErrBatchRejected)
	case ev.End != offset+int64(len(raw))+1:
		return fmt.Errorf("record %d: parser output ends at %d, but the stored %d JSON bytes plus one terminator end at %d: %w",
			id, ev.End, len(raw), offset+int64(len(raw))+1, ErrBatchRejected)
	case ev.RawJSON != raw:
		return fmt.Errorf("record %d at offset %d: parser output rewrites the original record (%d and %d JSON bytes): %w",
			id, offset, len(raw), len(ev.RawJSON), ErrBatchRejected)
	case ev.NativeID == "":
		return fmt.Errorf("record %d at offset %d: parser output names no native session ID: %w", id, offset, ErrBatchRejected)
	case ev.HasOrdinal && ev.Ordinal < 0:
		return fmt.Errorf("record %d at offset %d: parser output has negative ordinal %d: %w", id, offset, ev.Ordinal, ErrBatchRejected)
	case ev.ParserVersion != p.OutputVersion:
		return fmt.Errorf("record %d at offset %d: parser output carries version %d, but the parser is bound as version %d: %w",
			id, offset, ev.ParserVersion, p.OutputVersion, ErrBatchRejected)
	}
	return nil
}

func (w *rederiveWriter) rewrite(ctx context.Context, src *rederiveSource, p ParserDeriver, e storedEvent, ev Event) error {
	sid := SessionID(src.device, p.Agent, ev.NativeID)
	if _, err := w.touch(ctx, e.session); err != nil {
		return err
	}
	st, err := w.touch(ctx, sid)
	if err != nil {
		return err
	}
	if err := w.ensureSessionRow(ctx, sid, p.Agent, src.device, ev.NativeID); err != nil {
		return fmt.Errorf("store: re-derive source %s: ensure session: %w", src.id, err)
	}
	duplicateOf, err := w.originalBefore(ctx, sid, &ev, src.id, e)
	if err != nil {
		return fmt.Errorf("store: re-derive source %s: look up ordinal at offset %d: %w", src.id, ev.Offset, err)
	}
	text := sql.NullString{String: ev.Text, Valid: ev.Text != ""}
	if duplicateOf.Valid {
		text = sql.NullString{}
	}
	var storedText, dup any
	if text.Valid {
		storedText = text.String
	}
	if duplicateOf.Valid {
		dup = duplicateOf.Int64
	}
	metadata := ev.Metadata
	if metadata == "" {
		metadata = "{}"
	}
	var timeMS any
	if ev.HasTime {
		timeMS = ev.TimeMS
	}
	var ordinal any
	if ev.HasOrdinal {
		ordinal = ev.Ordinal
	}
	var values []any
	if w.archive {
		values = []any{timeMS, ev.Kind, nullString(ev.Role), nullString(ev.ToolName), storedText, e.raw, metadata, ordinal}
	} else {
		values = []any{timeMS, ev.Kind, nullString(ev.Role), nullString(ev.ToolName), storedText, metadata, ordinal}
	}
	write := w.refill
	if sid != e.session || duplicateOf != e.duplicate {
		write = w.write
		values = append([]any{sid}, append(values, dup)...)
	}
	if _, err := write.ExecContext(ctx, append(values, p.OutputVersion, e.id)...); err != nil {
		return fmt.Errorf("store: re-derive source %s: rewrite record at offset %d: %w", src.id, ev.Offset, err)
	}
	if text != e.text {
		if err := w.reindex(ctx, e.id, e.text, text); err != nil {
			return fmt.Errorf("store: re-derive source %s: re-index record at offset %d: %w", src.id, ev.Offset, err)
		}
	}
	st.written++
	if duplicateOf.Valid {
		return nil
	}
	if st.state == nil {
		st.state = &rebuiltSession{id: sid}
	}
	state := st.state
	state.add(&ev)
	if state.workspace == "" {
		state.workspace = src.workspace
	}
	if ev.Prompt != "" {
		candidate := promptRef{SourceID: src.id, SourceOffset: ev.Offset}
		kept := promptRef{SourceID: state.promptSource, SourceOffset: state.promptOffset}
		if !state.hasPrompt || candidate.before(kept) {
			state.hasPrompt, state.prompt, state.promptOffset, state.promptSource = true, ev.Prompt, ev.Offset, src.id
		}
	}
	if err := w.insertUsage(ctx, sid, &ev); err != nil {
		return fmt.Errorf("store: re-derive source %s: count usage at offset %d: %w", src.id, ev.Offset, err)
	}
	return nil
}

func (w *rederiveWriter) originalBefore(ctx context.Context, sid string, e *Event, sourceID string, stored storedEvent) (sql.NullInt64, error) {
	if !e.HasOrdinal {
		return sql.NullInt64{}, nil
	}
	return w.payloads.findOriginalBefore(ctx, sid, e.Ordinal, e.RawJSON, sourceID, stored.offset, stored.id)
}

func (w *rederiveWriter) reindex(ctx context.Context, id int64, oldText, newText sql.NullString) error {
	if oldText.String != "" {
		if _, err := w.ftsDelete.ExecContext(ctx, id, oldText.String); err != nil {
			return err
		}
	}
	if _, err := w.cjkDelete.ExecContext(ctx, id); err != nil {
		return err
	}
	if !newText.Valid {
		return nil
	}
	if _, err := w.ftsInsert.ExecContext(ctx, id, newText.String); err != nil {
		return err
	}
	if bigrams := CJKBigrams(newText.String); bigrams != "" {
		if _, err := w.cjkInsert.ExecContext(ctx, id, bigrams); err != nil {
			return err
		}
	}
	return nil
}

func (w *rederiveWriter) outsideSources(ctx context.Context, walked []rederiveSource) ([]string, error) {
	walkedSet := make(map[string]bool, len(walked))
	for _, src := range walked {
		walkedSet[src.id] = true
	}
	var outside []string
	for _, sid := range slices.Sorted(maps.Keys(w.sessions)) {
		var stored int
		if err := w.sessionRows.QueryRowContext(ctx, sid).Scan(&stored); err != nil {
			return nil, fmt.Errorf("store: re-derive session %s: count rows: %w", sid, err)
		}
		if stored == w.sessions[sid].written {
			continue
		}
		rows, err := w.sessionSources.QueryContext(ctx, sid)
		if err != nil {
			return nil, fmt.Errorf("store: re-derive session %s: list sources: %w", sid, err)
		}
		unwalked := false
		for rows.Next() {
			var sourceID string
			if err := rows.Scan(&sourceID); err != nil {
				rows.Close()
				return nil, fmt.Errorf("store: re-derive session %s: list sources: %w", sid, err)
			}
			if walkedSet[sourceID] {
				continue
			}
			outside = append(outside, sourceID)
			unwalked = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("store: re-derive session %s: list sources: %w", sid, err)
		}
		if !unwalked {
			return nil, fmt.Errorf("store: re-derive session %s: %d rows are stored, but the chunk rewrote %d from every source it walked",
				sid, stored, w.sessions[sid].written)
		}
	}
	return outside, nil
}

func (w *rederiveWriter) finishSessions(ctx context.Context, tx *sql.Tx) ([]string, error) {
	var done []string
	for _, sid := range slices.Sorted(maps.Keys(w.sessions)) {
		if st := w.sessions[sid]; st.written > 0 {
			if err := finalizeSession(ctx, tx, st.state); err != nil {
				return nil, err
			}
			done = append(done, sid)
		}
	}
	for _, sid := range slices.Sorted(maps.Keys(w.sessions)) {
		if st := w.sessions[sid]; st.written == 0 {
			dropped, err := dropSessionIfEmpty(ctx, tx, sid)
			if err != nil {
				return nil, fmt.Errorf("store: re-derive: %w", err)
			}
			if dropped {
				done = append(done, sid)
			}
		}
	}
	return done, nil
}

func finalizeSession(ctx context.Context, tx *sql.Tx, st *rebuiltSession) error {
	var metadata, deviceID string
	if err := tx.QueryRowContext(ctx,
		`SELECT metadata, device_id FROM sessions WHERE id = ?`, st.id).Scan(&metadata, &deviceID); err != nil {
		return fmt.Errorf("store: re-derive session %s: read metadata: %w", st.id, err)
	}
	cwd := st.cwd
	if cwd == "" {
		cwd = st.workspace
	}
	repo := sql.NullString{String: st.repo, Valid: st.repo != ""}
	if !repo.Valid && cwd != "" {
		var err error
		if repo, err = workspaceRepo(ctx, tx, deviceID, cwd); err != nil {
			return fmt.Errorf("store: re-derive session %s: read workspace repository: %w", st.id, err)
		}
	}
	md := map[string]json.RawMessage{}
	if metadata != "" && metadata != "{}" {
		if err := json.Unmarshal([]byte(metadata), &md); err != nil {
			return fmt.Errorf("store: re-derive session %s: session metadata is not a JSON object: %w", st.id, err)
		}
	}
	var firstPrompt any
	if st.hasPrompt {
		firstPrompt = st.prompt
		encoded, err := json.Marshal(promptRef{SourceID: st.promptSource, SourceOffset: st.promptOffset})
		if err != nil {
			return fmt.Errorf("store: re-derive session %s: encode first-prompt reference: %w", st.id, err)
		}
		md["firstPromptRef"] = encoded
	} else {
		delete(md, "firstPromptRef")
	}
	encodedMetadata, err := json.Marshal(md)
	if err != nil {
		return fmt.Errorf("store: re-derive session %s: encode session metadata: %w", st.id, err)
	}
	var started, last any
	if st.hasMin {
		started = st.minMS
	}
	if st.hasMax {
		last = st.maxMS
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sessions SET
		   event_count = ?, started_at_ms = ?, last_event_at_ms = ?,
		   cwd = ?, branch = ?, repo = ?, model = ?, first_prompt = ?, metadata = ?
		 WHERE id = ?`,
		st.count, started, last,
		nullString(cwd), nullString(st.branch), repo, nullString(st.model),
		firstPrompt, string(encodedMetadata), st.id); err != nil {
		return fmt.Errorf("store: re-derive session %s: update aggregates: %w", st.id, err)
	}
	return nil
}
