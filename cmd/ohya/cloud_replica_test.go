package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nibzard/ohya/internal/replica"
)

func TestCloudReplicaEnrollsOnce(t *testing.T) {
	dir := t.TempDir()
	const account = "owner-test-token"
	const scoped = "ohya_rep_local_test"
	fake, origin := setupCLIFakeReplica(t, "hub-test", scoped)
	defer origin.Close()
	var calls, requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/hubs/hub-test/replica-tokens" {
			calls.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+account || r.Method != "POST" {
				w.WriteHeader(401)
				return
			}
			w.WriteHeader(201)
			io.WriteString(w, `{"hub_id":"hub-test","token_id":"rtok_1","token":"ohya_rep_local_test","seed_status":"pending"}`)
			return
		}
		if requests.Add(1) == 1 {
			http.Error(w, scoped, 500)
			return
		}
		fake.serveHTTP(w, r)
	}))
	defer server.Close()
	t.Setenv("OHYA_CLOUD_URL", server.URL)
	t.Setenv("OHYA_CLOUD_TOKEN", account)
	call := func(hub, action string) {
		t.Helper()
		var output bytes.Buffer
		err := run([]string{"cloud", "replica", "--hub", hub, "--state", dir, "--json"}, &output, &output)
		if strings.Contains(output.String(), account) || strings.Contains(output.String(), scoped) {
			t.Fatal("a credential reached output")
		}
		if action == "" {
			if err == nil {
				t.Fatal("expected failure")
			}
			return
		}
		if err != nil || !strings.Contains(output.String(), `"action":"`+action+`"`) {
			t.Fatal("wrong sync result", err)
		}
	}
	call("hub-test", "")
	t.Setenv("OHYA_CLOUD_TOKEN", "")
	call("hub-test", "seeded")
	call("hub-test", "up_to_date")
	call("other", "")
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	b, err := os.ReadFile(replica.ConfigPath(dir))
	if err != nil || bytes.Contains(b, []byte(account)) || !bytes.Contains(b, []byte(scoped)) {
		t.Fatal("wrong credential on disk")
	}
	info, err := os.Stat(replica.ConfigPath(dir))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("wrong config permissions")
	}
}
