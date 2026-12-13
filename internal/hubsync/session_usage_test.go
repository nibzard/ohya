package hubsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/observe/observertest"
	"github.com/nibzard/ohya/internal/store"
)

func startUsageSessionHub(t *testing.T, engineOpts memory.Options) *server {
	t.Helper()
	db := newTestDB(t)
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	for _, q := range []string{
		`INSERT INTO sessions(id,agent,device_id,native_id,first_prompt)
		 VALUES('claude:dev-b:sess-1','claude','` + deviceB + `','sess-1','Probe')`,
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-b','` + deviceB + `','claude','/repo/b.jsonl')`,
		`INSERT INTO events(id,session_id,source_id,source_offset,kind,raw_json,text)
		 VALUES(1,'claude:dev-b:sess-1','src-b',0,'message','{}','hello usage world'),
		       (2,'claude:dev-b:sess-1','src-b',100,'message','{}','second usage record'),
		       (3,'claude:dev-b:sess-1','src-b',200,'message','{}','third usage record'),
		       (4,'claude:dev-b:sess-1','src-b',300,'message','{}','fourth usage record'),
		       (5,'claude:dev-b:sess-1','src-b',400,'message','{}','fifth usage record')`,
	} {
		if _, err := db.Writer().Exec(q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	engine := memory.New(readers, db, engineOpts)
	return startEndpoint(t, db, &helloAuth{secret: "cred-1", device: deviceB}, Options{Remote: engine})
}

func recordingSession(t *testing.T, s *server, sink *remoteUsageSink, observer *observertest.Recorder) *RemoteSession {
	t.Helper()
	session := NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", s.addr)
		}, "cred-1",
		RemoteSessionOptions{DeviceID: deviceB, Usage: sink, Observer: observer})
	t.Cleanup(func() { session.Close() })
	return session
}

func clientContext() context.Context {
	return memory.WithOrigin(context.Background(), memory.Origin{
		Client:        "claude-code",
		ClientVersion: "2.1.280",
		Path:          observe.UsagePathLocal,
		SessionHint:   "sess-7",
	})
}

func TestRemoteSessionRecordsClientOutcome(t *testing.T) {
	sink := &remoteUsageSink{}
	observer := observertest.New()
	s := startUsageSessionHub(t, memory.Options{})
	session := recordingSession(t, s, sink, observer)
	ctx := clientContext()

	result, err := session.Query(ctx, `SELECT count(*) FROM events`)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount != 1 {
		t.Fatalf("query result = %+v", result)
	}
	records := sink.all()
	if len(records) != 1 {
		t.Fatalf("device-side records = %d, want 1", len(records))
	}
	record := records[0]
	if record.Tool != observe.UsageToolSQL || record.Outcome != observe.UsageOutcomeOK {
		t.Fatalf("tool/outcome = %s/%s", record.Tool, record.Outcome)
	}
	if record.Path != observe.UsagePathRemote {
		t.Fatalf("path = %s, want remote", record.Path)
	}
	if record.Client != observe.UsageClientClaudeCode || record.ClientVersion != "2.1" {
		t.Fatalf("client/version = %s/%s, want claude-code/2.1", record.Client, record.ClientVersion)
	}
	if record.DeviceID != deviceB {
		t.Fatalf("device_id = %s, want %s", record.DeviceID, deviceB)
	}
	if record.SessionHint != "sess-7" {
		t.Fatalf("session_hint = %s", record.SessionHint)
	}
	if record.Rows != 1 {
		t.Fatalf("rows = %d, want the client-observed row count 1", record.Rows)
	}
	if record.PhaseMS.TotalMS <= 0 {
		t.Fatalf("total_ms = %v, want the client-observed call time", record.PhaseMS.TotalMS)
	}
	if record.PhaseMS.ReaderWaitMS != 0 || record.PhaseMS.FirstRowMS != 0 || record.PhaseMS.IterationMS != 0 {
		t.Fatalf("device-side record carries hub phases: %+v", record.PhaseMS)
	}
	if len(record.Reads) != 0 || len(record.Functions) != 0 || record.FTS {
		t.Fatalf("device-side record carries hub authorizer data: %v %v %v", record.Reads, record.Functions, record.FTS)
	}
	if err := record.Validate(); err != nil {
		t.Fatalf("record invalid: %v", err)
	}

	if observer.Counter("sql_requests", "sql", "ok") != 1 {
		t.Fatalf("sql_requests(sql,ok) = %d", observer.Counter("sql_requests", "sql", "ok"))
	}
	if observer.DurationCount("sql_total_duration") != 1 {
		t.Fatalf("sql_total_duration samples = %d", observer.DurationCount("sql_total_duration"))
	}
	if observer.Counter("sql_rows") != 1 {
		t.Fatalf("sql_rows = %d", observer.Counter("sql_rows"))
	}
	if observer.UnknownAddCalls() != 0 {
		t.Fatalf("unknown Add calls = %d", observer.UnknownAddCalls())
	}
}

