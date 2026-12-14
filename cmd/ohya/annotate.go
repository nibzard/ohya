package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/transport/address"
)

var annotateSpec = commandSpec{
	name:      "ohya annotate",
	synopsis:  "atomically upsert or delete JSON annotations on stored events",
	usageLine: "ohya annotate <json | -> [flags]",
	description: "Atomically applies a batch of annotation operations in event_annotations through the annotate MCP tool's engine without modifying original transcripts, and prints the applied and unchanged counts or one JSON object with --json (docs/adr/0005). " +
		"Pass one JSON object matching {\"operations\":[...]} as the positional argument, or - to read it from stdin (bounded to 1 MiB). " +
		"Without --remote the command writes to the local hub database using the local device identity as writer_id; with --remote it applies the batch on the joined hub through the saved pairing credential, and the hub derives writer_id from the authenticated device. " +
		"All annotate tool safeguards apply unchanged: caller-supplied writer_id and unknown JSON fields are rejected, at most 100 operations per batch, at most 64 KiB per value, and ADR 0019 content policy checks.",
	args: "<json | ->  JSON object {\"operations\":[...]}, or - to read it from stdin",
	examples: []string{
		`ohya annotate '{"operations":[{"op":"upsert","event_id":42,"namespace":"tags","key":"garbage","value":{"reason":"aborted start"}}]}'`,
		`ohya annotate --json '{"operations":[{"op":"delete","event_id":42,"namespace":"tags","key":"needs-review"}]}'`,
		`ohya annotate --remote --json - < batch.json`,
	},
}

type annotateTarget struct {
	remote        bool
	dbPath        string
	localStateDir string
	joinStateDir  string
}

type annotateBackend interface {
	AnnotateAs(ctx context.Context, writerID string, raw json.RawMessage) (store.AnnotateResult, error)
}

type annotateBackendOpener func(ctx context.Context, target annotateTarget) (annotateBackend, string, func(), error)

func runAnnotateCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return runAnnotateWithOpener(args, stdin, stdout, stderr, openAnnotateBackend)
}

func runAnnotateWithOpener(args []string, stdin io.Reader, stdout, stderr io.Writer, opener annotateBackendOpener) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	c := newCommandFlags(annotateSpec)
	db := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"),
		"hub database `path` (ignored with --remote)")
	state := c.fs.String("state", "",
		"state `directory`: the join state with --remote, otherwise the setup state root and local device identity directory; defaults to the database directory, or ~/.ohya/join with --remote")
	remote := c.fs.Bool("remote", false,
		"apply annotations on the joined hub through the tailcat transport instead of a local database")
	asJSON := c.fs.Bool("json", false, "print one JSON object instead of text (docs/adr/0005)")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 1 {
		return c.usageErrorf("annotate needs exactly one JSON request argument (or - for stdin)")
	}
	raw, err := readAnnotateRequest(c.fs.Arg(0), stdin)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, annotateSpec.name, err)
	}
	recallTarget, err := resolveRecallTarget(home, *state, *db, *remote, dbFlagExplicit(c))
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, annotateSpec.name, err)
	}
	localStateDir := *state
	if localStateDir == "" {
		localStateDir = filepath.Dir(recallTarget.dbPath)
	}
	target := annotateTarget{
		remote:        recallTarget.remote,
		dbPath:        recallTarget.dbPath,
		localStateDir: localStateDir,
		joinStateDir:  recallTarget.stateDir,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	backend, writerID, closeBackend, err := opener(ctx, target)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, annotateSpec.name, err)
	}
	defer closeBackend()
	res, err := annotateApply(ctx, backend, writerID, raw)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, annotateSpec.name, err)
	}
	if *asJSON {
		return printJSON(stdout, annotateSpec.name, res)
	}
	printAnnotateResult(stdout, res)
	return nil
}

func readAnnotateRequest(arg string, stdin io.Reader) (json.RawMessage, error) {
	var raw []byte
	if arg == "-" {
		var err error
		raw, err = io.ReadAll(io.LimitReader(stdin, memory.DefaultMaxAnnotateRequestBytes+1))
		if err != nil {
			return nil, classify(fmt.Errorf("read annotate request from stdin: %w", err), "annotate_read_failed", "")
		}
	} else {
		raw = []byte(arg)
	}
	if len(raw) == 0 {
		return nil, classify(
			fmt.Errorf("%w: missing arguments", memory.ErrAnnotateRejected),
			"annotate_rejected",
			`pass one JSON object matching {"operations":[...]}`,
		)
	}
	if len(raw) > memory.DefaultMaxAnnotateRequestBytes {
		return nil, classify(
			fmt.Errorf("%w: request holds %d bytes, above the %d byte limit",
				memory.ErrAnnotateRejected, len(raw), memory.DefaultMaxAnnotateRequestBytes),
			"annotate_too_large",
			"keep the annotate request to at most 1 MiB",
		)
	}
	return json.RawMessage(raw), nil
}

