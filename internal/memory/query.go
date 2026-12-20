package memory

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/secrets"
	"github.com/nibzard/ohya/internal/store"
)

const (
	DefaultMaxRows        = 500
	DefaultMaxOutputBytes = 256 << 10
	DefaultMaxQueryBytes  = 64 << 10
	DefaultMaxDecodeBytes = 64 << 20
	DefaultDeadline       = 5 * time.Second
	DefaultMaxConcurrency = 4

	DefaultMaxAnnotateRequestBytes = 1 << 20

	maxSQLiteLimitLength         = 4 << 20
	sqliteLimitExprDepth         = 64
	sqliteLimitCompoundSelect    = 16
	sqliteLimitLikePatternLength = 256
	sqliteLimitColumn            = 128
)

var (
	ErrBusy               = errors.New("server busy: too many concurrent queries, retry")
	ErrMultipleStatements = errors.New("exactly one SQL statement per call")
	ErrEmptyQuery         = errors.New("empty query")
	ErrQueryTooLarge      = errors.New("query text exceeds the input limit")
	ErrDenied             = errors.New("not authorized: the sql tool runs SELECT and read-only PRAGMA only")
	ErrDeadline           = errors.New("execution deadline exceeded")
)

type Options struct {
	WriterID                string
	MaxRows                 int
	MaxOutputBytes          int
	MaxQueryBytes           int
	MaxDecodeBytes          int64
	Deadline                time.Duration
	MaxConcurrency          int
	MaxAnnotateRequestBytes int
	DenyTables              []string
	DenyIdentifiers         []string
	Usage                   UsageSink
	Observer                observe.Observer
	Events                  observe.EventSink
	ObserveDir              string
}

func (o Options) WithDefaults() Options {
	if o.MaxRows <= 0 {
		o.MaxRows = DefaultMaxRows
	}
	if o.MaxOutputBytes <= 0 {
		o.MaxOutputBytes = DefaultMaxOutputBytes
	}
	if o.MaxQueryBytes <= 0 {
		o.MaxQueryBytes = DefaultMaxQueryBytes
	}
	if o.MaxDecodeBytes <= 0 {
		o.MaxDecodeBytes = DefaultMaxDecodeBytes
	}
	if o.Deadline <= 0 {
		o.Deadline = DefaultDeadline
	}
	if o.MaxConcurrency <= 0 {
		o.MaxConcurrency = DefaultMaxConcurrency
	}
	if o.MaxAnnotateRequestBytes <= 0 {
		o.MaxAnnotateRequestBytes = DefaultMaxAnnotateRequestBytes
	}
	return o
}

type Result struct {
	Columns           []string        `json:"columns"`
	Rows              [][]any         `json:"rows"`
	RowCount          int             `json:"row_count"`
	Truncated         bool            `json:"truncated"`
	TruncationReason  string          `json:"truncation_reason,omitempty"`
	Redactions        int             `json:"redactions,omitempty"`
	InjectionFlags    int             `json:"injection_flags,omitempty"`
	Hint              string          `json:"hint,omitempty"`
	Source            string          `json:"source,omitempty"`
	ReplicaAgeSeconds *int64          `json:"replica_age_seconds,omitempty"`
	Ingest            *observe.Ingest `json:"ingest,omitempty"`
	ElapsedMS         int64           `json:"elapsed_ms"`
	OutputBytes       int             `json:"output_bytes"`
}

const (
	TruncationReasonRows  = "row_limit"
	TruncationReasonBytes = "byte_limit"
)

type Engine struct {
	readers     *sql.DB
	hub         *store.DB
	options     Options
	observer    observe.Observer
	events      observe.EventSink
	traced      bool
	deniedTbls  map[string]bool
	deniedIdent map[string]bool
	spills      *spillWatcher
	heapLimit   atomic.Bool
	slots       chan struct{}
	mu          sync.Mutex
	active      int64
}

func New(readers *sql.DB, hub *store.DB, o Options) *Engine {
	o = o.WithDefaults()
	denied := make(map[string]bool, len(o.DenyTables)+1)
	denied["purged_sources"] = true
	for _, t := range o.DenyTables {
		denied[strings.ToLower(t)] = true
	}
	deniedIdents := make(map[string]bool, len(o.DenyIdentifiers)+len(store.ArchiveDeniedIdentifiers))
	for _, ident := range store.ArchiveDeniedIdentifiers {
		deniedIdents[strings.ToLower(ident)] = true
	}
	for _, ident := range o.DenyIdentifiers {
		if ident != "" {
			deniedIdents[strings.ToLower(ident)] = true
		}
	}
	observer := o.Observer
	if observer == nil {
		observer = observe.Disabled
	}
	return &Engine{
		readers:     readers,
		hub:         hub,
		options:     o,
		observer:    observer,
		events:      o.Events,
		traced:      o.Usage != nil || o.Observer != nil || o.Events != nil,
		deniedTbls:  denied,
		deniedIdent: deniedIdents,
		spills:      newSpillWatcher(store.SQLiteTempDir),
		slots:       make(chan struct{}, o.MaxConcurrency),
	}
}

