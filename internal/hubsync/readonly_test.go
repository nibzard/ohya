package hubsync

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/observe/observertest"
	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/workspace"
)

func requireRefusal(t *testing.T, frame string, perr *Error, err error, code ErrorCode) {
	t.Helper()
	if err != nil || perr == nil || perr.Code != code {
		t.Fatalf("%s on a read-only hub = (%+v, %v), want %v", frame, perr, err, code)
	}
}

func TestReadOnlyHubAnswersCodeReadOnlyAndKeepsTheConnection(t *testing.T) {
	if got := CodeReadOnly.String(); got != "read-only" {
		t.Fatalf("CodeReadOnly.String() = %q, want read-only", got)
	}

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	db, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()
	engine := memory.New(readers, db, memory.Options{WriterID: deviceA})
	srv := startEndpoint(t, db, staticAuth{device: deviceA}, Options{
		Remote:   engine,
		DBPath:   dbPath,
		ReadOnly: true,
	})

	conn, err := net.Dial("tcp", srv.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}

	offered := CapZstdBatches | CapSourceWorkspace | CapBatchProbes | CapReadOnlyCode
	if err := WriteCapabilities(conn, offered); err != nil {
		t.Fatal(err)
	}
	caps, perr, err := ReadWelcome(conn)
	if err != nil || perr != nil || caps != offered {
		t.Fatalf("welcome = (%#x, %+v, %v), want %#x with the read-only code capability", uint16(caps), perr, err, uint16(offered))
	}

	if err := WriteRegistration(conn, Registration{DeviceID: deviceA, SourceID: testSource, Agent: "claude-code", Path: "/tmp/s.jsonl"}); err != nil {
		t.Fatal(err)
	}
	_, perr, err = ReadReply(conn)
	requireRefusal(t, "registration", perr, err, CodeReadOnly)

	if err := WriteSourceWorkspace(conn, SourceWorkspace{DeviceID: deviceA, SourceID: testSource, Path: "/work/app"}); err != nil {
		t.Fatal(err)
	}
	_, perr, err = ReadReply(conn)
	requireRefusal(t, "source workspace", perr, err, CodeReadOnly)

	batch := fixtureBatch(deviceA, testSource, withEnds(testRecords()))
	if err := WriteBatch(conn, batch); err != nil {
		t.Fatal(err)
	}
	_, perr, err = ReadReply(conn)
	requireRefusal(t, "batch with records", perr, err, CodeReadOnly)

	probe := batch
	probe.Records, probe.Start, probe.End = nil, 0, 0
	if err := WriteBatch(conn, probe); err != nil {
		t.Fatal(err)
	}
	if _, perr, err := ReadReply(conn); err != nil || perr == nil || perr.Code == CodeReadOnly {
		t.Fatalf("cursor probe of a source the hub does not know = (%+v, %v), want its answer and not CodeReadOnly", perr, err)
	}

	if err := WriteProbes(conn, Probes{DeviceID: deviceA, SourceIDs: []string{testSource}}); err != nil {
		t.Fatal(err)
	}
	preply, perr, err := ReadProbesReply(conn)
	if err != nil || perr != nil || len(preply.Entries) != 1 || preply.Entries[0].Status != ProbeUnknown {
		t.Fatalf("probes = (%+v, %+v, %v), want one unknown source", preply, perr, err)
	}

	if err := WriteWorkspaces(conn, Workspaces{DeviceID: deviceA, Agent: "claude-code",
		Observations: []workspace.Observation{{Path: "/work/app", Repo: "github.com/x/app"}}}); err != nil {
		t.Fatal(err)
	}
	_, perr, err = ReadWorkspacesReply(conn)
	requireRefusal(t, "workspaces with observations", perr, err, CodeReadOnly)

	if err := WriteWorkspaces(conn, Workspaces{DeviceID: deviceA, Agent: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	if _, perr, err := ReadWorkspacesReply(conn); err != nil || perr != nil {
		t.Fatalf("workspaces without observations = (%+v, %v), want the pending list", perr, err)
	}

	if err := WriteAnnotate(conn, json.RawMessage(`{"operations":[{"op":"upsert","event_id":1,"namespace":"tags","key":"k","value":1}]}`)); err != nil {
		t.Fatal(err)
	}
	_, perr, err = ReadAnnotateReply(conn)
	requireRefusal(t, "annotate", perr, err, CodeReadOnly)

	if err := WriteQuery(conn, "SELECT count(*) FROM sessions"); err != nil {
		t.Fatal(err)
	}
	res, perr, err := ReadQueryReply(conn)
	if err != nil || perr != nil || res.RowCount != 1 {
		t.Fatalf("query after the refusals = (%+v, %+v, %v), want one row on the open connection", res, perr, err)
	}

	var sources int
	if err := readers.QueryRow(`SELECT count(*) FROM sources`).Scan(&sources); err != nil || sources != 0 {
		t.Fatalf("sources stored by a read-only hub = %d, %v; want 0", sources, err)
	}
}

func TestReadOnlyHubAnswersADeviceWithoutTheCapabilityWithCodeRejected(t *testing.T) {
	db := newTestDB(t)
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	engine := memory.New(readers, db, memory.Options{WriterID: "hub"})
	srv := startEndpoint(t, db, staticAuth{device: deviceA}, Options{Remote: engine, ReadOnly: true})
	batch := fixtureBatch(deviceA, testSource, withEnds(testRecords()))
	registration := Registration{DeviceID: deviceA, SourceID: testSource, Agent: "claude-code", Path: "/tmp/s.jsonl"}

	for _, row := range []struct {
		name    string
		offered Capabilities
	}{
		{"a device below the read-only code", CapZstdBatches | CapSourceWorkspace | CapBatchProbes},
		{"a device that sends no capability frame", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, err := net.Dial("tcp", srv.addr)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if row.offered != 0 {
				if err := WriteCapabilities(conn, row.offered); err != nil {
					t.Fatal(err)
				}
				caps, perr, err := ReadWelcome(conn)
				if err != nil || perr != nil || caps != row.offered {
					t.Fatalf("welcome = (%#x, %+v, %v), want %#x without the read-only code capability",
						uint16(caps), perr, err, uint16(row.offered))
				}
			}

			if err := WriteRegistration(conn, registration); err != nil {
				t.Fatal(err)
			}
			_, perr, err := ReadReply(conn)
			requireRefusal(t, "registration", perr, err, CodeRejected)

			if err := WriteBatch(conn, batch); err != nil {
				t.Fatal(err)
			}
			_, perr, err = ReadReply(conn)
			requireRefusal(t, "batch with records", perr, err, CodeRejected)

			if err := WriteSourceWorkspace(conn, SourceWorkspace{DeviceID: deviceA, SourceID: testSource, Path: "/work/app"}); err != nil {
				t.Fatal(err)
			}
			_, perr, err = ReadReply(conn)
			requireRefusal(t, "source workspace", perr, err, CodeRejected)

			if err := WriteWorkspaces(conn, Workspaces{DeviceID: deviceA, Agent: "claude-code",
				Observations: []workspace.Observation{{Path: "/work/app", Repo: "github.com/x/app"}}}); err != nil {
				t.Fatal(err)
			}
			_, perr, err = ReadWorkspacesReply(conn)
			requireRefusal(t, "workspaces with observations", perr, err, CodeRejected)

			if err := WriteAnnotate(conn, json.RawMessage(`{"operations":[{"op":"upsert","event_id":1,"namespace":"tags","key":"k","value":1}]}`)); err != nil {
				t.Fatal(err)
			}
			_, perr, err = ReadAnnotateReply(conn)
			requireRefusal(t, "annotate", perr, err, CodeRejected)

			if err := WriteQuery(conn, "SELECT count(*) FROM sessions"); err != nil {
				t.Fatal(err)
			}
			res, perr, err := ReadQueryReply(conn)
			if err != nil || perr != nil || res.RowCount != 1 {
				t.Fatalf("query after the refusals = (%+v, %+v, %v), want one row on the open connection", res, perr, err)
			}
		})
	}
}

func TestTheWelcomeCarriesTheReadOnlyCodeOnlyWhenItIsOffered(t *testing.T) {
	db := newTestDB(t)
	srv := startEndpoint(t, db, staticAuth{device: deviceA}, Options{})

	for _, offered := range []Capabilities{CapZstdBatches, CapZstdBatches | CapReadOnlyCode, CapReadOnlyCode} {
		conn, err := net.Dial("tcp", srv.addr)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := WriteCapabilities(conn, offered); err != nil {
			t.Fatal(err)
		}
		caps, perr, err := ReadWelcome(conn)
		conn.Close()
		if err != nil || perr != nil || caps != offered {
			t.Fatalf("welcome for an offer of %#x = (%#x, %+v, %v), want the offer back",
				uint16(offered), uint16(caps), perr, err)
		}
	}
}

func TestReadOnlyHubRemembersTheCapabilityThatADeviceOffered(t *testing.T) {
	db := newTestDB(t)
	srv := startEndpoint(t, db, staticAuth{device: deviceA}, Options{ReadOnly: true})
	registration := Registration{DeviceID: deviceA, SourceID: testSource, Agent: "claude-code", Path: "/tmp/s.jsonl"}

	conn, err := net.Dial("tcp", srv.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct {
		offered Capabilities
		want    ErrorCode
	}{
		{CapRemoteInvites, CodeRejected},
		{CapZstdBatches | CapReadOnlyCode, CodeReadOnly},
		{CapRemoteInvites, CodeReadOnly},
	} {
		if err := WriteCapabilities(conn, step.offered); err != nil {
			t.Fatal(err)
		}
		caps, perr, err := ReadWelcome(conn)
		if err != nil || perr != nil || caps&CapReadOnlyCode != step.offered&CapReadOnlyCode {
			t.Fatalf("welcome for an offer of %#x = (%#x, %+v, %v), want the read-only bit of the offer",
				uint16(step.offered), uint16(caps), perr, err)
		}
		if err := WriteRegistration(conn, registration); err != nil {
			t.Fatal(err)
		}
		_, perr, err = ReadReply(conn)
		requireRefusal(t, fmt.Sprintf("registration after an offer of %#x", uint16(step.offered)), perr, err, step.want)
	}
}

func TestRemoteSessionReportsAReadOnlyHubOnceOnOneConnection(t *testing.T) {
	sink := &remoteUsageSink{}
	observer := observertest.New()
	db := newTestDB(t)
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	engine := memory.New(readers, db, memory.Options{WriterID: "hub"})
	s := startEndpoint(t, db, &helloAuth{secret: "cred-1", device: deviceB}, Options{Remote: engine, ReadOnly: true})

	var dials atomic.Int32
	session := NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) {
			dials.Add(1)
			var d net.Dialer
			return d.DialContext(ctx, "tcp", s.addr)
		}, "cred-1",
		RemoteSessionOptions{DeviceID: deviceB, Usage: sink, Observer: observer})
	t.Cleanup(func() { session.Close() })

	_, err = session.AnnotateAs(clientContext(), "spoofed", []byte(
		`{"operations":[{"op":"upsert","event_id":1,"namespace":"usage","key":"probe","value":1}]}`))
	remoteError(t, err, CodeReadOnly, "read-only")
	records := sink.all()
	if len(records) != 1 || records[0].Tool != observe.UsageToolAnnotate || records[0].Outcome != observe.UsageOutcomeRejected {
		t.Fatalf("records = %+v, want one annotate record with the outcome rejected", records)
	}
	if got := observer.Counter("sql_requests", "annotate", "rejected"); got != 1 {
		t.Fatalf("sql_requests(annotate,rejected) = %d, want 1", got)
	}
	if got := observer.Counter("annotate_validation_failures"); got != 0 {
		t.Fatalf("annotate_validation_failures = %d, want 0: the request broke no rule", got)
	}

	res, err := session.Query(clientContext(), `SELECT count(*) FROM events`)
	if err != nil || res.RowCount != 1 {
		t.Fatalf("query after the read-only refusal = (%+v, %v), want the rows on the open connection", res, err)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("dials = %d, want 1: a read-only refusal neither retries nor drops the connection", got)
	}
}
