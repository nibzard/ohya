package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/registry"
	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/transport/address"
	"tailscale.com/tailcfg"
)

var serveSpec = commandSpec{
	name:      "ohya serve",
	synopsis:  "run the hub for devices: transport, sync, remote tools",
	usageLine: "ohya serve [flags]",
	description: "Runs the hub side of device sync until the process receives SIGINT or SIGTERM. " +
		"SIGINT or SIGTERM exits 0 whenever it arrives — during startup, while the relay listener or the database opens, or while serving. " +
		"The hub identity — node key, pre-shared key, relay region — is created on the first start and saved owner-only under tailcat-hub/ in the state directory, so its address never changes across restarts. " +
		"The sync endpoint listens on port 9027 inside the Tailcat network stack and opens no port on the host; devices reach it through a DERP relay and a direct path when one exists. " +
		"Devices join with ohya join and one code from ohya devices invite.",
	examples: []string{"ohya serve", "ohya serve --db /srv/ohya/hub.db --state /srv/ohya"},
}

type serveFlagSet struct {
	c              *commandFlagSet
	db             *string
	state          *string
	observe        *string
	maxConns       *positiveInt
	maxDBBytes     *int64
	readOnly       *bool
	autoPack       *bool
	hubID          *string
	generation     *uint64
	derpRegionFile *string
}

func newServeFlagSet(home string) *serveFlagSet {
	c := newCommandFlags(serveSpec)
	s := &serveFlagSet{c: c}
	s.db = c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"),
		"hub database `path`")
	s.state = c.fs.String("state", "",
		"state `directory` for the device identity, registry, and Tailcat hub identity; defaults to the database directory")
	s.observe = c.fs.String("observe", "on",
		"publish local snapshots and metrics under the state directory's observe/ tree: on or off")
	s.maxConns = newPositiveIntFlag(c.fs, "max-conns", hubsync.DefaultMaxConns,
		"`connections` the hub serves at once; a device above the limit gets a busy error")
	s.maxDBBytes = c.fs.Int64("max-db-bytes", 0,
		"maximum database `bytes` (0 = unlimited); mutations fail with quota-exceeded once reached")
	s.autoPack = c.fs.Bool("auto-pack", os.Getenv("OHYA_AUTO_PACK") == "1", "enable background compression on a packed hub (OHYA_AUTO_PACK=1)")
	s.readOnly = c.fs.Bool("read-only", false,
		"refuse all upload and annotation mutations while continuing to serve read-only queries")
	s.hubID = c.fs.String("hub-id", "",
		"logical hub `id` reported in remote diagnostics")
	s.generation = c.fs.Uint64("generation", 0,
		"monotone hub `generation` reported in remote diagnostics")
	s.derpRegionFile = c.fs.String("derp-region-file", "",
		"JSON `path` describing a custom Tailcat DERP region")
	return s
}

type positiveInt struct {
	value int
}

func newPositiveIntFlag(fs *flag.FlagSet, name string, value int, usage string) *positiveInt {
	n := &positiveInt{value: value}
	fs.Var(n, name, usage)
	return n
}

func (n *positiveInt) String() string {
	return strconv.Itoa(n.value)
}

func (n *positiveInt) Set(text string) error {
	value, err := strconv.Atoi(text)
	if err != nil {
		return err
	}
	if value <= 0 {
		return fmt.Errorf("%d is not a positive number", value)
	}
	n.value = value
	return nil
}