func (e *Engine) ingestState() *observe.Ingest {
	if e.options.ObserveDir == "" {
		return nil
	}
	return observe.ReadIngest(e.options.ObserveDir, observe.NewSystemClock(), observe.ProbePID)
}

func (e *Engine) Query(ctx context.Context, query string) (Result, error) {
	origin := OriginFromContext(ctx)
	trace := newQueryTrace()
	start := time.Now()
	result, err := e.query(ctx, query, trace)
	elapsed := time.Since(start)
	trace.mu.Lock()
	trace.phases.TotalMS = elapsedMS(elapsed)
	trace.mu.Unlock()
	trace.finish()
	if err == nil {
		result.ElapsedMS = elapsed.Milliseconds()
		result.Ingest = e.ingestState()
	}
	if e.traced {
		if e.options.Usage != nil {
			e.options.Usage.Record(trace.usageRecord(e, origin, result, err, nil))
		}
		e.reportQuery(trace, result, err)
	}
	return result, err
}

func (e *Engine) query(ctx context.Context, query string, trace *queryTrace) (Result, error) {
	if len(query) > e.options.MaxQueryBytes {
		return Result{}, fmt.Errorf("%w: %d bytes exceed the %d byte input limit",
			ErrQueryTooLarge, len(query), e.options.MaxQueryBytes)
	}
	if err := CheckStatement(query); err != nil {
		return Result{}, err
	}
	if err := CheckDeniedIdentifiers(query, e.deniedIdent); err != nil {
		return Result{}, err
	}
	waitStart := time.Now()
	select {
	case e.slots <- struct{}{}:
		defer func() { <-e.slots }()
	default:
		e.observer.Add("sql_busy_rejections", 1)
		return Result{}, ErrBusy
	}
	trace.phases.AdmissionWaitMS = elapsedMS(time.Since(waitStart))
	e.enterQuery()
	defer e.leaveQuery()
	ctx, cancel := context.WithTimeout(ctx, e.options.Deadline)
	defer cancel()

	readerStart := time.Now()
	conn, err := e.readers.Conn(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("acquire reader: %w", err)
	}
	defer conn.Close()
	trace.phases.ReaderWaitMS = elapsedMS(time.Since(readerStart))
	execStart := time.Now()
	authorize := trace.authorizer(e.authorize)
	limit, planned := e.sqliteLengthCeiling(), statementLimit{}
	var plan statementPlan
	var run *spillRun
	if err := conn.Raw(func(c any) error {
		sqliteConn, ok := c.(*sqlite3.SQLiteConn)
		if !ok {
			return fmt.Errorf("reader connection is %T, want *sqlite3.SQLiteConn", c)
		}
		sqliteConn.RegisterAuthorizer(authorize)
		if err := e.confirmHeapLimit(ctx, sqliteConn, authorize); err != nil {
			return err
		}
		store.ResetArchiveDecodeBudget(sqliteConn, e.options.MaxDecodeBytes)
		sqliteConn.SetLimit(sqlite3.SQLITE_LIMIT_LENGTH, limit)
		sqliteConn.SetLimit(sqlite3.SQLITE_LIMIT_EXPR_DEPTH, sqliteLimitExprDepth)
		sqliteConn.SetLimit(sqlite3.SQLITE_LIMIT_COMPOUND_SELECT, sqliteLimitCompoundSelect)
		sqliteConn.SetLimit(sqlite3.SQLITE_LIMIT_LIKE_PATTERN_LENGTH, sqliteLimitLikePatternLength)
		sqliteConn.SetLimit(sqlite3.SQLITE_LIMIT_COLUMN, sqliteLimitColumn)
		if statementNeedsPlan(query) {
			var err error
			if plan, err = readStatementPlan(ctx, sqliteConn, query); err != nil {
				return err
			}
			if planned, err = plan.limit(limit); err != nil {
				return err
			}
			trace.reset()
			limit = planned.bytes
			sqliteConn.SetLimit(sqlite3.SQLITE_LIMIT_LENGTH, limit)
		}
		return nil
	}); err != nil {
		trace.phases.FirstRowMS = elapsedMS(time.Since(execStart))
		return Result{}, e.queryError(ctx, conn, limit, planned, err, query, trace)
	}
	defer func() {
		_ = conn.Raw(func(c any) error {
			if sqliteConn, ok := c.(*sqlite3.SQLiteConn); ok {
				store.ResetArchiveDecodeBudget(sqliteConn, 0)
			}
			return nil
		})
	}()

	fail := func(err error) error {
		return e.queryError(ctx, conn, limit, planned, e.spills.stopped(run, err), query, trace)
	}
	if plan.temporaries > 0 {
		var err error
		ctx, run, err = e.spills.watch(ctx, plan.dataBudget())
		if err != nil {
			return Result{}, fail(err)
		}
		defer func() {
			e.spills.unwatch(run)
			if plan.sortsWideRecords() {
				_ = conn.Raw(func(c any) error {
					return restoreReaderCache(context.Background(), c.(*sqlite3.SQLiteConn), authorize)
				})
			}
		}()
	}
	if plan.sortsWideRecords() {
		if err := conn.Raw(func(c any) error {
			return setReaderPragma(ctx, c.(*sqlite3.SQLiteConn), authorize, fmt.Sprintf("PRAGMA cache_size = -%d", sorterCacheKiB))
		}); err != nil {
			return Result{}, fail(err)
		}
	}

	rows, err := conn.QueryContext(ctx, query)
	trace.phases.FirstRowMS = elapsedMS(time.Since(execStart))
	if err != nil {
		return Result{}, fail(err)
	}
	defer rows.Close()

	columns, err := rows.Columns()
	if err != nil {
		return Result{}, fmt.Errorf("read columns: %w", err)
	}
	result := Result{Columns: columns, Rows: [][]any{}}
	bytes := 0
	iterStart := time.Now()
	for rows.Next() {
		if len(result.Rows) == e.options.MaxRows {
			result.Truncated, result.TruncationReason = true, TruncationReasonRows
			break
		}
		rawValues, err := scanRawRow(rows, len(result.Columns))
		if err != nil {
			return Result{}, err
		}
		if rawRowExceedsLimit(rawValues, e.options.MaxOutputBytes-bytes) {
			result.Truncated, result.TruncationReason = true, TruncationReasonBytes
			break
		}
		row := encodeRowValues(rawValues)
		redactions, injectionFlags := screenRow(row)
		encoded, err := json.Marshal(row)
		if err != nil {
			return Result{}, fmt.Errorf("encode row: %w", err)
		}
		if bytes+len(encoded) > e.options.MaxOutputBytes {
			result.Truncated, result.TruncationReason = true, TruncationReasonBytes
			break
		}
		bytes += len(encoded)
		result.Rows = append(result.Rows, row)
		result.Redactions += redactions
		result.InjectionFlags += injectionFlags
	}
	trace.phases.IterationMS = elapsedMS(time.Since(iterStart))
	if err := rows.Err(); err != nil {
		rows.Close()
		return Result{}, fail(err)
	}
	result.RowCount = len(result.Rows)
	result.OutputBytes = bytes
	result.Hint = reactiveResultHint(query, trace, result)
	trace.resultBytes = int64(bytes)
	trace.rows = int64(result.RowCount)
	return result, nil
}

