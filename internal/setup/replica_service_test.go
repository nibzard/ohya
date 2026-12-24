package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func replicaServiceOptions(t *testing.T) Options {
	t.Helper()
	o := engineOptions(t)
	o.NoService = false
	o.RunService = func(context.Context, []string) error { return nil }
	o.LoadedService = func(context.Context, []string) error { return errors.New("not loaded") }
	o.ReplicaServiceArgs = []string{"replica", "sync", "--state", filepath.Join(o.Clients.State, "replica"), "--every", "5m0s"}
	return o
}

func resultOf(results []Result, component string) (Result, bool) {
	for _, r := range results {
		if r.Component == component {
			return r, true
		}
	}
	return Result{}, false
}

func TestReplicaServicePlans(t *testing.T) {
	want := map[string]string{"linux": "ohya-replica.service", "darwin": "com.nibzard.ohya.replica.plist"}
	for platform, name := range want {
		s, err := ReplicaService.Plan(platform, "/home/a", "/home/a/.ohya", "/home/a/ohya", []string{"replica", "sync", "--every", "5m0s"})
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(s.Path) != name || !strings.Contains(string(s.Content), "--every") {
			t.Fatalf("%s replica service = %s:\n%s", platform, s.Path, s.Content)
		}
		for _, other := range []func(string, string, string, string, []string) (Service, error){MemoryService.Plan, HubService.Plan} {
			o, err := other(platform, "/home/a", "/home/a/.ohya", "/home/a/ohya", nil)
			if err != nil {
				t.Fatal(err)
			}
			if o.Path == s.Path {
				t.Fatalf("the replica service collides with %s", o.Path)
			}
		}
	}
}

func TestReplicaServiceConfigureIsIdempotent(t *testing.T) {
	o := replicaServiceOptions(t)
	for i := 0; i < 2; i++ {
		report, err := Run(context.Background(), o)
		if err != nil || !report.Complete() {
			t.Fatalf("setup run %d = %+v %v", i, report, err)
		}
		r, ok := resultOf(report.Results, "replica-service")
		if !ok || r.Status != "running" || r.Changed != (i == 0) {
			t.Fatalf("replica service on run %d = %+v (found %v)", i, r, ok)
		}
	}
	results, err := Inspect(context.Background(), o.Clients.State, func(context.Context, []string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := resultOf(results, "replica-service"); !ok || r.Status != "ready" {
		t.Fatalf("inspected replica service = %+v (found %v)", r, ok)
	}
}

func TestReplicaServiceDryRunPlansWithoutState(t *testing.T) {
	o := replicaServiceOptions(t)
	o.DryRun = true
	report, err := Run(context.Background(), o)
	if err != nil || !report.Complete() {
		t.Fatalf("dry run = %+v %v", report, err)
	}
	if r, ok := resultOf(report.Results, "replica-service"); !ok || r.Status != "planned" {
		t.Fatalf("planned replica service = %+v (found %v)", r, ok)
	}
	if _, err := os.Stat(o.Clients.State); !os.IsNotExist(err) {
		t.Fatalf("dry run created state: %v", err)
	}
}

func TestRemoveStopsTheReplicaServiceAndKeepsTheReplica(t *testing.T) {
	o := replicaServiceOptions(t)
	if _, err := Run(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	replicaDB := filepath.Join(o.Clients.State, "replica", "replica.db")
	if err := os.MkdirAll(filepath.Dir(replicaDB), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replicaDB, []byte("rows"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stopped bool
	report, err := Remove(context.Background(), o.Clients.State, func(_ context.Context, args []string) error {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "ohya-replica.service") && strings.Contains(joined, "disable") {
			stopped = true
		}
		return nil
	})
	if err != nil || !report.Complete() {
		t.Fatalf("remove = %+v %v", report, err)
	}
	if r, ok := resultOf(report.Results, "replica-service"); !ok || r.Status != "removed" || !r.Changed || !stopped {
		t.Fatalf("replica service removal = %+v (found %v, stopped %v)", r, ok, stopped)
	}
	if _, err := os.Stat(filepath.Join(o.Clients.State, "setup", "replica-service.json")); !os.IsNotExist(err) {
		t.Fatal("the replica service receipt survived the removal")
	}
	if _, err := os.Stat(replicaDB); err != nil {
		t.Fatalf("the removal deleted replica.db: %v", err)
	}
}

func TestRemoveKeepsAnEditedReplicaService(t *testing.T) {
	o := replicaServiceOptions(t)
	if _, err := Run(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	plan, err := ReplicaService.Plan("linux", o.Clients.Home, o.Clients.State, o.Clients.Binary, o.ReplicaServiceArgs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plan.Path, append(plan.Content, []byte("# edited\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Remove(context.Background(), o.Clients.State, func(context.Context, []string) error { return nil }); err == nil || !strings.Contains(err.Error(), "has been edited") {
		t.Fatalf("remove of an edited replica service = %v; want the refusal", err)
	}
}

func TestReplicaServiceReportsItsOwnWork(t *testing.T) {
	o := replicaServiceOptions(t)
	report, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := resultOf(report.Results, "replica-service")
	if !ok || r.Status != "running" || !strings.Contains(r.Detail, "ohya replica status") {
		t.Fatalf("replica service result = %+v (found %v); want a detail about the replica", r, ok)
	}
	plan, err := ReplicaService.Plan("linux", o.Clients.Home, o.Clients.State, o.Clients.Binary, o.ReplicaServiceArgs)
	if err != nil {
		t.Fatal(err)
	}
	if got := serviceName(plan.Check); got != "replica service" {
		t.Fatalf("the errors of the replica unit name the %q, want the replica service", got)
	}
}
