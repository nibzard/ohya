package watch

import (
	"bytes"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	machineAgent    = "claude-code"
	machineMaxBytes = 4000
	machineMaxSteps = 200
)

var machineNames = []string{"a.jsonl", "b.jsonl", "c.jsonl", "d.jsonl"}

var sourceIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

type choices struct{ data []byte }

func (c *choices) more() bool { return len(c.data) > 0 }

func (c *choices) next() byte {
	if len(c.data) == 0 {
		return 0
	}
	b := c.data[0]
	c.data = c.data[1:]
	return b
}

func (c *choices) intn(n int) int {
	switch {
	case n <= 1:
		return 0
	case n <= 256:
		return int(c.next()) % n
	default:
		return (int(c.next())<<8 | int(c.next())) % n
	}
}

func (c *choices) bytes(minSize, maxSize int) []byte {
	out := make([]byte, minSize+c.intn(max(maxSize-minSize, 0)+1))
	for i := range out {
		out[i] = c.next()
	}
	return out
}

type modelSource struct {
	inode  uint64
	birth  int64
	cursor int64
	prefix []byte
}

type modelState struct {
	bound   map[string]string
	sources map[string]modelSource
}

func (s modelState) clone() modelState {
	return modelState{bound: maps.Clone(s.bound), sources: maps.Clone(s.sources)}
}

type pendingRead struct {
	sourceID string
	cursor   int64
	data     []byte
}

type fileStamp struct {
	inode uint64
	birth int64
	size  int64
}

type watcherMachine struct {
	t        *testing.T
	c        *choices
	dir      string
	stateDir string
	w        *Watcher
	mem      modelState
	durable  modelState
	seenIDs  map[string]bool
	reads    map[string]pendingRead
	tick     time.Time
	steps    []string
}

func newWatcherMachine(t *testing.T, data []byte) *watcherMachine {
	m := &watcherMachine{
		t:        t,
		c:        &choices{data: data},
		dir:      t.TempDir(),
		stateDir: t.TempDir(),
		mem:      modelState{bound: map[string]string{}, sources: map[string]modelSource{}},
		seenIDs:  map[string]bool{},
		reads:    map[string]pendingRead{},
		tick:     time.Unix(1_700_000_000, 0),
	}
	m.durable = m.mem.clone()
	m.w = m.open()
	return m
}

func (m *watcherMachine) open() *Watcher {
	w, err := New(m.stateDir, machineAgent, Options{})
	if err != nil {
		m.fail("open watcher: %v", err)
	}
	return w
}

func (m *watcherMachine) step(format string, args ...any) {
	m.steps = append(m.steps, fmt.Sprintf(format, args...))
}

func (m *watcherMachine) fail(format string, args ...any) {
	m.t.Helper()
	m.t.Fatalf("%s\nsteps:\n  %s", fmt.Sprintf(format, args...), strings.Join(m.steps, "\n  "))
}

func (m *watcherMachine) path(name string) string { return filepath.Join(m.dir, name) }

func (m *watcherMachine) candidates() []string {
	paths := make([]string, len(machineNames))
	for i, name := range machineNames {
		paths[i] = m.path(name)
	}
	return paths
}

func (m *watcherMachine) names(exist bool) []string {
	var names []string
	for _, name := range machineNames {
		if _, err := os.Stat(m.path(name)); (err == nil) == exist {
			names = append(names, name)
		}
	}
	return names
}

func (m *watcherMachine) pick(names []string) (string, bool) {
	if len(names) == 0 {
		return "", false
	}
	return names[m.c.intn(len(names))], true
}

func (m *watcherMachine) read(name string) []byte {
	data, err := os.ReadFile(m.path(name))
	if err != nil {
		m.fail("read %s: %v", name, err)
	}
	return data
}

func (m *watcherMachine) stamp(name string) (fileStamp, bool) {
	info, err := os.Stat(m.path(name))
	if os.IsNotExist(err) {
		return fileStamp{}, false
	}
	if err != nil {
		m.fail("stat %s: %v", name, err)
	}
	inode := info.Sys().(*syscall.Stat_t).Ino
	return fileStamp{inode: inode, birth: platformFileBirthTime(m.path(name), inode), size: info.Size()}, true
}

