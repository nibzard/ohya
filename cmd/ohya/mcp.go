package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/mcpserver"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/replica"
	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/transport/address"
)

var mcpSpec = commandSpec{
	name:      "ohya mcp",
	synopsis:  "serve the sql and annotate MCP tools on stdio",
	usageLine: "ohya mcp [flags]",
	description: "Serves the read-only sql(query) and bounded annotate(operations) MCP tools to any MCP client over stdio. " +
		"Without --remote the tools run against the local hub database; with --remote they run on the joined hub through the authenticated sync connection, and the hub derives the annotation writer from the device identity. " +
		"Register the command with the client, for example args [\"mcp\"] for Claude Code.",
	examples: []string{"ohya mcp", "ohya mcp --remote", "ohya mcp --replica", "ohya mcp --slim-schema=false"},
}

func runMcpCommand(args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	c := newCommandFlags(mcpSpec)
	db := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"),
		"existing hub database `path` (ignored with --remote)")
	state := c.fs.String("state", "",
		"state `directory` for the device identity; defaults to the database directory, with --remote to the join state directory")
	remote := c.fs.Bool("remote", false,
		"serve the tools from the joined hub over the tailcat transport instead of a local database")
	useReplica := c.fs.Bool("replica", false,
		"serve sql queries from the local read-only replica and route annotate writes to the joined primary hub")
	observeFlag := c.fs.String("observe", "on",
		"publish local snapshots and metrics under the state directory's observe/ tree: on or off")
	slimSchema := c.fs.Bool("slim-schema", true,
		"serve a concise schema-and-invariants sql tool description and expose core recall recipes at ohya://guides/recipes (pass --slim-schema=false for inline recipes)")
	maxBytes := c.fs.Int("max-bytes", mcpserver.DefaultMaxOutputBytes,
		"maximum row JSON bytes returned per sql call")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() > 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	if *maxBytes <= 0 {
		return c.usageErrorf("--max-bytes must be positive")
	}
	if *remote && *useReplica {
		return c.usageErrorf("--remote and --replica cannot be combined")
	}
	observeOn, err := parseObserveFlag(*observeFlag)
	if err != nil {
		return c.usageErrorf("%s", err.Error())
	}
	stateDir := *state
	if *useReplica {
		replicaDir := defaultReplicaDir(home, stateDir)
		joinDir := filepath.Join(home, ".ohya", "join")
		if stateDir != "" {
			altJoin := filepath.Join(filepath.Dir(replicaDir), "join")
			if _, err := os.Stat(filepath.Join(altJoin, "credential.json")); err == nil {
				joinDir = altJoin
			}
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return cleanStop(ctx, runMcpReplica(ctx, replicaDir, joinDir, observeOn, *slimSchema, *maxBytes))
	}
	if *remote {
		if stateDir == "" {
			stateDir = filepath.Join(home, ".ohya", "join")
		}
	} else if stateDir == "" {
		stateDir = filepath.Dir(*db)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *remote {
		return cleanStop(ctx, runMcpRemote(ctx, stateDir, observeOn, *slimSchema, *maxBytes))
	}
	return cleanStop(ctx, runMcp(ctx, *db, stateDir, observeOn, *slimSchema, *maxBytes))
}

func cleanStop(ctx context.Context, err error) error {
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		return nil
	}
	return err
}

func runMcp(ctx context.Context, dbPath, stateDir string, observeOn, slimSchema bool, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = mcpserver.DefaultMaxOutputBytes
	}
	if _, err := os.Stat(dbPath); errors.Is(err, fs.ErrNotExist) {
		return missingHubDatabase(dbPath)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	telem := startTelemetry(stateDir, observeOn, sqliteSampleFiles(dbPath), observe.RoleMCP)
	defer telem.close()
	deviceID, err := device.LoadOrCreate(stateDir)
	if err != nil {
		return err
	}
	engineOptions := memory.Options{
		WriterID:       deviceID,
		MaxOutputBytes: maxBytes,
		Usage:          telem.usageSink(),
		Observer:       telem.observer(),
		Events:         telem.eventsSink(),
		ObserveDir:     filepath.Join(stateDir, "observe"),
	}
	opening := mcpserver.OpenInBackground(ctx, engineOptions, func(ctx context.Context) (mcpserver.Backend, func(), error) {
		return openMcpEngine(ctx, dbPath, engineOptions)
	})
	serverCtx, stopServer := context.WithCancel(ctx)
	defer stopServer()
	go func() {
		if err := opening.Wait(); err != nil && ctx.Err() == nil {
			stopServer()
		}
	}()
	runErr := mcpserver.Run(serverCtx, mcpserver.New(opening, memory.Options{WriterID: deviceID, MaxOutputBytes: maxBytes}, slimSchema))
	openErr := opening.Close()
	if openErr != nil && !errors.Is(openErr, context.Canceled) {
		return openErr
	}
	return runErr
}

