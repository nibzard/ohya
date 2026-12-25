package observe

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"
)

type Reading struct {
	Value  *float64 `json:"value"`
	Reason string   `json:"reason,omitempty"`
}

func Supported(value float64) Reading {
	return Reading{Value: &value}
}

func Unsupported(reason string) Reading {
	return Reading{Reason: reason}
}

func (r Reading) Validate() error {
	if r.Value == nil {
		if r.Reason == "" {
			return errors.New("observe: unsupported reading needs a reason")
		}
		return nil
	}
	if r.Reason != "" {
		return errors.New("observe: supported reading must not carry a reason")
	}
	return nil
}

type WriteError struct {
	Code  string `json:"code"`
	Count uint64 `json:"count"`
}

type Snapshot struct {
	FormatVersion int                      `json:"format_version"`
	Instance      Instance                 `json:"instance"`
	UptimeMS      int64                    `json:"uptime_ms"`
	SampledWallMS int64                    `json:"sampled_wall_ms"`
	Counters      map[string]uint64        `json:"counters"`
	Gauges        map[string]float64       `json:"gauges"`
	Durations     map[string]HistogramData `json:"durations"`
	Resources     map[string]Reading       `json:"resources"`
	WriteErrors   map[string]WriteError    `json:"write_errors,omitempty"`
	Truncated     bool                     `json:"truncated,omitempty"`
	Stopped       bool                     `json:"stopped,omitempty"`

	IngestProgress *IngestProgress `json:"ingest_progress,omitempty"`
}

type Recorder struct {
	mu        sync.Mutex
	instance  Instance
	clock     Clock
	counters  map[string]uint64
	gauges    map[string]float64
	durations map[string]*histogram
	resources map[string]Reading
	dropped   uint64

	ingestProgress *IngestProgress
}

func NewRecorder(instance Instance, clock Clock) (*Recorder, error) {
	if err := instance.Validate(); err != nil {
		return nil, err
	}
	if clock == nil {
		return nil, errors.New("observe: recorder needs a clock")
	}
	r := &Recorder{
		instance:  instance,
		clock:     clock,
		counters:  make(map[string]uint64),
		gauges:    make(map[string]float64),
		durations: make(map[string]*histogram),
		resources: make(map[string]Reading),
	}
	if slices.Contains(instance.Roles, string(RoleIngest)) {
		r.ingestProgress = &IngestProgress{}
	}
	return r, nil
}

func (r *Recorder) Instance() Instance {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.instance
}

func (r *Recorder) Add(name string, delta uint64, labelValues ...string) {
	key, ok := r.resolve(name, Counter, labelValues)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counters[key] += delta
}

func (r *Recorder) Set(name string, value float64, labelValues ...string) {
	key, ok := r.resolve(name, Gauge, labelValues)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gauges[key] = value
}

func (r *Recorder) Observe(name string, d time.Duration, labelValues ...string) {
	key, ok := r.resolve(name, Duration, labelValues)
	if !ok {
		return
	}
	if d < 0 {
		r.drop()
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.durations[key]
	if h == nil {
		h = newHistogram()
		r.durations[key] = h
	}
	h.observe(d)
}

func (r *Recorder) Resource(name string, reading Reading) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resources[name] = reading
}

func (r *Recorder) CompleteIngestPass(failed, stopped int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ingestProgress != nil {
		r.ingestProgress = &IngestProgress{
			LastCompletedAtMS: r.clock.WallMS(),
			FailedSources:     failed,
			StoppedSources:    stopped,
		}
	}
}

func (r *Recorder) Snapshot() Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	counters := maps.Clone(r.counters)
	if r.dropped > 0 {
		counters[metricsDroppedCounter] += r.dropped
	}
	durations := make(map[string]HistogramData, len(r.durations))
	for key, h := range r.durations {
		durations[key] = h.data()
	}
	var ingestProgress *IngestProgress
	if r.ingestProgress != nil {
		progress := *r.ingestProgress
		ingestProgress = &progress
	}
	return Snapshot{
		FormatVersion:  SnapshotFormatVersion,
		Instance:       r.instance,
		UptimeMS:       r.clock.Monotonic().Milliseconds(),
		SampledWallMS:  r.clock.WallMS(),
		Counters:       counters,
		Gauges:         maps.Clone(r.gauges),
		Durations:      durations,
		Resources:      maps.Clone(r.resources),
		IngestProgress: ingestProgress,
	}
}

func (r *Recorder) resolve(name string, kind MetricKind, labelValues []string) (string, bool) {
	metric, ok := catalogIndex[name]
	if !ok || metric.Kind != kind || len(labelValues) != len(metric.Labels) {
		r.drop()
		return "", false
	}
	if len(metric.Labels) == 0 {
		return name, true
	}
	values := slices.Clone(labelValues)
	for i, labelName := range metric.Labels {
		set, declared := labelSets[labelName]
		if !declared {
			r.drop()
			return "", false
		}
		if !slices.Contains(set.Values, values[i]) {
			values[i] = set.Fallback
		}
	}
	return SeriesKey(name, values...), true
}

func (r *Recorder) drop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropped++
}

func (s Snapshot) Validate() error {
	if s.FormatVersion != SnapshotFormatVersion {
		return fmt.Errorf("observe: snapshot format version %d is unsupported, want %d", s.FormatVersion, SnapshotFormatVersion)
	}
	if err := s.Instance.Validate(); err != nil {
		return err
	}
	if s.UptimeMS < 0 {
		return errors.New("observe: snapshot uptime must not be negative")
	}
	if s.SampledWallMS <= 0 {
		return errors.New("observe: snapshot needs a sample timestamp")
	}
	for name, reading := range s.Resources {
		if err := reading.Validate(); err != nil {
			return fmt.Errorf("observe: resource %s: %w", name, err)
		}
	}
	for target, failure := range s.WriteErrors {
		if err := failure.validate(target); err != nil {
			return err
		}
	}
	return nil
}
