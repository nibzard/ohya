package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/events"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/watch"
	"github.com/nibzard/ohya/internal/workspace"
)

const maxBatchBytes int64 = 8 << 20

type agentRoot struct {
	agent    string
	flag     string
	dirs     []agentDir
	database string
	refresh  func(context.Context) int
}

type agentDir struct {
	dir      string
	optional bool
	flag     string
}

type ingestOptions struct {
	dbPath         string
	stateDir       string
	roots          []agentRoot
	excludes       excludeGlobs
	interval       time.Duration
	allowEmpty     bool
	once           bool
	maxRecordBytes int64
	jsonOut        bool
	stdout         io.Writer
	stderr         io.Writer
	observer       observe.Observer
	events         observe.EventSink
}

var errDegraded = errors.New("ingest completed with a failed or stopped source")

func (o ingestOptions) interrupted(ctx context.Context) error {
	if !o.once || ctx.Err() == nil {
		return nil
	}
	return interruptFailure(ctx.Err(), o.stderr, "run ohya ingest --once again; it resumes from the last acknowledged checkpoint")
}

func runIngest(ctx context.Context, o ingestOptions) (err error) {
	if o.observer == nil {
		o.observer = observe.Disabled
	}
	if len(o.roots) == 0 {
		return errors.New("no agent session directory to watch")
	}
	roots, err := bindOpenCode(o.roots, o.stateDir, o.excludes, o.stderr, o.allowEmpty)
	if err != nil {
		return err
	}
	o.roots = roots
	if len(o.roots) == 0 {
		return errors.New("no agent session directory to watch")
	}
	present := 0
	for _, root := range o.roots {
		if !events.Supported(root.agent) {
			return fmt.Errorf("agent %q has no parser", root.agent)
		}
		rootPresent := false
		if root.database != "" {
			_, err := os.Stat(root.database)
			rootPresent = !errors.Is(err, os.ErrNotExist)
		}
		for _, d := range root.dirs {
			_, err := os.Stat(d.dir)
			switch {
			case err == nil:
				rootPresent = true
			case !errors.Is(err, os.ErrNotExist):
				return fmt.Errorf("stat %s: %w", d.dir, err)
			case !d.optional && !o.allowEmpty:
				return classify(fmt.Errorf("%s session directory %s does not exist; pass --%s", root.agent, d.dir, d.flagOr(root.flag)),
					"missing_agent_root", "pass the named --<agent>-root flag, or create the directory")
			}
		}
		if rootPresent {
			present++
		}
	}
	if present == 0 && !o.allowEmpty {
		var flags []string
		for _, root := range o.roots {
			flags = append(flags, "--"+root.flag)
		}
		return classify(fmt.Errorf("no agent session directory exists; pass %s", strings.Join(flags, " or ")),
			"missing_agent_root", "pass or create at least one agent session directory")
	}
	if err := os.MkdirAll(filepath.Dir(o.dbPath), 0o700); err != nil {
		return fmt.Errorf("create database directory: %w", err)
	}
	if err := os.MkdirAll(o.stateDir, 0o700); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	if len(o.excludes) > 0 {
		fmt.Fprintf(o.stderr, "ohya: excluding session files matching: %s\n", strings.Join(o.excludes, ", "))
	}
	openOpts := []store.OpenOption{store.WithObserver(o.observer)}
	if !o.once {
		openOpts = append(openOpts, store.WaitForLock(reportLockWait(o.stderr)))
	}
	hub, err := store.Open(ctx, o.dbPath, openOpts...)
	if err != nil {
		if ctx.Err() != nil {
			return o.interrupted(ctx)
		}
		return classify(err, "database_open_failed", "check the --db path and its permissions; another ohya process may hold the database")
	}
	defer hub.Close()

	deviceID, err := device.LoadOrCreate(o.stateDir)
	if err != nil {
		return err
	}
	if err := hub.RecordLocalIngestDevice(ctx, deviceID); err != nil {
		if ctx.Err() != nil {
			return o.interrupted(ctx)
		}
		return err
	}
	runners := make([]*ingestor, len(o.roots))
	defer func() {
		for _, r := range runners {
			if r == nil {
				continue
			}
			if ferr := r.watcher.Flush(); ferr != nil {
				r.observer.Add("ingest_failures", 1, "checkpoint")
				r.event(observe.LevelWarn, observe.EventCheckpointFailed, "flush", nil)
				err = errors.Join(err, ferr)
			}
		}
	}()
	gaugeGroup := observe.NewGaugeGroup(o.observer)
	for i, root := range o.roots {
		agentObserver := gaugeGroup.Slot(root.agent)
		w, err := watch.New(o.stateDir, root.agent, watch.Options{CheckpointInterval: watch.DefaultCheckpointInterval, Observer: agentObserver})
		if err != nil {
			return err
		}
		runners[i] = newIngestor(hub, w, root.agent, deviceID, o.maxRecordBytes, o.excludes, o.stderr, agentObserver, o.events)
		if root.agent == antigravity.AgentName {
			runners[i].sourceWorkspace = antigravitySourceWorkspace(root.dirs[0].dir, o.stderr)
		}
	}
	var excludedByAgent map[string]int
	if len(o.excludes) > 0 {
		excludedByAgent = make(map[string]int, len(o.roots))
		for _, root := range o.roots {
			excludedByAgent[root.agent] = 0
		}
	}

	recorder, _ := o.observer.(*observe.Recorder)
	for pass := 1; ; pass++ {
		var stats passStats
		passStart := time.Now()
		cut := false
		for i, r := range runners {
			stats.failed += refreshSource(ctx, o.roots[i].agent, o.roots[i].refresh, r.observer)
			s, err := r.poll(ctx, o.roots[i].dirs, o.allowEmpty)
			if err != nil && ctx.Err() == nil {
				return err
			}
			stats.sources += s.sources
			stats.inserted += s.inserted
			stats.failed += s.failed
			stats.stopped += s.stopped
			stats.excluded += s.excluded
			stats.stops = append(stats.stops, s.stops...)
			if len(o.excludes) > 0 {
				excludedByAgent[o.roots[i].agent] = s.excluded
			}
			if err != nil {
				cut = true
				break
			}
		}
		if !cut && ctx.Err() == nil {
			o.observer.Add("ingest_passes", 1)
			if recorder != nil {
				recorder.CompleteIngestPass(stats.failed, stats.stopped)
			}
		}
		o.observer.Observe("ingest_pass_duration", time.Since(passStart))
		if cut && o.jsonOut {
			return o.interrupted(ctx)
		}
		switch {
		case o.jsonOut:
			stops := stats.stops
			if stops == nil {
				stops = []stopReport{}
			}
			excluded := excludedByAgent
			if excluded == nil {
				excluded = map[string]int{}
			}
			if err := printJSON(o.stdout, ingestSpec.name, ingestJSONData{
				Events:   stats.inserted,
				Sources:  stats.sources,
				Excluded: excluded,
				Failed:   stats.failed,
				Stopped:  stats.stopped,
				Stops:    stops,
			}); err != nil {
				return err
			}
		case o.once || pass == 1 || stats.inserted > 0:
			summary := fmt.Sprintf("ohya: imported %d events from %d sources", stats.inserted, stats.sources)
			if stats.failed > 0 || stats.stopped > 0 {
				summary += fmt.Sprintf("; %d failed, %d stopped", stats.failed, stats.stopped)
			}
			if len(o.excludes) > 0 {
				summary += fmt.Sprintf("; %d files excluded by --exclude (%s)", stats.excluded, excludedSummary(excludedByAgent))
			}
			fmt.Fprintln(o.stdout, summary)
		}
		if cut {
			return o.interrupted(ctx)
		}
		if o.once {
			if stats.failed > 0 || stats.stopped > 0 {
				return errDegraded
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(o.interval):
		}
	}
}

type ingestor struct {
	hub             *store.DB
	watcher         *watch.Watcher
	agent           string
	deviceID        string
	maxRecordBytes  int64
	excludes        excludeGlobs
	stderr          io.Writer
	observer        observe.Observer
	events          observe.EventSink
	reported        map[string]int64
	missingReported map[string]bool
	present         map[string]bool
	excludedPaths   map[string]bool
	noProgress      map[string]noProgressMark
	tails           map[string]int64
	sources         map[string]ingestSourceState
	sourceWorkspace func(sourcePath string) (string, bool)
	workspaceTried  map[string]bool
	workspaceFailed map[string]bool
	failed          map[string]string
	workspacesDue   bool
	discovery       *discoveryCache
}

type ingestSourcePhase uint8

const (
	ingestUnregistered ingestSourcePhase = iota
	ingestRegistered
	ingestPurged
)

type ingestSourceState struct {
	phase ingestSourcePhase
	path  string
}

type noProgressMark struct {
	end            int64
	cursor         int64
	modTime        time.Time
	stopped        bool
	stopOffset     int64
	recordTooLarge bool
}

func newIngestor(hub *store.DB, w *watch.Watcher, agent, deviceID string, maxRecordBytes int64, excludes excludeGlobs, stderr io.Writer, observer observe.Observer, events observe.EventSink) *ingestor {
	if observer == nil {
		observer = observe.Disabled
	}
	return &ingestor{
		hub: hub, watcher: w, agent: agent, deviceID: deviceID,
		maxRecordBytes: maxRecordBytes, excludes: excludes, stderr: stderr, observer: observer, events: events, reported: map[string]int64{},
		missingReported: map[string]bool{}, present: map[string]bool{}, noProgress: map[string]noProgressMark{}, tails: map[string]int64{},
		sources: map[string]ingestSourceState{}, workspacesDue: true,
		workspaceTried: map[string]bool{}, workspaceFailed: map[string]bool{},
		failed: map[string]string{}, discovery: newDiscoveryCache(),
	}
}

func (r *ingestor) event(level observe.Level, code observe.EventCode, outcome string, counts map[string]int64) {
	if r.events == nil {
		return
	}
	r.events.Event("ingest", level, code, outcome, counts)
}

type passStats struct {
	sources  int
	inserted int
	failed   int
	stopped  int
	excluded int
	stops    []stopReport
}

type stopReport struct {
	SourceID string `json:"source_id"`
	Path     string `json:"path"`
	Offset   int64  `json:"offset"`
	Remedy   string `json:"remedy"`
}

type ingestJSONData struct {
	Events   int            `json:"events"`
	Sources  int            `json:"sources"`
	Excluded map[string]int `json:"excluded"`
	Failed   int            `json:"failed"`
	Stopped  int            `json:"stopped"`
	Stops    []stopReport   `json:"stops"`
}

func excludedSummary(byAgent map[string]int) string {
	if len(byAgent) == 0 {
		return "no matches"
	}
	agents := make([]string, 0, len(byAgent))
	for agent := range byAgent {
		agents = append(agents, agent)
	}
	slices.Sort(agents)
	parts := make([]string, 0, len(agents))
	for _, agent := range agents {
		parts = append(parts, fmt.Sprintf("%s: %d", agent, byAgent[agent]))
	}
	return strings.Join(parts, ", ")
}

func (r *ingestor) poll(ctx context.Context, dirs []agentDir, allowEmpty bool) (passStats, error) {
	discoveryStart := time.Now()
	candidates, excluded, err := discoverAgentSessionFilesCached(r.discovery, r.agent, dirs, r.excludes, allowEmpty)
	if err != nil {
		r.observer.Add("discovery_errors", 1, "read")
		return passStats{}, err
	}
	r.excludedPaths = excludedPathSet(excluded)
	if len(r.excludes) > 0 {
		r.observer.Set("discovery_excluded", float64(len(excluded)), r.agent)
	}
	observe.RecordDiscoveryScan(r.observer, len(candidates), time.Since(discoveryStart))
	outcomes, err := r.watcher.Poll(candidates)
	if err != nil {
		return passStats{}, err
	}
	var stats passStats
	stats.excluded = len(excluded)
	pendingComplete := int64(0)
	grew := map[string]bool{}
	var missingAtStartup []string
	for _, o := range outcomes {
		if ctx.Err() != nil {
			break
		}
		if o.Missing {
			if r.reportMissing(o) {
				missingAtStartup = append(missingAtStartup, o.Path)
			}
			delete(r.tails, o.SourceID)
			delete(r.failed, o.SourceID)
			continue
		}
		if r.missingReported[o.SourceID] {
			r.observer.Add("watch_source_events", 1, "returned")
			r.event(observe.LevelInfo, observe.EventSourceReturned, "", nil)
		}
		delete(r.missingReported, o.SourceID)
		r.present[o.SourceID] = true
		stats.sources++
		if o.Fresh {
			if o.ReplacedSourceID != "" {
				delete(r.noProgress, o.ReplacedSourceID)
				delete(r.tails, o.ReplacedSourceID)
				delete(r.sources, o.ReplacedSourceID)
				delete(r.reported, o.ReplacedSourceID)
				delete(r.missingReported, o.ReplacedSourceID)
				delete(r.present, o.ReplacedSourceID)
				delete(r.workspaceTried, o.ReplacedSourceID)
				delete(r.workspaceFailed, o.ReplacedSourceID)
				delete(r.failed, o.ReplacedSourceID)
			}
			if o.Reason != "new file" {
				fmt.Fprintf(r.stderr, "ohya: %s: new source %s re-imports from byte zero: %s\n",
					o.Path, o.SourceID, o.Reason)
			}
		}
		state := r.sources[o.SourceID]
		cursor, err := r.prepareSource(ctx, o, state)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			if errors.Is(err, store.ErrSourcePurged) {
				if state.phase != ingestPurged {
					r.reportSource(o.Path, err)
					r.markPurged(o.SourceID)
				}
				continue
			}
			r.reportFailure(o, err)
			stats.failed++
			pendingComplete += o.End - o.Cursor
			continue
		}
		o.Cursor = cursor
		if o.End <= o.Cursor {
			continue
		}
		if mark, cached := r.noProgress[o.SourceID]; cached && mark.end == o.End && mark.cursor == o.Cursor && mark.modTime.Equal(o.ModTime) {
			st, err := r.hub.SourceStateForDevice(ctx, o.SourceID, r.deviceID)
			if errors.Is(err, store.ErrSourcePurged) {
				r.reportSource(o.Path, err)
				r.markPurged(o.SourceID)
				continue
			}
			if err == nil && st.Cursor == o.Cursor {
				if mark.stopped {
					stats.stopped++
					stats.stops = append(stats.stops, stopReport{
						SourceID: o.SourceID,
						Path:     o.Path,
						Offset:   mark.stopOffset,
						Remedy:   stopRemedy(mark.recordTooLarge),
					})
				}
				continue
			}
		}
		inserted, committed, stop, err := r.ingestSource(ctx, o)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			if errors.Is(err, store.ErrSourcePurged) {
				r.reportSource(o.Path, err)
				r.markPurged(o.SourceID)
				continue
			}
			r.reportFailure(o, err)
			stats.failed++
			pendingComplete += o.End - o.Cursor
			if errors.Is(err, store.ErrSourceNotRegistered) {
				delete(r.sources, o.SourceID)
			}
			continue
		}
		delete(r.failed, o.SourceID)
		mark := noProgressMark{end: o.End, cursor: committed, modTime: o.ModTime}
		if stop != nil {
			stats.stopped++
			stats.stops = append(stats.stops, stopReport{
				SourceID: o.SourceID,
				Path:     o.Path,
				Offset:   stop.Offset,
				Remedy:   stopRemedy(stop.RecordTooLarge),
			})
			mark.stopped = true
			mark.stopOffset = stop.Offset
			mark.recordTooLarge = stop.RecordTooLarge
		}
		stats.inserted += inserted
		if inserted > 0 {
			grew[o.SourceID] = true
		}
		if err := r.watcher.Acknowledge(o.Path, o.SourceID, committed); err != nil {
			r.reportFailure(o, err)
			r.observer.Add("ingest_failures", 1, "checkpoint")
			r.event(observe.LevelWarn, observe.EventCheckpointFailed, "acknowledge", nil)
			stats.failed++
			continue
		}
		if stop != nil {
			delete(r.tails, o.SourceID)
		} else {
			r.tails[o.SourceID] = o.End - committed
		}
		if committed == o.Cursor {
			r.noProgress[o.SourceID] = mark
		} else {
			delete(r.noProgress, o.SourceID)
		}
	}
	r.reportMissingAtStartup(missingAtStartup)
	var tails, stopped int64
	for _, v := range r.tails {
		tails += v
	}
	for _, mark := range r.noProgress {
		if mark.stopped {
			stopped++
		}
	}
	r.observer.Set("watch_partial_tail_bytes", float64(tails))
	r.observer.Set("watch_pending_complete_bytes", float64(pendingComplete))
	r.observer.Set("watch_sources", float64(stopped), "stopped")
	checkpointStart := time.Now()
	if err := r.watcher.FlushDue(); err != nil {
		r.observer.Observe("ingest_checkpoint_duration", time.Since(checkpointStart))
		r.observer.Add("ingest_failures", 1, "checkpoint")
		r.event(observe.LevelWarn, observe.EventCheckpointFailed, "flush", nil)
		return stats, err
	}
	r.observer.Observe("ingest_checkpoint_duration", time.Since(checkpointStart))
	if r.sourceWorkspace != nil && ctx.Err() == nil && r.fillSourceWorkspaces(ctx, grew) {
		r.workspacesDue = true
	}
	if ctx.Err() == nil && (r.workspacesDue || stats.inserted > 0) {
		r.observeWorkspaces(ctx)
	}
	return stats, ctx.Err()
}