func TestRemoteSessionRecordsAnnotateOutcome(t *testing.T) {
	sink := &remoteUsageSink{}
	observer := observertest.New()
	s := startUsageSessionHub(t, memory.Options{})
	session := recordingSession(t, s, sink, observer)
	ctx := clientContext()

	if _, err := session.AnnotateAs(ctx, "spoofed", []byte(
		`{"operations":[{"op":"upsert","event_id":1,"namespace":"usage","key":"probe","value":1}]}`)); err != nil {
		t.Fatal(err)
	}
	records := sink.all()
	if len(records) != 1 {
		t.Fatalf("device-side records = %d, want 1", len(records))
	}
	record := records[0]
	if record.Tool != observe.UsageToolAnnotate || record.Outcome != observe.UsageOutcomeOK {
		t.Fatalf("tool/outcome = %s/%s", record.Tool, record.Outcome)
	}
	if record.Path != observe.UsagePathRemote || record.DeviceID != deviceB {
		t.Fatalf("path/device = %s/%s", record.Path, record.DeviceID)
	}
	if record.Client != observe.UsageClientClaudeCode {
		t.Fatalf("client = %s", record.Client)
	}
	if record.AnnotateOps == nil {
		t.Fatal("annotate record carries no annotate_ops")
	}
	if record.Rows != 0 || record.ResultBytes != 0 {
		t.Fatalf("annotate rows/bytes = %d/%d", record.Rows, record.ResultBytes)
	}
	if err := record.Validate(); err != nil {
		t.Fatalf("record invalid: %v", err)
	}

	_, err := session.AnnotateAs(ctx, "spoofed", []byte(
		`{"operations":[{"op":"upsert","event_id":1,"namespace":"usage","key":"probe","value":1,"writer_id":"attacker"}]}`))
	remoteError(t, err, CodeRejected, "writer_id")
	records = sink.all()
	if len(records) != 2 {
		t.Fatalf("device-side records = %d, want 2", len(records))
	}
	record = records[1]
	if record.Tool != observe.UsageToolAnnotate || record.Outcome != observe.UsageOutcomeRejected {
		t.Fatalf("rejected tool/outcome = %s/%s", record.Tool, record.Outcome)
	}
	if err := record.Validate(); err != nil {
		t.Fatalf("rejected record invalid: %v", err)
	}

	if observer.Counter("sql_requests", "annotate", "ok") != 1 {
		t.Fatalf("sql_requests(annotate,ok) = %d", observer.Counter("sql_requests", "annotate", "ok"))
	}
	if observer.Counter("sql_requests", "annotate", "rejected") != 1 {
		t.Fatalf("sql_requests(annotate,rejected) = %d", observer.Counter("sql_requests", "annotate", "rejected"))
	}
	if observer.Counter("annotate_validation_failures") != 1 {
		t.Fatalf("annotate_validation_failures = %d", observer.Counter("annotate_validation_failures"))
	}
	if observer.UnknownAddCalls() != 0 {
		t.Fatalf("unknown Add calls = %d", observer.UnknownAddCalls())
	}
}

