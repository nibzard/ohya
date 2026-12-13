package uploader

import (
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/claudecode"
)

func TestBacklogETAStaysPositiveForAHugeBacklog(t *testing.T) {
	f := newFixture(t, Options{})
	now := time.Now()
	mib := int64(1 << 20)
	f.up.drain = &backlogDrain{
		start:   now.Add(-30 * time.Second),
		left:    1 << 62,
		total:   1 << 62,
		sent:    mib,
		samples: []drainSample{{at: now.Add(-5 * time.Second), sent: mib - 1}, {at: now, sent: mib}},
	}
	f.up.reportBacklog(now, false)

	agent := claudecode.AgentName
	eta := f.obs.Gauge("upload_backlog_eta_ms", agent)
	if eta <= 0 || eta > 1e13 {
		t.Fatalf("eta gauge = %v ms; want a positive value that fits a duration", eta)
	}
	logged := f.log.String()
	if !strings.Contains(logged, "bytes/s, about ") || !strings.Contains(logged, " left") {
		t.Fatalf("log misses the estimate:\n%s", logged)
	}
	if strings.Contains(logged, "about -") {
		t.Fatalf("the estimate is negative:\n%s", logged)
	}
}