func (r *ingestor) fillSourceWorkspaces(ctx context.Context, grew map[string]bool) bool {
	sources, err := r.hub.SourcesWithoutWorkspace(ctx, r.deviceID, r.agent)
	if err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(r.stderr, "ohya: %s: sources without a working directory, retrying next pass: %v\n", r.agent, err)
		}
		return false
	}
	set := false
	for _, s := range sources {
		if r.workspaceTried[s.ID] && !grew[s.ID] {
			continue
		}
		r.workspaceTried[s.ID] = true
		path, ok := r.sourceWorkspace(s.Path)
		if !ok {
			continue
		}
		err := r.hub.SetSourceWorkspace(ctx, r.deviceID, s.ID, path)
		switch {
		case err == nil:
			set = true
		case r.workspaceFailed[s.ID]:
		default:
			r.workspaceFailed[s.ID] = true
			r.reportSource(s.Path, fmt.Errorf("set the working directory %s: %w", path, err))
		}
	}
	return set
}

func (r *ingestor) observeWorkspaces(ctx context.Context) {
	res, err := workspace.Sync(ctx, func(ctx context.Context, observed []workspace.Observation) ([]string, error) {
		if _, err := r.hub.ObserveWorkspaces(ctx, r.deviceID, observed); err != nil {
			return nil, err
		}
		return r.hub.PendingWorkspaces(ctx, r.deviceID, r.agent, hubsync.MaxWorkspaces)
	}, workspace.Resolve)
	if n := len(res.Failures); n > 0 {
		fmt.Fprintf(r.stderr, "ohya: %d %s session directories could not be read and stay pending: %v\n", n, r.agent, res.Failures[0])
	}
	if err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(r.stderr, "ohya: observe %s workspaces, retrying next pass: %v\n", r.agent, err)
		}
		return
	}
	r.workspacesDue = false
}