func TestRemoteSessionRecordsTruncation(t *testing.T) {
	sink := &remoteUsageSink{}
	observer := observertest.New()
	s := startUsageSessionHub(t, memory.Options{MaxRows: 2})
	session := recordingSession(t, s, sink, observer)

	result, err := session.Query(clientContext(), `SELECT id FROM events`)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Truncated || result.TruncationReason != memory.TruncationReasonRows {
		t.Fatalf("truncated result = %+v", result)
	}
	records := sink.all()
	if len(records) != 1 || records[0].Outcome != observe.UsageOutcomeTruncatedRows {
		t.Fatalf("outcome = %+v, want truncated_rows", records)
	}
	if records[0].Rows != 2 {
		t.Fatalf("rows = %d, want 2", records[0].Rows)
	}
	if observer.Counter("sql_truncations", memory.TruncationReasonRows) != 1 {
		t.Fatalf("sql_truncations(row_limit) = %d", observer.Counter("sql_truncations", memory.TruncationReasonRows))
	}
	if observer.Counter("sql_rows") != 2 {
		t.Fatalf("sql_rows = %d", observer.Counter("sql_rows"))
	}
}

func TestRemoteSessionRecordsHubRejection(t *testing.T) {
	sink := &remoteUsageSink{}
	observer := observertest.New()
	s := startUsageSessionHub(t, memory.Options{})
	session := recordingSession(t, s, sink, observer)

	_, err := session.Query(clientContext(), `DELETE FROM events`)
	remoteError(t, err, CodeRejected, "not authorized")
	records := sink.all()
	if len(records) != 1 || records[0].Outcome != observe.UsageOutcomeRejected {
		t.Fatalf("records = %+v, want one rejected outcome", records)
	}
	if err := records[0].Validate(); err != nil {
		t.Fatalf("record invalid: %v", err)
	}
	if observer.Counter("sql_requests", "sql", "rejected") != 1 {
		t.Fatalf("sql_requests(sql,rejected) = %d", observer.Counter("sql_requests", "sql", "rejected"))
	}
	if observer.Counter("sql_rows") != 0 {
		t.Fatalf("failed call reported rows: %d", observer.Counter("sql_rows"))
	}
}

func TestRemoteSessionRecordsAStorageQuotaRefusal(t *testing.T) {
	sink := &remoteUsageSink{}
	observer := observertest.New()
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	db, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	engine := memory.New(readers, db, memory.Options{WriterID: "hub"})
	s := startEndpoint(t, db, &helloAuth{secret: "cred-1", device: deviceB}, Options{
		Remote: engine, DBPath: dbPath, MaxDBBytes: 1, Observer: observer,
	})
	session := recordingSession(t, s, sink, observer)

	_, err = session.AnnotateAs(clientContext(), "spoofed", []byte(
		`{"operations":[{"op":"upsert","event_id":1,"namespace":"usage","key":"probe","value":1}]}`))
	remoteError(t, err, CodeQuotaExceeded, "storage quota")
	records := sink.all()
	if len(records) != 1 || records[0].Outcome != observe.UsageOutcomeRejected {
		t.Fatalf("records = %+v, want one rejected outcome for the storage quota", records)
	}
	if err := records[0].Validate(); err != nil {
		t.Fatalf("record invalid: %v", err)
	}
	if got := observer.Counter("sql_requests", "annotate", "rejected"); got != 1 {
		t.Fatalf("sql_requests(annotate,rejected) = %d", got)
	}
	if got := observer.Counter("sql_requests", "annotate", "sql_error"); got != 0 {
		t.Fatalf("a refusal of the hub's storage quota is an SQL error on the device: sql_requests(annotate,sql_error) = %d", got)
	}
}

func TestRemoteSessionRecordsUnauthorized(t *testing.T) {
	sink := &remoteUsageSink{}
	db := newTestDB(t)
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	engine := memory.New(readers, db, memory.Options{WriterID: "hub"})
	s := startEndpoint(t, db, &helloAuth{secret: "cred-1", device: deviceB}, Options{Remote: engine})
	session := NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", s.addr)
		}, "wrong-credential",
		RemoteSessionOptions{DeviceID: deviceB, Usage: sink, Observer: observertest.New()})
	t.Cleanup(func() { session.Close() })

	if _, err := session.Query(clientContext(), `SELECT 1`); !errors.Is(err, ErrRemoteUnauthorized) {
		t.Fatalf("err = %v, want ErrRemoteUnauthorized", err)
	}
	records := sink.all()
	if len(records) != 1 || records[0].Outcome != observe.UsageOutcomeRejected {
		t.Fatalf("records = %+v, want one rejected outcome", records)
	}
	if err := records[0].Validate(); err != nil {
		t.Fatalf("record invalid: %v", err)
	}
}

