//go:build (darwin || linux) && claude_native_refresh_proof

package oauthgrant

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

// These tests exercise only owned native-protocol directory locks and loopback
// HTTP, not a Claude account. They do not substitute a provider in the live proof.
func TestProviderLeaseContextCancelsRealHTTP(t *testing.T) {
	lease, err := acquireClaudeRefreshLock(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// This test deliberately removes one owned lock. All other cleanup
		// errors remain failures; the untouched second lock must be released.
		if err := lease.close(); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("compromised lease cleanup returned unexpected error: %v", err)
		}
		if _, err := os.Lstat(lease.dirs[1].path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("uncompromised owned second lock was not released")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	exchangeCtx, stopWatching := providerLeaseContext(ctx, lease)
	defer stopWatching()
	started, cancelled := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		close(started)
		<-request.Context().Done()
		close(cancelled)
	}))
	defer server.Close()
	request, err := http.NewRequestWithContext(exchangeCtx, http.MethodPost, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		response, err := server.Client().Do(request)
		if response != nil {
			if closeErr := response.Body.Close(); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
		}
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("loopback request did not start")
	}
	// Real filesystem ownership loss closes the actual lease's irreversible
	// signal; no test-created compromise channel or timing sleep is involved.
	if err := os.Remove(lease.dirs[0].path); err != nil {
		t.Fatal(err)
	}
	if err := lease.check(); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("actual lease did not detect removed owned lock")
	}
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("HTTP request was not cancelled by actual lease compromise: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("compromised lease did not cancel HTTP before the outer deadline")
	}
	select {
	case <-cancelled:
	case <-ctx.Done():
		t.Fatal("loopback server did not observe HTTP cancellation")
	}
}

func TestProviderLeaseContextStopsBeforeCommit(t *testing.T) {
	lease, err := acquireClaudeRefreshLock(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lease.close(); err != nil {
			t.Fatal(err)
		}
	})
	exchangeCtx, stopWatching := providerLeaseContext(t.Context(), lease)
	stopWatching() // Joins the watcher before a caller can begin native commit.
	if !errors.Is(exchangeCtx.Err(), context.Canceled) {
		t.Fatal("stopped HTTP exchange context is still usable")
	}
	if err := lease.check(); err != nil {
		t.Fatal("stopping the HTTP watcher changed native lease ownership")
	}
}

func TestProviderLeaseContextCancelsOnLeaseRelease(t *testing.T) {
	lease, err := acquireClaudeRefreshLock(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	exchangeCtx, stopWatching := providerLeaseContext(ctx, lease)
	defer stopWatching()
	if err := lease.close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exchangeCtx.Done():
		if !errors.Is(exchangeCtx.Err(), context.Canceled) {
			t.Fatal("released native lease did not cancel exchange")
		}
	case <-ctx.Done():
		t.Fatal("released native lease did not cancel exchange before outer deadline")
	}
}