func (r *ingestor) prepareSource(ctx context.Context, o watch.Outcome, state ingestSourceState) (int64, error) {
	if state.phase == ingestRegistered && state.path == o.Path {
		return o.Cursor, nil
	}
	if state.phase == ingestPurged {
		st, err := r.hub.SourceStateForDevice(ctx, o.SourceID, r.deviceID)
		switch {
		case err == nil && st.Agent == r.agent && st.Path == o.Path:
			if err := r.reconcileCursor(o.Path, o.SourceID, o.Cursor, st.Cursor); err != nil {
				return o.Cursor, err
			}
			r.sources[o.SourceID] = ingestSourceState{phase: ingestRegistered, path: o.Path}
			return st.Cursor, nil
		case err != nil && !errors.Is(err, store.ErrSourceNotRegistered):
			if ctx.Err() == nil && !errors.Is(err, store.ErrSourcePurged) {
				r.observer.Add("ingest_failures", 1, "read")
			}
			return o.Cursor, err
		}
	}
	if err := r.hub.RegisterSource(ctx, o.SourceID, r.deviceID, r.agent, o.Path); err != nil {
		if ctx.Err() == nil && !errors.Is(err, store.ErrSourcePurged) {
			r.observer.Add("ingest_failures", 1, "commit")
			r.event(observe.LevelWarn, observe.EventCommitFailed, "register", nil)
		}
		return o.Cursor, err
	}
	st, err := r.hub.SourceStateForDevice(ctx, o.SourceID, r.deviceID)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, store.ErrSourcePurged) {
			r.observer.Add("ingest_failures", 1, "read")
		}
		return o.Cursor, err
	}
	if err := r.reconcileCursor(o.Path, o.SourceID, o.Cursor, st.Cursor); err != nil {
		return o.Cursor, err
	}
	r.sources[o.SourceID] = ingestSourceState{phase: ingestRegistered, path: o.Path}
	return st.Cursor, nil
}

