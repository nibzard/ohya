package replica

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/nibzard/ohya/internal/cloudclient"
)

func TestCloudEnrollmentRevokesAfterSaveConflict(t *testing.T) {
	dir := t.TempDir()
	var revoked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" && r.URL.Path == "/v1/hubs/h1/replica-tokens/rtok_1" && r.Header.Get("Authorization") == "Bearer owner" {
			revoked.Store(true)
			w.WriteHeader(204)
			return
		}
		if err := os.WriteFile(ConfigPath(dir), []byte("existing"), 0600); err != nil {
			t.Error(err)
		}
		io.WriteString(w, `{"token_id":"rtok_1","hub_id":"h1","token":"ohya_rep_local"}`)
	}))
	defer srv.Close()
	client, err := cloudclient.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := ConnectCloud(t.Context(), dir, client, "h1", "owner"); err == nil || !revoked.Load() {
		t.Fatal("unrevoked grant")
	}
	if b, err := os.ReadFile(ConfigPath(dir)); err != nil || string(b) != "existing" {
		t.Fatal("overwrote the concurrent configuration")
	}
}
