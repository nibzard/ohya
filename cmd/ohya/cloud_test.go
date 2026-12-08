package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/cloudclient"
)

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
	if !strings.Contains(out.String(), "estimate") {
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