func TestRemoteSessionClientOutcomeHoldsNoQueryText(t *testing.T) {
	const secret = "OHYA-SECRET-device-4b1e93"
	sink := &remoteUsageSink{}
	s := startUsageSessionHub(t, memory.Options{})
	session := recordingSession(t, s, sink, observertest.New())

	if _, err := session.Query(clientContext(),
		`SELECT count(*) FROM events WHERE text != '`+secret+`'`); err != nil {
		t.Fatal(err)
	}
	records := sink.all()
	if len(records) != 1 {
		t.Fatalf("device-side records = %d, want 1", len(records))
	}
	encoded, err := json.Marshal(records[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), secret) {
		t.Fatalf("device-side usage record leaks the SQL literal: %s", encoded)
	}
}

func TestRemoteUsageOutcomeClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, observe.UsageOutcomeOK},
		{"canceled", context.Canceled, observe.UsageOutcomeCancelled},
		{"caller deadline", context.DeadlineExceeded, observe.UsageOutcomeTimeout},
		{"stalled read", fmt.Errorf("%w: hubsync: remote query: read tcp: %w", ErrTransport, os.ErrDeadlineExceeded), observe.UsageOutcomeTransport},
		{"failed dial", fmt.Errorf("hubsync: remote session dial: %w: no route", ErrTransport), observe.UsageOutcomeTransport},
		{"conn deadline without a tag", fmt.Errorf("read tcp: %w", os.ErrDeadlineExceeded), observe.UsageOutcomeTransport},
		{"unauthorized", fmt.Errorf("%w: hubsync: auth: no", ErrRemoteUnauthorized), observe.UsageOutcomeRejected},
		{"too large", fmt.Errorf("%w: query holds 99999 bytes", ErrTooLarge), observe.UsageOutcomeRejected},
		{"empty query", fmt.Errorf("%w: hubsync: query has no SQL text", memory.ErrEmptyQuery), observe.UsageOutcomeRejected},
		{"empty annotate", fmt.Errorf("%w: hubsync: annotate request has no JSON", memory.ErrAnnotateRejected), observe.UsageOutcomeRejected},
		{"busy", &Error{Code: CodeBusy, Message: "busy"}, observe.UsageOutcomeBusy},
		{"hub deadline", hubRefusal(&Error{Code: CodeDeadline, Message: "execution deadline exceeded"}), observe.UsageOutcomeTimeout},
		{"older hub deadline", &Error{Code: CodeRejected, Message: "execution deadline exceeded"}, observe.UsageOutcomeRejected},
		{"rejected", &Error{Code: CodeRejected, Message: "not authorized"}, observe.UsageOutcomeRejected},
		{"wire too large", &Error{Code: CodeTooLarge, Message: "result"}, observe.UsageOutcomeRejected},
		{"storage quota", &Error{Code: CodeQuotaExceeded, Message: "hub storage quota reached"}, observe.UsageOutcomeRejected},
		{"internal", &Error{Code: CodeInternal, Message: "query failed"}, observe.UsageOutcomeSQLError},
		{"reply that breaks the protocol", errors.New(`hubsync: bad query reply marker "K"`), observe.UsageOutcomeSQLError},
	}
	for _, c := range cases {
		if got := remoteUsageOutcome(c.err, memory.Result{}); got != c.want {
			t.Fatalf("%s: outcome = %s, want %s", c.name, got, c.want)
		}
	}
	truncatedRows := memory.Result{Truncated: true, TruncationReason: memory.TruncationReasonRows}
	if got := remoteUsageOutcome(nil, truncatedRows); got != observe.UsageOutcomeTruncatedRows {
		t.Fatalf("truncated rows outcome = %s", got)
	}
	truncatedBytes := memory.Result{Truncated: true, TruncationReason: memory.TruncationReasonBytes}
	if got := remoteUsageOutcome(nil, truncatedBytes); got != observe.UsageOutcomeTruncatedBytes {
		t.Fatalf("truncated bytes outcome = %s", got)
	}
}