func openAnnotateBackend(ctx context.Context, target annotateTarget) (annotateBackend, string, func(), error) {
	if target.remote {
		backend, closeBackend, err := openRemoteAnnotateBackend(target.joinStateDir, nil, hubsync.RemoteSessionOptions{})
		return backend, "", closeBackend, err
	}
	if _, err := os.Stat(target.dbPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, "", nil, missingHubDatabase(target.dbPath)
		}
		return nil, "", nil, classify(
			fmt.Errorf("stat %s: %w", target.dbPath, err),
			"database_open_failed",
			"check the --db path and its permissions",
		)
	}
	hub, err := store.Open(ctx, target.dbPath)
	if err != nil {
		return nil, "", nil, classify(
			fmt.Errorf("open %s: %w; check the --db path and its permissions; another ohya process may hold the database", target.dbPath, err),
			"database_open_failed",
			"check the --db path and its permissions; another ohya process may hold the database",
		)
	}
	deviceID, err := device.LoadOrCreate(target.localStateDir)
	if err != nil {
		hub.Close()
		return nil, "", nil, err
	}
	engine := memory.New(nil, hub, memory.Options{WriterID: deviceID})
	return engine, deviceID, func() { hub.Close() }, nil
}

func openRemoteAnnotateBackend(stateDir string, dialOverride func(hubAddr string) func(context.Context) (net.Conn, error), opts hubsync.RemoteSessionOptions) (annotateBackend, func(), error) {
	cred, err := device.LoadCredential(stateDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, classify(
			fmt.Errorf("this state directory holds no pairing credential; run ohya join first"),
			"not_paired",
			"run ohya join with a one-time code from the hub first",
		)
	}
	if err != nil {
		return nil, nil, err
	}
	hubAddr, err := device.LoadHubAddress(stateDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, classify(
			fmt.Errorf("this state directory holds no hub address; run ohya join with an ohya1 code once to save it"),
			"not_paired",
			"run ohya join with an ohya1 code once to save the hub address",
		)
	}
	if err != nil {
		return nil, nil, err
	}
	if dialOverride != nil {
		session := hubsync.NewRemoteSession(dialOverride(hubAddr), cred.Secret, opts)
		return session, func() { session.Close() }, nil
	}
	node := address.NewDevice(address.DeviceOptions{})
	dial := func(ctx context.Context) (net.Conn, error) {
		conn, err := node.Dial(ctx, hubAddr)
		if err != nil {
			return nil, fmt.Errorf("reach the hub: %w; check that ohya serve runs on the hub and this device can reach a relay (outbound HTTPS, TCP 443)", err)
		}
		return conn, nil
	}
	session := hubsync.NewRemoteSession(dial, cred.Secret, opts)
	closeBackend := func() {
		session.Close()
		drainCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = node.Drain(drainCtx)
		cancel()
		_ = node.Close()
	}
	return session, closeBackend, nil
}

func annotateApply(ctx context.Context, backend annotateBackend, writerID string, raw json.RawMessage) (store.AnnotateResult, error) {
	res, err := backend.AnnotateAs(ctx, writerID, raw)
	if err == nil {
		return res, nil
	}
	var perr *hubsync.Error
	switch {
	case isVersionMismatch(err):
		return res, versionMismatchFailure(err)
	case errors.Is(err, hubsync.ErrRemoteUnauthorized):
		return res, classify(
			fmt.Errorf("the hub refused this device's credential: %w; the device identity was revoked, or the state directory belongs to a different hub", err),
			"unauthorized",
			"the device identity was revoked, or this state directory belongs to a different hub",
		)
	case errors.Is(err, memory.ErrAnnotateRejected), errors.Is(err, store.ErrAnnotationRejected):
		return res, classify(err, "annotate_rejected", "")
	case errors.Is(err, hubsync.ErrTransport):
		return res, classify(
			fmt.Errorf("the device got no answer from the hub: %w", err),
			"annotate_unreachable",
			"the hub may or may not have stored the request; annotate is idempotent, so retry it",
		)
	case errors.Is(err, memory.ErrDeadline):
		return res, classify(err, "annotate_deadline", "")
	case errors.Is(err, memory.ErrBusy):
		return res, classify(err, "server_busy", "retry once an active request finishes")
	case errors.Is(err, hubsync.ErrTooLarge):
		return res, classify(err, "annotate_too_large", "keep the annotate request to at most 1 MiB")
	case errors.As(err, &perr):
		switch perr.Code {
		case hubsync.CodeBusy:
			return res, classify(err, "server_busy", "retry once an active request finishes or a connection to the hub closes")
		case hubsync.CodeTooLarge:
			return res, classify(err, "annotate_too_large", "keep the annotate request to at most 1 MiB")
		case hubsync.CodeRejected:
			return res, classify(err, "annotate_rejected", "")
		case hubsync.CodeReadOnly:
			return res, classify(err, "annotate_rejected", "the hub is in read-only mode; retry when the hub accepts writes again")
		}
	}
	return res, classify(fmt.Errorf("annotate failed: %w", err), "annotate_failed", "")
}

func printAnnotateResult(w io.Writer, res store.AnnotateResult) {
	fmt.Fprintf(w, "applied %d, unchanged %d\n", res.Applied, res.Unchanged)
}
