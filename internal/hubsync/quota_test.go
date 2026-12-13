package hubsync

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/store"
)

func TestCodeQuotaExceededAndReadOnlyEndpoint(t *testing.T) {
	if got := CodeQuotaExceeded.String(); got != "quota-exceeded" {
		t.Fatalf("CodeQuotaExceeded.String() = %q, want quota-exceeded", got)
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
		Remote:     engine,
		DBPath:     dbPath,
		MaxDBBytes: 1,
	})
	defer srv.stop()

	conn, err := net.Dial("tcp", srv.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	reg := Registration{DeviceID: deviceA, SourceID: testSource, Agent: "claude-code", Path: "/tmp/s.jsonl"}
	if err := WriteRegistration(conn, reg); err != nil {
		t.Fatal(err)
	}
	if _, perr, err := ReadReply(conn); err != nil || perr != nil {
		t.Fatalf("registration = %v, %v", perr, err)
	}

	recs := withEnds(testRecords())
	batch := fixtureBatch(deviceA, testSource, recs)
	if err := WriteBatch(conn, batch); err != nil {
		t.Fatal(err)
	}
	_, perr, err := ReadReply(conn)
	if err != nil || perr == nil || perr.Code != CodeQuotaExceeded {
		t.Fatalf("quota batch reply = (%+v, %v), want CodeQuotaExceeded", perr, err)
	}

	if err := WriteQuery(conn, "SELECT count(*) FROM events"); err != nil {
		t.Fatal(err)
	}
	res, perr, err := ReadQueryReply(conn)
	if err != nil || perr != nil || res.RowCount != 1 {
		t.Fatalf("query after quota rejection failed: res=%+v perr=%+v err=%v", res, perr, err)
	}

	if err := WriteAnnotate(conn, json.RawMessage(`{"operations":[{"event_id":1,"namespace":"tags","key":"k","value_json":"true"}]}`)); err != nil {
		t.Fatal(err)
	}
	_, perr, err = ReadAnnotateReply(conn)
	if err != nil || perr == nil || perr.Code != CodeQuotaExceeded {
		t.Fatalf("quota annotate reply = (%+v, %v), want CodeQuotaExceeded", perr, err)
	}

	roDir := t.TempDir()
	roPath := filepath.Join(roDir, "hub.db")
	roDB, err := store.Open(context.Background(), roPath)
	if err != nil {
		t.Fatal(err)
	}
	defer roDB.Close()
	roReaders, err := roDB.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer roReaders.Close()
	roEngine := memory.New(roReaders, roDB, memory.Options{WriterID: deviceA})

	roSrv := startEndpoint(t, roDB, staticAuth{device: deviceA}, Options{
		Remote:   roEngine,
		DBPath:   roPath,
		ReadOnly: true,
	})
	defer roSrv.stop()

	roConn, err := net.Dial("tcp", roSrv.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer roConn.Close()

	if err := WriteRegistration(roConn, reg); err != nil {
		t.Fatal(err)
	}
	_, perr, err = ReadReply(roConn)
	if err != nil || perr == nil || perr.Code != CodeRejected {
		t.Fatalf("registration without a capability frame on a read-only hub = (%+v, %v), want CodeRejected", perr, err)
	}
	if err := WriteQuery(roConn, "SELECT count(*) FROM sessions"); err != nil {
		t.Fatal(err)
	}
	res, perr, err = ReadQueryReply(roConn)
	if err != nil || perr != nil || res.RowCount != 1 {
		t.Fatalf("readonly query failed: res=%+v perr=%+v err=%v", res, perr, err)
	}
	_ = bytes.Buffer{}
}