func runServeCommand(args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	s := newServeFlagSet(home)
	if err := s.c.parse(args, stdout); err != nil {
		return err
	}
	if s.c.fs.NArg() > 0 {
		return s.c.usageErrorf("unexpected argument %q", s.c.fs.Arg(0))
	}
	observeOn, err := parseObserveFlag(*s.observe)
	if err != nil {
		return s.c.usageErrorf("%s", err.Error())
	}
	if *s.maxDBBytes < 0 {
		return s.c.usageErrorf("--max-db-bytes must be non-negative")
	}
	var region *tailcfg.DERPRegion
	if *s.derpRegionFile != "" {
		raw, err := os.ReadFile(*s.derpRegionFile)
		if err != nil {
			return fmt.Errorf("read --derp-region-file: %w", err)
		}
		region = &tailcfg.DERPRegion{}
		if err := json.Unmarshal(raw, region); err != nil {
			return fmt.Errorf("decode --derp-region-file: %w", err)
		}
	}
	stateDir := *s.state
	if stateDir == "" {
		stateDir = filepath.Dir(*s.db)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runServe(ctx, serveOptions{
		dbPath:     *s.db,
		stateDir:   stateDir,
		stdout:     stdout,
		observe:    observeOn,
		maxConns:   s.maxConns.value,
		maxDBBytes: *s.maxDBBytes,
		readOnly:   *s.readOnly,
		autoPack:   *s.autoPack,
		hubID:      *s.hubID,
		generation: *s.generation,
		region:     region,
	})
}

type serveOptions struct {
	dbPath     string
	stateDir   string
	stdout     io.Writer
	observe    bool
	maxConns   int
	maxDBBytes int64
	readOnly   bool
	autoPack   bool
	hubID      string
	generation uint64

	region *tailcfg.DERPRegion
}

func runServe(ctx context.Context, o serveOptions) error {
	if err := os.MkdirAll(filepath.Dir(o.dbPath), 0o700); err != nil {
		return fmt.Errorf("create database directory: %w", err)
	}
	if err := os.MkdirAll(o.stateDir, 0o700); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	node, err := address.NewHub(address.HubOptions{
		StateDir: o.stateDir,
		Region:   o.region,
	})
	if err != nil {
		return err
	}
	ln, err := node.Listen(ctx)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil
		}
		return err
	}

	telem := startTelemetry(o.stateDir, o.observe, sqliteSampleFiles(o.dbPath), observe.RoleServe)
	defer telem.close()
	hub, err := store.Open(ctx, o.dbPath, store.WithObserver(telem.observer()), store.WaitForLock(reportLockWait(o.stdout)))
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil
		}
		return err
	}
	defer hub.Close()
	deviceID, err := device.LoadOrCreate(o.stateDir)
	if err != nil {
		return err
	}
	reg, err := registry.Open(filepath.Join(o.stateDir, registry.FileName))
	if err != nil {
		return err
	}
	defer reg.Close()

	readers, err := hub.Reader()
	if err != nil {
		return err
	}
	defer readers.Close()
	engine := memory.New(readers, hub, memory.Options{WriterID: deviceID, Usage: telem.usageSink(), Observer: telem.observer(), Events: telem.eventsSink(), ObserveDir: filepath.Join(o.stateDir, "observe")})
	auth := newPathRecorder(&registry.Authenticator{
		DB:       reg,
		Reserved: reservedDeviceIDs(hub, deviceID),
	}, node, reg, func(format string, args ...any) {
		fmt.Fprintf(o.stdout, "ohya: "+format+"\n", args...)
	})
	var invHandler hubsync.InvitationHandler
	if !o.readOnly {
		invHandler = hubInvitations{reg: reg, hubAddr: node.Addr()}.handle
	}
	endpoint, err := hubsync.NewEndpoint(hub, auth, hubsync.Options{
		Remote:     engine,
		Invitation: invHandler,
		Diagnostics: hubDiagnosticsProvider{
			db:         hub,
			dbPath:     o.dbPath,
			deviceID:   deviceID,
			telem:      telem,
			maxConns:   o.maxConns,
			maxDBBytes: o.maxDBBytes,
			readOnly:   o.readOnly,
			hubID:      o.hubID,
			generation: o.generation,
		},
		Observer:   telem.observer(),
		MaxConns:   o.maxConns,
		DBPath:     o.dbPath,
		MaxDBBytes: o.maxDBBytes,
		ReadOnly:   o.readOnly,
	})
	if err != nil {
		return err
	}

	region := node.Region()
	fmt.Fprintf(o.stdout, "ohya: serving devices on the tailcat transport (relay region %d %s, node key %s)\n",
		region.RegionID, region.RegionCode, node.PublicKey())
	fmt.Fprintf(o.stdout, "ohya: invite a device: ohya devices invite --state %s\n", o.stateDir)

	if !o.readOnly && o.autoPack && hub.ArchiveEnabled() {
		packCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			hub.MaintainArchive(packCtx, func(n int, err error) {
				if err != nil {
					fmt.Fprintf(o.stdout, "ohya: automatic packing paused: %v\n", err)
				} else if n > 0 {
					fmt.Fprintf(o.stdout, "ohya: packed %d events\n", n)
				}
			})
		}()
		defer func() {
			cancel()
			<-done
		}()
	}
	err = endpoint.Serve(ctx, ln)
	_ = ln.Close()
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = node.Drain(drainCtx)
	drainCancel()
	if cerr := node.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		fmt.Fprintf(o.stdout, "ohya: stopped serving devices\n")
	}
	return err
}