func (r *ingestor) markPurged(id string) {
	r.sources[id] = ingestSourceState{phase: ingestPurged}
	delete(r.tails, id)
	delete(r.noProgress, id)
	delete(r.reported, id)
	delete(r.failed, id)
}

func (r *ingestor) reconcileCursor(path, id string, checkpoint, hub int64) error {
	var err error
	switch {
	case hub < checkpoint:
		err = r.watcher.Rewind(path, id, hub)
	case hub > checkpoint:
		err = r.watcher.Acknowledge(path, id, hub)
	default:
		return nil
	}
	if err != nil {
		r.observer.Add("ingest_failures", 1, "checkpoint")
		r.event(observe.LevelWarn, observe.EventCheckpointFailed, "reconcile", nil)
		return err
	}
	delete(r.noProgress, id)
	delete(r.reported, id)
	return nil
}

func (r *ingestor) ingestSource(ctx context.Context, o watch.Outcome) (int, int64, *events.StopError, error) {
	inserted := 0
	checkpoint := o.Cursor
	readEnd := min(o.End, o.Cursor+maxBatchBytes)
	for o.Cursor < o.End {
		st, err := r.hub.SourceStateForDevice(ctx, o.SourceID, r.deviceID)
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, store.ErrSourcePurged) {
				r.observer.Add("ingest_failures", 1, "read")
			}
			return inserted, o.Cursor, nil, err
		}
		if st.Cursor != o.Cursor {
			if err := r.reconcileCursor(o.Path, o.SourceID, checkpoint, st.Cursor); err != nil {
				return inserted, o.Cursor, nil, err
			}
			checkpoint = st.Cursor
			o.Cursor = st.Cursor
			readEnd = min(o.End, o.Cursor+maxBatchBytes)
			continue
		}
		opts := events.Options{SourceScope: o.SourceID, SourcePath: o.Path, FirstNative: st.FirstNativeID, MaxRecordBytes: r.maxRecordBytes}
		chunk := o
		chunk.End = readEnd
		data, err := r.watcher.ReadPending(chunk)
		if err != nil {
			r.observer.Add("ingest_failures", 1, "read")
			return inserted, o.Cursor, nil, err
		}
		parseStart := time.Now()
		res, perr := events.Parse(r.agent, data, chunk.Cursor, opts)
		parseElapsed := time.Since(parseStart)
		r.observer.Add("parse_bytes", uint64(len(data)))
		r.observer.Observe("ingest_parse_duration", parseElapsed)
		r.observer.Observe("parse_duration", parseElapsed, r.agent)
		var stop *events.StopError
		stopped := errors.As(perr, &stop)
		attempted := uint64(len(res.Events))
		if stopped {
			attempted++
		}
		r.observer.Add("parse_records", attempted, "attempted")
		r.observer.Add("parse_records", uint64(len(res.Events)), "normalized")
		if stopped {
			r.observer.Add("parse_records", 1, "stopped")
			stopCode := "invalid"
			if stop.RecordTooLarge {
				r.observer.Add("parse_stops", 1, "oversize")
				stopCode = "oversize"
			} else {
				r.observer.Add("parse_stops", 1, "invalid")
			}
			r.event(observe.LevelWarn, observe.EventSourceStopped, stopCode, nil)
		}
		if len(res.Events) > 0 {
			r.observer.Add("ingest_batches", 1, "attempted")
			result, err := r.hub.Ingest(ctx, store.Batch{
				SourceID: o.SourceID,
				DeviceID: r.deviceID,
				Events:   res.Events,
			})
			if err != nil {
				switch {
				case ctx.Err() != nil:
				case errors.Is(err, store.ErrBatchRejected), errors.Is(err, store.ErrSourcePurged):
					r.observer.Add("ingest_batches", 1, "rejected")
				default:
					r.observer.Add("ingest_batches", 1, "rolled_back")
					r.event(observe.LevelWarn, observe.EventCommitFailed, "ingest", nil)
				}
				return inserted, o.Cursor, nil, err
			}
			r.observer.Add("ingest_batches", 1, "committed")
			r.observer.Add("ingest_events", uint64(result.Inserted), "inserted")
			r.observer.Add("ingest_events", uint64(result.Duplicates), "duplicate")
			r.observer.Add("ingest_bytes", uint64(result.Cursor-o.Cursor))
			inserted += result.Inserted
			o.Cursor = result.Cursor
			readEnd = min(o.End, o.Cursor+maxBatchBytes)
		}
		if stopped {
			r.reportStop(o, stop)
			return inserted, o.Cursor, stop, nil
		}
		if perr != nil {
			return inserted, o.Cursor, nil, perr
		}
		if len(res.Events) == 0 {
			if chunk.End >= o.End {
				return inserted, o.Cursor, nil, nil
			}
			readEnd = min(o.End, readEnd+maxBatchBytes)
		}
	}
	return inserted, o.Cursor, nil, nil
}

