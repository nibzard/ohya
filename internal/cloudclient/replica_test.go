package cloudclient

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReplicaTokenRefusesRedirectAndInvalidResponses(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/v1/hubs/redirect/replica-tokens":
			http.Redirect(w, r, "/other", 307)
		case "/v1/hubs/wrong/replica-tokens":
			io.WriteString(w, `{"token_id":"rtok_1","token":"scoped","hub_id":"another"}`)
		case "/v1/hubs/repeat/replica-tokens":
			io.WriteString(w, `{"token_id":"rtok_1","token":"account-secret","hub_id":"repeat"}`)
		case "/v1/hubs/reject/replica-tokens":
			http.Error(w, "account-secret", 403)
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	c, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, hub := range []string{"redirect", "wrong", "repeat", "reject", "../other", "a/b", "a?b"} {
		if _, err := c.MintReplicaToken(t.Context(), hub, "account-secret"); err == nil || strings.Contains(err.Error(), "account-secret") {
			t.Fatal("invalid grant accepted or credential in error")
		}
	}
	if calls.Load() != 4 {
		t.Fatal(calls.Load())
	}
}