func (m *watcherMachine) touch(name string) {
	m.tick = m.tick.Add(time.Second)
	if err := os.Chtimes(m.path(name), m.tick, m.tick); err != nil {
		m.fail("chtimes %s: %v", name, err)
	}
}

func (m *watcherMachine) run() {
	ops := []func(){
		m.appendBytes, m.create, m.truncate, m.rewriteAndGrow, m.replace, m.remove, m.rename,
		m.poll, m.acknowledge, m.syncCycle, m.rewind, m.flush, m.crash,
	}
	for i := 0; i < machineMaxSteps && m.c.more(); i++ {
		ops[m.c.intn(len(ops))]()
		m.checkDiskMatchesDurableModel()
	}
}

func (m *watcherMachine) appendBytes() {
	name, ok := m.pick(m.names(true))
	if !ok {
		return
	}
	old := m.read(name)
	if len(old) >= machineMaxBytes {
		return
	}
	data := m.c.bytes(1, min(96, machineMaxBytes-len(old)))
	m.step("append %d bytes to %s", len(data), name)
	fh, err := os.OpenFile(m.path(name), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		m.fail("open %s: %v", name, err)
	}
	_, err = fh.Write(data)
	fh.Close()
	if err != nil {
		m.fail("append %s: %v", name, err)
	}
	m.touch(name)
}

func (m *watcherMachine) create() {
	name, ok := m.pick(m.names(false))
	if !ok {
		return
	}
	data := m.c.bytes(0, 96)
	m.step("create %s with %d bytes", name, len(data))
	if err := os.WriteFile(m.path(name), data, 0o600); err != nil {
		m.fail("create %s: %v", name, err)
	}
	m.touch(name)
}

func (m *watcherMachine) truncate() {
	name, ok := m.pick(m.names(true))
	if !ok {
		return
	}
	n := m.c.intn(len(m.read(name)) + 1)
	m.step("truncate %s to %d bytes", name, n)
	if err := os.Truncate(m.path(name), int64(n)); err != nil {
		m.fail("truncate %s: %v", name, err)
	}
	m.touch(name)
}

func (m *watcherMachine) rewriteAndGrow() {
	name, ok := m.pick(m.names(true))
	if !ok {
		return
	}
	data := m.read(name)
	if len(data) == 0 || len(data) >= machineMaxBytes {
		return
	}
	at := m.c.intn(len(data))
	patch := m.c.bytes(1, len(data)-at)
	copy(data[at:], patch)
	data = append(data, m.c.bytes(1, min(32, machineMaxBytes-len(data)))...)
	m.step("rewrite %d bytes of %s at %d and grow it to %d bytes", len(patch), name, at, len(data))
	fh, err := os.OpenFile(m.path(name), os.O_WRONLY, 0)
	if err != nil {
		m.fail("open %s: %v", name, err)
	}
	_, err = fh.WriteAt(data, 0)
	fh.Close()
	if err != nil {
		m.fail("rewrite %s: %v", name, err)
	}
	m.touch(name)
}

func (m *watcherMachine) replace() {
	name, ok := m.pick(m.names(true))
	if !ok {
		return
	}
	data := m.c.bytes(0, 96)
	m.step("replace %s with a new file of %d bytes", name, len(data))
	tmp := m.path("replacement.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		m.fail("write replacement: %v", err)
	}
	if err := os.Rename(tmp, m.path(name)); err != nil {
		m.fail("replace %s: %v", name, err)
	}
	m.touch(name)
}

func (m *watcherMachine) remove() {
	name, ok := m.pick(m.names(true))
	if !ok {
		return
	}
	m.step("delete %s", name)
	if err := os.Remove(m.path(name)); err != nil {
		m.fail("delete %s: %v", name, err)
	}
}

func (m *watcherMachine) rename() {
	from, ok := m.pick(m.names(true))
	if !ok {
		return
	}
	to := machineNames[m.c.intn(len(machineNames))]
	if to == from {
		return
	}
	m.step("rename %s to %s", from, to)
	if err := os.Rename(m.path(from), m.path(to)); err != nil {
		m.fail("rename %s to %s: %v", from, to, err)
	}
}

