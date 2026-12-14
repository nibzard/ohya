package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/cloudclient"
)

const cloudEndpointRule = "https is required, and http is accepted for a loopback IP address only"

func foldedHelp(t *testing.T, out string) string {
	t.Helper()
	return strings.Join(strings.Fields(out), " ")
}

func TestCloudCLIHelpAndEstimate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/plans":
			_ = json.NewEncoder(w).Encode(cloudclient.PlansResponse{
				Region: "eu-central",
				Plans: map[string]cloudclient.PlanInfo{
					"standard_monthly": {ID: "standard_monthly", PriceCents: 500, Currency: "USD", QuotaBytes: 30_000_000_000, TaxInclusive: true},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	if err := runCloudCommand([]string{"--help"}, &out, &out); err != nil {
		t.Fatalf("cloud --help: %v", err)
	}
	if help := foldedHelp(t, out.String()); !strings.Contains(help, "estimate inspect local history size") {
		t.Fatalf("help missing estimate:\n%s", out.String())
	}

	out.Reset()
	if err := runCloudCommand([]string{"estimate", "--endpoint", srv.URL, "--db", t.TempDir() + "/missing.db", "--json"}, &out, &out); err != nil {
		t.Fatalf("cloud estimate: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), `"fits_quota":true`) {
		t.Fatalf("unexpected estimate JSON: %s", out.String())
	}
}

func TestCloudHelpListsMigrateAndTheEndpointRule(t *testing.T) {
	var out bytes.Buffer
	if err := runCloudCommand([]string{"--help"}, &out, &out); err != nil {
		t.Fatalf("cloud --help: %v", err)
	}
	if help := foldedHelp(t, out.String()); !strings.Contains(help, "migrate move a self-hosted hub into Ohya Cloud") {
		t.Fatalf("the help of ohya cloud omits migrate:\n%s", out.String())
	}

	for _, command := range []string{"estimate", "enroll", "poll", "status", "export", "migrate"} {
		out.Reset()
		if err := runCloudCommand([]string{command, "--help"}, &out, &out); !errors.Is(err, errHelp) {
			t.Fatalf("cloud %s --help: %v", command, err)
		}
		if help := foldedHelp(t, out.String()); !strings.Contains(help, "--endpoint url Ohya Cloud base url (or OHYA_CLOUD_URL): "+cloudEndpointRule) {
			t.Fatalf("the help of --endpoint of cloud %s does not state the rule of the scheme:\n%s", command, out.String())
		}
	}
}

func TestCloudEstimatePrintsTheTaxDisclosureOfThePlan(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/plans":
			_ = json.NewEncoder(w).Encode(cloudclient.PlansResponse{
				Region: "eu-central",
				Plans: map[string]cloudclient.PlanInfo{
					"gross_monthly":  {ID: "gross_monthly", PriceCents: 400, Currency: "USD", QuotaBytes: 30_000_000_000, TaxInclusive: false},
					"net_monthly":    {ID: "net_monthly", PriceCents: 500, Currency: "USD", QuotaBytes: 30_000_000_000, TaxInclusive: true},
					"silent_monthly": {ID: "silent_monthly", PriceCents: 450, Currency: "USD", QuotaBytes: 30_000_000_000},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		plan string
		want string
	}{
		{"gross_monthly", "price=400 USD quota="},
		{"silent_monthly", "price=450 USD quota="},
		{"net_monthly", "price=500 USD (tax inclusive) quota="},
	} {
		var out bytes.Buffer
		args := []string{"cloud", "estimate", "--plan", tc.plan, "--endpoint", srv.URL, "--db", t.TempDir() + "/missing.db"}
		if code := cliMain(args, &out, &out); code != 0 {
			t.Fatalf("cloud estimate --plan %s exited with %d: %s", tc.plan, code, out.String())
		}
		if !strings.Contains(out.String(), tc.want) {
			t.Fatalf("cloud estimate --plan %s printed %q; want it to hold %q", tc.plan, out.String(), tc.want)
		}
		if strings.Contains(out.String(), "tax inclusive) quota=") != (tc.plan == "net_monthly") {
			t.Fatalf("cloud estimate --plan %s printed %q; the tax text must follow tax_inclusive of the plan", tc.plan, out.String())
		}
	}
}

func TestCloudRejectsAStrayArgument(t *testing.T) {
	t.Setenv("OHYA_CLOUD_TOKEN", "tok-1")
	t.Setenv("OHYA_CLOUD_URL", "")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"estimate", []string{"cloud", "estimate", "stray"}},
		{"enroll", []string{"cloud", "enroll", "--account", "acct-1", "stray"}},
		{"poll", []string{"cloud", "poll", "--id", "enr-1", "stray"}},
		{"status", []string{"cloud", "status", "--hub", "hub-1", "stray"}},
		{"export", []string{"cloud", "export", "--hub", "hub-1", "--out", t.TempDir(), "stray"}},
		{"migrate", []string{"cloud", "migrate", "--hub", "hub-1", "stray"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := cliMain(tc.args, &stdout, &stderr)
			if code != 2 || stdout.Len() > 0 {
				t.Fatalf("%v exited with %d and stdout %q; want 2 and no output", tc.args, code, stdout.String())
			}
			if !strings.Contains(stderr.String(), `unexpected argument "stray"`) {
				t.Fatalf("%v printed %q; want the unexpected-argument message", tc.args, stderr.String())
			}
		})
	}
}