func (r *ingestor) reportSource(path string, err error) {
	fmt.Fprintf(r.stderr, "ohya: %s: %v\n", path, err)
}

func (r *ingestor) reportFailure(o watch.Outcome, err error) {
	if r.failed[o.SourceID] == err.Error() {
		return
	}
	r.failed[o.SourceID] = err.Error()
	r.reportSource(o.Path, err)
}

func (r *ingestor) reportMissing(o watch.Outcome) (missingAtStartup bool) {
	if r.missingReported[o.SourceID] {
		return false
	}
	r.missingReported[o.SourceID] = true
	if r.excludedPaths[o.Path] {
		fmt.Fprintf(r.stderr,
			"ohya: %s: source %s now matches --exclude and stops being captured going forward; the acknowledged checkpoint is kept and stored sessions stay on the hub (ohya purge removes them)\n",
			o.Path, o.SourceID)
		return false
	}
	r.event(observe.LevelWarn, observe.EventSourceMissing, "", nil)
	if !r.present[o.SourceID] {
		return true
	}
	fmt.Fprintf(r.stderr,
		"ohya: %s: source %s disappeared; the acknowledged checkpoint is kept and ingestion resumes if the file returns\n",
		o.Path, o.SourceID)
	return false
}

func (r *ingestor) reportMissingAtStartup(paths []string) {
	switch len(paths) {
	case 0:
	case 1:
		fmt.Fprintf(r.stderr, "ohya: %s: source with a saved checkpoint was already missing at startup; the acknowledged checkpoint is kept and ingestion resumes if the file returns\n", paths[0])
	default:
		fmt.Fprintf(r.stderr, "ohya: %d sources with saved checkpoints were already missing at startup (first: %s); the acknowledged checkpoints are kept and ingestion resumes if a file returns\n",
			len(paths), slices.Min(paths))
	}
}

func (r *ingestor) reportStop(o watch.Outcome, stop *events.StopError) {
	if off, ok := r.reported[o.SourceID]; ok && off == stop.Offset {
		return
	}
	r.reported[o.SourceID] = stop.Offset
	remedy := "; remedy: repair the record at this offset in the source file; ohya never skips bytes"
	if stop.RecordTooLarge {
		remedy = "; remedy: rerun with --max-record-bytes above the record to ingest past this offset"
	}
	fmt.Fprintf(r.stderr, "ohya: %s: %v%s (docs/adr/0004-stopped-source-recovery.md)\n", o.Path, stop, remedy)
}

func stopRemedy(recordTooLarge bool) string {
	if recordTooLarge {
		return "increase_max_record_bytes"
	}
	return "repair_source_file"
}