func (m *watcherMachine) poll() {
	m.step("poll")
	before := m.mem.clone()
	stamps := map[string]fileStamp{}
	contents := map[string][]byte{}
	for _, name := range m.names(true) {
		stamps[name], _ = m.stamp(name)
		contents[name] = m.read(name)
	}

	outcomes, err := m.w.Poll(m.candidates())
	if err != nil {
		m.fail("poll: %v", err)
	}

	byName := map[string]Outcome{}
	for _, o := range outcomes {
		name := filepath.Base(o.Path)
		if _, dup := byName[name]; dup {
			m.fail("poll reported %s twice", name)
		}
		byName[name] = o
	}
	for name := range stamps {
		if o, ok := byName[name]; !ok || o.Missing {
			m.fail("poll did not report the live file %s", name)
		}
	}

	after := modelState{bound: map[string]string{}, sources: maps.Clone(before.sources)}
	clear(m.reads)
	for name, o := range byName {
		after.bound[name] = o.SourceID
		if o.Missing {
			m.checkMissing(name, o, before, stamps)
			continue
		}
		st, data := stamps[name], contents[name]
		if o.End != st.size {
			m.fail("outcome for %s ends at %d; the file has %d bytes", name, o.End, st.size)
		}
		if o.Fresh {
			m.checkFresh(name, o, before, st)
			after.sources[o.SourceID] = modelSource{inode: st.inode, birth: st.birth}
		} else {
			m.checkContinued(name, o, before, st, data)
		}
		m.checkRead(name, o, data)
	}
	m.checkNoSpuriousReplacement(before, stamps, contents, byName)

	m.mem = after
	m.durable = after.clone()
}

func (m *watcherMachine) checkMissing(name string, o Outcome, before modelState, stamps map[string]fileStamp) {
	if _, live := stamps[name]; live {
		m.fail("poll reported the live file %s as missing", name)
	}
	src, ok := before.sources[o.SourceID]
	if !ok || before.bound[name] != o.SourceID {
		m.fail("missing outcome for %s names source %s, which the model never bound there", name, o.SourceID)
	}
	if o.Cursor != src.cursor {
		m.fail("missing outcome for %s has cursor %d; want %d", name, o.Cursor, src.cursor)
	}
}

func (m *watcherMachine) checkFresh(name string, o Outcome, before modelState, st fileStamp) {
	if o.Cursor != 0 || !sourceIDRE.MatchString(o.SourceID) || m.seenIDs[o.SourceID] {
		m.fail("fresh outcome for %s has cursor %d and source %q; want cursor 0 and a new 32-hex ID", name, o.Cursor, o.SourceID)
	}
	m.seenIDs[o.SourceID] = true
	if o.ReplacedSourceID == "" {
		return
	}
	old, ok := before.sources[o.ReplacedSourceID]
	boundHere := before.bound[name] == o.ReplacedSourceID
	movedHere := old.inode == st.inode && (old.birth == 0 || old.birth == st.birth)
	if !ok || !(boundHere || movedHere) || o.ReplacedCursor != old.cursor {
		m.fail("fresh outcome for %s replaces %s at %d; the model bound %q there", name, o.ReplacedSourceID, o.ReplacedCursor, before.bound[name])
	}
}

func (m *watcherMachine) checkContinued(name string, o Outcome, before modelState, st fileStamp, data []byte) {
	src, ok := before.sources[o.SourceID]
	if !ok {
		m.fail("outcome for %s continues unknown source %s", name, o.SourceID)
	}
	if o.Cursor != src.cursor {
		m.fail("outcome for %s continues %s at cursor %d; the model acknowledged %d", name, o.SourceID, o.Cursor, src.cursor)
	}
	if st.inode != src.inode {
		m.fail("outcome for %s continues %s on inode %d; the source was registered on inode %d", name, o.SourceID, st.inode, src.inode)
	}
	if src.birth != 0 && st.birth != src.birth {
		m.fail("outcome for %s continues %s on a file with the inode number %d and another birth time", name, o.SourceID, st.inode)
	}
	if !acknowledgedBytesHeld(data, src) {
		m.fail("outcome for %s continues %s although the acknowledged %d bytes changed", name, o.SourceID, src.cursor)
	}
	from := before.bound[name]
	if o.RenamedFrom != "" {
		from = before.bound[filepath.Base(o.RenamedFrom)]
	}
	if from != o.SourceID {
		m.fail("outcome for %s continues %s (renamed from %q); the model bound %q there", name, o.SourceID, o.RenamedFrom, before.bound[name])
	}
}

