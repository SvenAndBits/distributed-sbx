package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBrowserRequestDoesNotForwardCredentialsThroughRedirects(t *testing.T) {
	var followed atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		followed.Store(true)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/secret", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	t.Setenv("DISTRIBUTED_ENDPOINT", server.URL)
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "vlt_private")
	err := run([]string{"https://example.com/?secret=private"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 307") || followed.Load() {
		t.Fatalf("redirect: followed=%v, err=%v", followed.Load(), err)
	}
}

func TestBrowserRequestHasABoundedDeadlineAndRedactedFailure(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		<-release
	}))
	defer server.Close()
	defer close(release)
	t.Setenv("DISTRIBUTED_ENDPOINT", server.URL)
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "vlt_secret")
	started := time.Now()
	err := run([]string{"https://example.com/?secret=private"})
	if err == nil || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), server.URL) || strings.Contains(err.Error(), "vlt_secret") {
		t.Fatalf("timeout failure was absent or disclosed data: %v", err)
	}
	// Allow one deadline's scheduling margin on loaded CI, never an unbounded call.
	if elapsed := time.Since(started); elapsed > 2*requestTimeout {
		t.Fatalf("browser request took %s, deadline is %s", elapsed, requestTimeout)
	}
}