func reservedDeviceIDs(hub *store.DB, hubDeviceID string) registry.DeviceReservedFunc {
	return func(ctx context.Context, deviceID string) (bool, error) {
		if deviceID == hubDeviceID {
			return true, nil
		}
		return hub.DeviceIDKnown(ctx, deviceID)
	}
}

type hubDiagnosticsProvider struct {
	db         *store.DB
	dbPath     string
	deviceID   string
	telem      *telemetry
	maxConns   int
	maxDBBytes int64
	readOnly   bool
	hubID      string
	generation uint64
}

const maxDiagnosticsLocalIngestDevices = 4096

func (p hubDiagnosticsProvider) connectionLimit() int {
	if p.maxConns > 0 {
		return p.maxConns
	}
	return hubsync.DefaultMaxConns
}

func (p hubDiagnosticsProvider) RemoteStatus(ctx context.Context) (hubsync.RemoteStatus, error) {
	ingestDevices, err := p.db.LocalIngestDevices(ctx, maxDiagnosticsLocalIngestDevices)
	if err != nil {
		return hubsync.RemoteStatus{}, err
	}
	nowMS := time.Now().UnixMilli()
	id := statusCLIIdentity()
	out := hubsync.RemoteStatus{
		FormatVersion: hubsync.DiagnosticsFormatVersion,
		HubID:         p.hubID,
		Generation:    p.generation,
		ReadOnly:      p.readOnly,
		Hub: hubsync.RemoteIdentity{
			DeviceID:             p.deviceID,
			LocalIngestDeviceIDs: ingestDevices,
			Version:              id.Version,
			Revision:             id.Revision,
			Dirty:                id.Dirty,
			Go:                   id.Go,
			OS:                   id.OS,
			Arch:                 id.Arch,
			Schema:               id.Schema,
			Parsers:              id.Parsers,
		},
		GeneratedWallMS: nowMS,
		Roles:           []string{string(observe.RoleServe)},
		Limits: hubsync.RemoteLimits{
			MaxConns:       p.connectionLimit(),
			MaxBatchBytes:  hubsync.MaxBatchBytes,
			MaxRecordBytes: hubsync.MaxRecordBytes,
			QueryTimeoutMS: memory.DefaultDeadline.Milliseconds(),
			QueryMaxRows:   memory.DefaultMaxRows,
			QueryMaxBytes:  memory.DefaultMaxOutputBytes,
			QuotaBytes:     p.maxDBBytes,
		},
	}
	if p.telem != nil && p.telem.recorder != nil {
		snap := p.telem.recorder.Snapshot()
		uptime := snap.UptimeMS
		sampled := snap.SampledWallMS
		out.UptimeMS = &uptime
		out.SampledWallMS = &sampled
		if len(snap.Instance.Roles) > 0 {
			out.Roles = append([]string(nil), snap.Instance.Roles...)
		}
		if len(snap.Resources) > 0 {
			out.Resources = snap.Resources
		}
		files := map[string]int64{}
		for label, value := range snap.Gauges {
			if after, ok := cutPrefix(label, "sqlite_file_bytes{file="); ok {
				files[trimSuffix(after, "}")] = int64(value)
			}
		}
		if len(files) > 0 {
			out.StorageFiles = files
			out.StorageObservedWallMS = sampled
		}
	}
	if len(out.StorageFiles) == 0 && p.dbPath != "" {
		files := map[string]int64{}
		for label, suffix := range map[string]string{"db": "", "wal": "-wal", "shm": "-shm"} {
			if info, err := os.Stat(p.dbPath + suffix); err == nil && info.Mode().IsRegular() {
				files[label] = info.Size()
			}
		}
		if len(files) > 0 {
			out.StorageFiles = files
			out.StorageObservedWallMS = nowMS
		}
	}
	return out, nil
}

func cutPrefix(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):], true
	}
	return s, false
}

func trimSuffix(s, suffix string) string {
	if len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix {
		return s[:len(s)-len(suffix)]
	}
	return s
}