func (m *watcherMachine) checkRead(name string, o Outcome, data []byte) {
	got, err := m.w.ReadPending(o)
	if err != nil {
		m.fail("read pending %s: %v", name, err)
	}
	if want := data[o.Cursor:o.End]; !bytes.Equal(got, want) {
		m.fail("read pending %s = %q; want %q", name, got, want)
	}
	m.reads[name] = pendingRead{sourceID: o.SourceID, cursor: o.Cursor, data: got}
}

func (m *watcherMachine) checkNoSpuriousReplacement(before modelState, stamps map[string]fileStamp, contents map[string][]byte, byName map[string]Outcome) {
	for name, st := range stamps {
		sid, ok := before.bound[name]
		if !ok {
			continue
		}
		src := before.sources[sid]
		if st.inode != src.inode {
			continue
		}
		o := byName[name]
		if src.birth != 0 && st.birth != src.birth {
			if !o.Fresh || o.ReplacedSourceID != sid || o.ReplacedCursor != src.cursor {
				m.fail("%s holds a new file with the inode number of source %s, but poll reported source %s (fresh %v, reason %q); want a fresh source that replaces it at %d",
					name, sid, o.SourceID, o.Fresh, o.Reason, src.cursor)
			}
			continue
		}
		if acknowledgedBytesHeld(contents[name], src) {
			if o.Fresh || o.SourceID != sid {
				m.fail("%s still holds source %s with its acknowledged bytes, but poll reported source %s (fresh %v, reason %q)", name, sid, o.SourceID, o.Fresh, o.Reason)
			}
		}
	}
	for from, sid := range before.bound {
		if _, live := stamps[from]; live {
			continue
		}
		src := before.sources[sid]
		var targets []string
		for name, st := range stamps {
			if st.inode == src.inode {
				targets = append(targets, name)
			}
		}
		if len(targets) != 1 || inodeClaimedByOther(before, sid, src.inode) {
			continue
		}
		to := targets[0]
		_, taken := before.bound[to]
		if src.birth != 0 && stamps[to].birth != src.birth {
			if o, reported := byName[from]; !reported || !o.Missing || o.SourceID != sid {
				m.fail("%s was deleted and %s took its inode number, but poll reported %+v; want source %s missing", from, to, o, sid)
			}
			if !taken {
				if o := byName[to]; !o.Fresh || o.ReplacedSourceID != "" {
					m.fail("%s took the inode number of the deleted source %s, but poll reported source %s (fresh %v, reason %q); want a new source that replaces none",
						to, sid, o.SourceID, o.Fresh, o.Reason)
				}
			}
			continue
		}
		if taken || !acknowledgedBytesHeld(contents[to], src) {
			continue
		}
		if o := byName[to]; o.Fresh || o.SourceID != sid || filepath.Base(o.RenamedFrom) != from {
			m.fail("%s moved to the untracked path %s intact, but poll reported source %s (fresh %v, renamed from %q); want %s renamed from %s", from, to, o.SourceID, o.Fresh, o.RenamedFrom, sid, from)
		}
	}
}

func inodeClaimedByOther(s modelState, sid string, inode uint64) bool {
	for _, other := range s.bound {
		if other != sid && s.sources[other].inode == inode {
			return true
		}
	}
	return false
}

func acknowledgedBytesHeld(data []byte, src modelSource) bool {
	return int64(len(data)) >= src.cursor && bytes.Equal(data[:src.cursor], src.prefix)
}

func (m *watcherMachine) liveSource(name, sid string) (modelSource, []byte, bool) {
	src := m.mem.sources[sid]
	st, ok := m.stamp(name)
	if !ok || st.inode != src.inode || (src.birth != 0 && st.birth != src.birth) {
		return src, nil, false
	}
	data := m.read(name)
	return src, data, acknowledgedBytesHeld(data, src)
}