func openMcpEngine(ctx context.Context, dbPath string, o memory.Options) (mcpserver.Backend, func(), error) {
	hub, err := store.Open(ctx, dbPath, store.WaitForLock(reportLockWait(os.Stderr)))
	if err != nil {
		return nil, nil, err
	}
	readers, err := hub.Reader()
	if err != nil {
		hub.Close()
		return nil, nil, err
	}
	return memory.New(readers, hub, o), func() { readers.Close(); hub.Close() }, nil
}

func remoteMCPSessionOptions(cred device.Credential, telem *telemetry) hubsync.RemoteSessionOptions {
	return hubsync.RemoteSessionOptions{
		DeviceID: cred.DeviceID,
		Usage:    telem.usageSink(),
		Observer: telem.observer(),
	}
}

func runMcpRemote(ctx context.Context, stateDir string, observeOn, slimSchema bool, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = mcpserver.DefaultMaxOutputBytes
	}
	cred, err := device.LoadCredential(stateDir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("this state directory holds no pairing credential; run ohya join first")
	}
	if err != nil {
		return err
	}
	hubAddr, err := device.LoadHubAddress(stateDir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("this state directory holds no hub address; run ohya join with an ohya1 code once to save it")
	}
	if err != nil {
		return err
	}
	telem := startTelemetry(stateDir, observeOn, nil, observe.RoleMCP)
	defer telem.close()
	node := address.NewDevice(address.DeviceOptions{})
	session := hubsync.NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) { return node.Dial(ctx, hubAddr) },
		cred.Secret, remoteMCPSessionOptions(cred, telem))
	defer session.Close()
	backend := newRemoteFallbackBackend(session, stateDir, memory.Options{MaxOutputBytes: maxBytes, Usage: telem.usageSink(), Observer: telem.observer()})
	defer backend.close()
	server := mcpserver.New(backend, memory.Options{WriterID: cred.DeviceID, MaxOutputBytes: maxBytes}, slimSchema)
	err = mcpserver.Run(ctx, server)
	drainCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	_ = node.Drain(drainCtx)
	cancel()
	if cerr := node.Close(); err == nil {
		err = cerr
	}
	return err
}

const replicaFallbackHint = "the primary hub is unreachable; these rows come from the local replica and can be old; see replica_age_seconds"

type remoteFallbackBackend struct {
	primary    mcpserver.Backend
	joinDir    string
	replicaDir string
	options    memory.Options

	mu           sync.Mutex
	replica      *replicaMCPBackend
	closeReplica func()
}

func newRemoteFallbackBackend(primary mcpserver.Backend, joinDir string, opts memory.Options) *remoteFallbackBackend {
	return &remoteFallbackBackend{primary: primary, joinDir: joinDir, replicaDir: replicaDirOfJoinState(joinDir), options: opts}
}

func (b *remoteFallbackBackend) Query(ctx context.Context, query string) (memory.Result, error) {
	res, err := b.primary.Query(ctx, query)
	if err == nil {
		bindReplicaToJoinedHub(ctx, b.primary, b.joinDir, b.replicaDir)
		return res, nil
	}
	if !hubUnreachable(err) || !hasLocalReplica(b.replicaDir) {
		return res, err
	}
	if !replicaOfJoinedHub(b.joinDir, b.replicaDir) {
		return res, fmt.Errorf("%w; %s", err, unboundReplicaHint)
	}
	rep, rerr := b.replicaBackend()
	if rerr != nil {
		return res, err
	}
	rres, rerr := rep.Query(ctx, query)
	if rerr != nil {
		return rres, rerr
	}
	if rres.Hint == "" {
		rres.Hint = replicaFallbackHint
	} else {
		rres.Hint = replicaFallbackHint + "; " + rres.Hint
	}
	return rres, nil
}

func (b *remoteFallbackBackend) replicaBackend() (*replicaMCPBackend, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.replica != nil {
		return b.replica, nil
	}
	rep, closeRep, err := openReplicaReadBackend(b.replicaDir, b.options)
	if err != nil {
		return nil, err
	}
	b.replica, b.closeReplica = rep, closeRep
	return rep, nil
}

func (b *remoteFallbackBackend) AnnotateAs(ctx context.Context, writerID string, raw json.RawMessage) (store.AnnotateResult, error) {
	return b.primary.AnnotateAs(ctx, writerID, raw)
}

func (b *remoteFallbackBackend) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closeReplica != nil {
		b.closeReplica()
	}
}

type replicaReader struct {
	engine    recallBackend
	database  *sql.DB
	published replica.DBFileID
	queries   int
	retired   bool
}

func (r *replicaReader) closeIfIdle() {
	if r.retired && r.queries == 0 {
		_ = r.database.Close()
	}
}