func TruncateResultBytes(res Result, maxBytes int) Result {
	if maxBytes <= 0 || res.OutputBytes <= maxBytes {
		return res
	}
	kept := [][]any{}
	total := 0
	for _, row := range res.Rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			break
		}
		if total+len(encoded) > maxBytes {
			break
		}
		kept = append(kept, row)
		total += len(encoded)
	}
	res.Rows = kept
	res.RowCount = len(kept)
	res.OutputBytes = total
	res.Truncated = true
	res.TruncationReason = TruncationReasonBytes
	if res.Hint == "" {
		res.Hint = hintTruncatedBytes
	}
	return res
}

func screenRow(row []any) (redactions, injectionFlags int) {
	for i, v := range row {
		s, ok := v.(string)
		if !ok {
			continue
		}
		r, n := secrets.Redact(s)
		if n > 0 {
			row[i] = r
			redactions += n
		}
		injectionFlags += secrets.InjectionFlags(r)
	}
	return redactions, injectionFlags
}

func scanRawRow(rows *sql.Rows, width int) ([]any, error) {
	values := make([]any, width)
	targets := make([]any, width)
	for i := range values {
		targets[i] = &values[i]
	}
	if err := rows.Scan(targets...); err != nil {
		return nil, fmt.Errorf("read row: %w", err)
	}
	return values, nil
}

