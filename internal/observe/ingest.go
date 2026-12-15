package observe

type IngestState string

const (
	IngestFresh   IngestState = "fresh"
	IngestStale   IngestState = "stale"
	IngestStopped IngestState = "stopped"
	IngestUnknown IngestState = "unknown"
)

type Ingest struct {
	State      IngestState `json:"state"`
	AgeSeconds *int64      `json:"age_seconds,omitempty"`
}

const (
	ProcessRunning = "running"
	ProcessDead    = "dead"
	ProcessStopped = "stopped"
	ProcessUnknown = "unknown"
)

type Liveness struct {
	AgeMS   int64
	Fresh   bool
	Stopped bool
	Probe   string
}

func (s Snapshot) Liveness(nowMS int64, probe func(int) string) Liveness {
	l := Liveness{AgeMS: max(nowMS-s.SampledWallMS, 0), Stopped: s.Stopped}
	l.Fresh = l.AgeMS <= SnapshotStaleAge.Milliseconds()
	if !l.Stopped {
		l.Probe = probe(s.Instance.PID)
	}
	return l
}

func ReadIngest(dir string, clock Clock, probe func(int) string) *Ingest {
	views, _, err := DiscoverInstances(dir)
	if err != nil {
		return nil
	}
	var newest *Snapshot
	for i := range views {
		snapshot := views[i].Snapshot
		if snapshot == nil || !views[i].HasRole(string(RoleIngest)) {
			continue
		}
		if newest == nil || snapshot.SampledWallMS > newest.SampledWallMS {
			newest = snapshot
		}
	}
	if newest == nil {
		return &Ingest{State: IngestUnknown}
	}
	l := newest.Liveness(clock.WallMS(), probe)
	state := IngestFresh
	switch {
	case l.Stopped || l.Probe == ProcessDead:
		state = IngestStopped
	case !l.Fresh:
		state = IngestStale
	}
	age := l.AgeMS / 1000
	return &Ingest{State: state, AgeSeconds: &age}
}