type replicaMCPBackend struct {
	replicaDir string
	options    memory.Options

	mu     sync.Mutex
	reader *replicaReader

	writerID string
	remote   annotateBackend
	closeRem func()
}

func openReplicaMCPBackend(replicaDir, joinDir string, dialOverride func(hubAddr string) func(context.Context) (net.Conn, error), opts memory.Options) (*replicaMCPBackend, func(), error) {
	writerID := "replica-readonly"
	sessionOptions := hubsync.RemoteSessionOptions{Usage: opts.Usage, Observer: opts.Observer}
	if cred, cerr := device.LoadCredential(joinDir); cerr == nil && cred.DeviceID != "" {
		writerID = cred.DeviceID
		sessionOptions.DeviceID = cred.DeviceID
	}
	opts.WriterID = writerID
	b, closeReader, err := openReplicaReadBackend(replicaDir, opts)
	if err != nil {
		return nil, nil, err
	}
	b.writerID = writerID

	var rem annotateBackend
	var closeRem func()
	if r, cr, rerr := openRemoteAnnotateBackend(joinDir, dialOverride, sessionOptions); rerr == nil {
		rem = r
		closeRem = cr
	}
	b.remote, b.closeRem = rem, closeRem

	closeAll := func() {
		if b.closeRem != nil {
			b.closeRem()
		}
		closeReader()
	}
	return b, closeAll, nil
}

func openReplicaReadBackend(replicaDir string, opts memory.Options) (*replicaMCPBackend, func(), error) {
	b := &replicaMCPBackend{replicaDir: replicaDir, options: opts, writerID: opts.WriterID}
	if err := b.reopen(); err != nil {
		return nil, nil, err
	}
	closeReader := func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		_ = b.reader.database.Close()
	}
	return b, closeReader, nil
}

func (b *replicaMCPBackend) reopen() error {
	published, err := replica.StatDBFile(b.replicaDir)
	if err != nil {
		return err
	}
	database, err := replica.OpenReader(b.replicaDir)
	if err != nil {
		return err
	}
	if old := b.reader; old != nil {
		old.retired = true
		old.closeIfIdle()
	}
	b.reader = &replicaReader{engine: memory.New(database, nil, b.options), database: database, published: published}
	return nil
}

func (b *replicaMCPBackend) readerForThePublishedFile() (*replicaReader, error) {
	published, err := replica.StatDBFile(b.replicaDir)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if published != b.reader.published {
		if err := b.reopen(); err != nil {
			return nil, err
		}
	}
	b.reader.queries++
	return b.reader, nil
}

func (b *replicaMCPBackend) releaseReader(r *replicaReader) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r.queries--
	r.closeIfIdle()
}

func (b *replicaMCPBackend) Query(ctx context.Context, query string) (memory.Result, error) {
	st, stateErr := replica.LoadState(b.replicaDir)
	reader, err := b.readerForThePublishedFile()
	if err != nil {
		return memory.Result{}, err
	}
	defer b.releaseReader(reader)
	res, err := reader.engine.Query(ctx, query)
	if err != nil {
		return res, err
	}
	res.Source = "replica"
	if stateErr == nil {
		age := replica.AgeSeconds(st, time.Now())
		res.ReplicaAgeSeconds = &age
	}
	return res, nil
}

func (b *replicaMCPBackend) AnnotateAs(ctx context.Context, writerID string, raw json.RawMessage) (store.AnnotateResult, error) {
	if b.remote == nil {
		return store.AnnotateResult{}, errors.New("local replica is read-only; pair with the primary hub via ohya join to annotate")
	}
	if writerID == "" {
		writerID = b.writerID
	}
	res, err := b.remote.AnnotateAs(ctx, writerID, raw)
	if err != nil {
		return store.AnnotateResult{}, fmt.Errorf("primary hub unreachable for annotate while serving from local replica: %w", err)
	}
	return res, nil
}

func runMcpReplica(ctx context.Context, replicaDir, joinDir string, observeOn, slimSchema bool, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = mcpserver.DefaultMaxOutputBytes
	}
	telem := startTelemetry(replicaDir, observeOn, nil, observe.RoleMCP)
	defer telem.close()
	opts := memory.Options{
		MaxOutputBytes: maxBytes,
		Usage:          telem.usageSink(),
		Observer:       telem.observer(),
		Events:         telem.eventsSink(),
	}
	backend, closeBackend, err := openReplicaMCPBackend(replicaDir, joinDir, nil, opts)
	if err != nil {
		return err
	}
	defer closeBackend()
	server := mcpserver.New(backend, memory.Options{WriterID: backend.writerID, MaxOutputBytes: maxBytes}, slimSchema)
	return mcpserver.Run(ctx, server)
}