func rawRowExceedsLimit(values []any, remaining int) bool {
	if remaining < 2 {
		return true
	}
	est := 2
	for _, v := range values {
		switch t := v.(type) {
		case []byte:
			est += base64.StdEncoding.EncodedLen(len(t)) + 2
		case string:
			est += len(t) + 2
		}
		if est > remaining {
			return true
		}
	}
	return false
}

func encodeRowValues(values []any) []any {
	for i, v := range values {
		values[i] = jsonValue(v)
	}
	return values
}

func jsonValue(v any) any {
	switch t := v.(type) {
	case []byte:
		return base64.StdEncoding.EncodeToString(t)
	case float64:
		switch {
		case math.IsNaN(t):
			return "NaN"
		case math.IsInf(t, 1):
			return "Infinity"
		case math.IsInf(t, -1):
			return "-Infinity"
		}
	}
	return v
}

const hintLike = "this query used LIKE and read events. For event text, select bounded candidate ids with events_fts MATCH before applying LIKE. For substrings inside a word, filter events by session_id and time range first"

const hintRawJSON = "this query read events.raw_json; each raw_json value holds a full original record: " +
	"select the event ids first with events_fts MATCH or session_id =, then read raw_json for those ids only"

const hintFTSSort = "this query read events_fts and events; sorting or joining events outside the FTS subquery reads every hit: " +
	"sort inside the FTS subquery: ORDER BY rowid DESC LIMIT n or ORDER BY rank LIMIT n"

const hintCount = "this query used count() and read events; a count reads every matching row: " +
	"for the total read sum(event_count) FROM sessions, and for one session read sessions.event_count"

const hintNarrow = "narrow the query: filter on an indexed column (session_id =, or a time_ms range " +
	"inside one session) and select ids in a covering subquery before you read text or raw_json"

const (
	hintTruncatedRows  = "result hit the row limit; narrow with LIMIT, session_id =, or a time_ms window"
	hintTruncatedBytes = "result hit the byte limit; use substr(text, 1, 400), select fewer columns, or return fewer rows with LIMIT or a shorter time window"
	hintEmptyRepo      = "0 rows; sessions.repo is NULL for worktrees, home, /tmp, or repos without a git origin; try filtering by cwd or listing recent sessions_settled"
)

func reactiveResultHint(query string, trace *queryTrace, result Result) string {
	switch {
	case result.Truncated && result.TruncationReason == TruncationReasonRows:
		return hintTruncatedRows
	case result.Truncated && result.TruncationReason == TruncationReasonBytes:
		return hintTruncatedBytes
	case result.RowCount == 0 && queryFiltersRepo(query, trace):
		return hintEmptyRepo
	default:
		return ""
	}
}

func (t *queryTrace) deadlineHint(query string) string {
	switch {
	case t.readRawJSON():
		return hintRawJSON
	case (t.readTable("events_fts") || t.readTable("events_cjk_fts")) && t.readTable("events"):
		return hintFTSSort
	case t.usedFunction("like") && t.readTable("events") && likeTargetsEvents(query):
		return hintLike
	case t.usedFunction("count") && t.readTable("events") && !t.readTable("events_fts"):
		return hintCount
	default:
		return hintNarrow
	}
}

func (e *Engine) sqliteLengthCeiling() int {
	return max(e.options.MaxOutputBytes*2, maxSQLiteLimitLength)
}

func (e *Engine) queryError(ctx context.Context, conn *sql.Conn, limit int, planned statementLimit, err error, query string, trace *queryTrace) error {
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrNomem {
		if planned.highlight {
			return fmt.Errorf("%w: %w", ErrHighlightTooLarge, err)
		}
		return fmt.Errorf("%w: %w", ErrSQLiteHeapLimit, err)
	}
	if errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrTooBig {
		return fmt.Errorf("query failed: %w. SQLite limits values and encoded rows to %d bytes for this statement%s. Use substr(text, 1, 4000), select fewer columns, use SELECT raw_json_bytes FROM event_sizes WHERE id = ... for event sizes, or reduce computed values", err, limit, planned.reason)
	}
	if IsStatementRefusal(err) {
		return err
	}
	loadSchema := func() (queryableSchema, bool) {
		if conn == nil {
			return queryableSchema{}, false
		}
		trace.finish()
		lookupCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		schema, serr := loadQueryableSchema(lookupCtx, conn, e.deniedTbls, e.deniedIdent)
		if serr != nil {
			return queryableSchema{}, false
		}
		return schema, true
	}
	return queryErrorWithSchema(err, query, e.options.Deadline, trace, loadSchema)
}