func (m *watcherMachine) acknowledge() {
	name, ok := m.pick(slices.Sorted(maps.Keys(m.reads)))
	if !ok {
		return
	}
	r := m.reads[name]
	n := len(r.data)
	if m.c.intn(2) == 0 {
		n = m.c.intn(len(r.data) + 1)
	}
	end := r.cursor + int64(n)
	m.step("acknowledge %s at %d", name, end)
	src, data, intact := m.liveSource(name, r.sourceID)
	err := m.w.Acknowledge(m.path(name), r.sourceID, end)
	switch {
	case end < src.cursor:
		if err == nil {
			m.fail("acknowledge %s at %d below cursor %d succeeded", name, end, src.cursor)
		}
	case end == src.cursor:
		if err != nil {
			m.fail("acknowledge %s at its own cursor %d: %v", name, end, err)
		}
	case intact && int64(len(data)) >= end:
		if err != nil {
			m.fail("acknowledge %s at %d with its prefix intact: %v", name, end, err)
		}
		src.cursor, src.prefix = end, bytes.Clone(data[:end])
		m.mem.sources[r.sourceID] = src
	default:
		if err == nil {
			m.fail("acknowledge %s at %d succeeded although the file no longer holds the acknowledged incarnation", name, end)
		}
	}
}

func (m *watcherMachine) syncCycle() {
	m.poll()
	for _, name := range slices.Sorted(maps.Keys(m.reads)) {
		r := m.reads[name]
		end := r.cursor + int64(len(r.data))
		m.step("acknowledge %s at %d", name, end)
		if err := m.w.Acknowledge(m.path(name), r.sourceID, end); err != nil {
			m.fail("acknowledge %s at %d right after its poll: %v", name, end, err)
		}
		src := m.mem.sources[r.sourceID]
		src.cursor, src.prefix = end, append(slices.Clone(src.prefix[:r.cursor]), r.data...)
		m.mem.sources[r.sourceID] = src
	}
	m.step("flush due")
	if err := m.w.FlushDue(); err != nil {
		m.fail("flush due: %v", err)
	}
	m.durable = m.mem.clone()
}

func (m *watcherMachine) rewind() {
	name, ok := m.pick(slices.Sorted(maps.Keys(m.mem.bound)))
	if !ok {
		return
	}
	sid := m.mem.bound[name]
	src, _, intact := m.liveSource(name, sid)
	to := int64(m.c.intn(int(src.cursor) + 1))
	m.step("rewind %s from %d to %d", name, src.cursor, to)
	err := m.w.Rewind(m.path(name), sid, to)
	switch {
	case src.cursor == 0 && err != nil:
		m.fail("rewind %s at cursor 0: %v", name, err)
	case src.cursor > 0 && intact != (err == nil):
		m.fail("rewind %s to %d: error %v; want success %v", name, to, err, intact)
	}
	if err == nil {
		src.cursor, src.prefix = to, src.prefix[:to]
		m.mem.sources[sid] = src
	}
}

func (m *watcherMachine) flush() {
	m.step("flush")
	if err := m.w.Flush(); err != nil {
		m.fail("flush: %v", err)
	}
	m.durable = m.mem.clone()
}

func (m *watcherMachine) crash() {
	m.step("crash and reopen")
	m.w = m.open()
	m.mem = m.durable.clone()
	clear(m.reads)
}

func (m *watcherMachine) checkDiskMatchesDurableModel() {
	snaps, err := InspectSources(m.stateDir, machineAgent)
	if err != nil {
		m.fail("inspect sources: %v", err)
	}
	got := map[string]string{}
	for _, s := range snaps {
		got[filepath.Base(s.Path)] = fmt.Sprintf("%s@%d", s.SourceID, s.CursorBytes)
	}
	want := map[string]string{}
	for name, sid := range m.durable.bound {
		want[name] = fmt.Sprintf("%s@%d", sid, m.durable.sources[sid].cursor)
	}
	if !maps.Equal(got, want) {
		m.fail("checkpoint file holds %v; the durable model holds %v", got, want)
	}
}

func FuzzWatcherStateMachine(f *testing.F) {
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 200 {
		seed := make([]byte, 8+6*i)
		for i := range seed {
			seed[i] = byte(rng.Uint32())
		}
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		newWatcherMachine(t, data).run()
	})
}