func queryErrorWithSchema(err error, query string, deadline time.Duration, trace *queryTrace, loadSchema func() (queryableSchema, bool)) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w (%s per call): %w; %s", ErrDeadline, deadline, err, trace.deadlineHint(query))
	}
	msg := err.Error()
	if strings.Contains(msg, store.ErrArchiveDecodeBudget.Error()) {
		return fmt.Errorf("query failed: %w", store.ErrArchiveDecodeBudget)
	}
	var serr sqlite3.Error
	if strings.Contains(msg, "not authorized") ||
		strings.Contains(msg, "is prohibited") ||
		strings.Contains(msg, "authorization denied") ||
		(errors.As(err, &serr) && serr.Code == sqlite3.ErrAuth) {
		return fmt.Errorf("%w: %w%s", ErrDenied, err, deniedFunctionHint(trace))
	}
	if hint := ftsTermHint(query, msg); hint != "" {
		return fmt.Errorf("query failed: %w\n%s", err, hint)
	}
	if hint := snippetColumnHint(msg, trace); hint != "" {
		return fmt.Errorf("query failed: %w\n%s", err, hint)
	}
	if colRef, ok := extractMissingColumn(msg); ok && loadSchema != nil {
		if schema, ok := loadSchema(); ok {
			if hint := columnErrorHint(query, colRef, schema); hint != "" {
				return fmt.Errorf("query failed: %w\n%s", err, hint)
			}
		}
	}
	return fmt.Errorf("query failed: %w", err)
}

const sqliteOpRecursive = 33

func (e *Engine) authorize(op int, arg1, arg2, _ string) int {
	switch op {
	case sqlite3.SQLITE_SELECT, sqliteOpRecursive:
		return sqlite3.SQLITE_OK
	case sqlite3.SQLITE_READ:
		if e.deniedTbls[strings.ToLower(arg1)] {
			return sqlite3.SQLITE_DENY
		}
		return sqlite3.SQLITE_OK
	case sqlite3.SQLITE_PRAGMA:
		target := strings.ToLower(arg2)
		if allowedPragmas[strings.ToLower(arg1)] && !e.deniedTbls[target] && !e.deniedIdent[target] {
			return sqlite3.SQLITE_OK
		}
		return sqlite3.SQLITE_DENY
	case sqlite3.SQLITE_FUNCTION:
		if _, denied := deniedFunctions[strings.ToLower(arg2)]; denied {
			return sqlite3.SQLITE_DENY
		}
		return sqlite3.SQLITE_OK
	default:
		return sqlite3.SQLITE_DENY
	}
}

func IsStatementRefusal(err error) bool {
	return errors.Is(err, ErrTooManyValues) || errors.Is(err, ErrTooManyTemporaries) ||
		errors.Is(err, ErrRowSet) || errors.Is(err, ErrTriggerProgram) ||
		errors.Is(err, ErrUnknownOpcode) || errors.Is(err, ErrTooMuchTemporaryData) ||
		errors.Is(err, ErrSQLiteHeapLimit) || errors.Is(err, ErrHighlightTooLarge) ||
		errors.Is(err, ErrMatchPatternTooLong) || errors.Is(err, store.ErrArchiveDecodeBudget)
}

var allowedPragmas = map[string]bool{
	"collation_list":   true,
	"data_version":     true,
	"database_list":    true,
	"foreign_key_list": true,
	"function_list":    true,
	"index_info":       true,
	"index_list":       true,
	"index_xinfo":      true,
	"module_list":      true,
	"pragma_list":      true,
	"table_info":       true,
	"table_list":       true,
	"table_xinfo":      true,
}

var deniedFunctions = map[string]string{
	"load_extension":     "",
	"fts3_tokenizer":     "",
	"json_group_array":   hintGrowingAggregates,
	"json_group_object":  hintGrowingAggregates,
	"jsonb_group_array":  hintGrowingAggregates,
	"jsonb_group_object": hintGrowingAggregates,
}

const hintGrowingAggregates = "json_group_array(), json_group_object(), jsonb_group_array(), and jsonb_group_object() keep every input row in memory until the statement ends, so the sql tool does not allow them. Collect the rows in the caller, or collect bounded pieces: SELECT group_concat(json_quote(x)) FROM (SELECT x FROM events WHERE session_id = 'id' LIMIT 100)"

func deniedFunctionHint(trace *queryTrace) string {
	if trace == nil {
		return ""
	}
	for name, hint := range deniedFunctions {
		if hint != "" && trace.usedFunction(name) {
			return "\n" + hint
		}
	}
	return ""
}
