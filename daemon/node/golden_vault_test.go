package node_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

// Real guest HTTP and tunnel control prove bearer routing without a VM; T10
// exercises the builder's Docker credential helper inside the real microVM.
func TestGoldenVaultBearerRoutesProjectRegistryRequests(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), callBudget)
	defer cancel()
	n := nodeWith(t, node.Config{})
	bearer, release, err := n.MintGoldenVaultBearer(42)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	guest := httptest.NewServer((&httpapi.Server{Node: n}).GuestHandler())
	defer guest.Close()
	listener, err := tunnel.Listen(ctx, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	entered := make(chan struct{}, 1)
	unblock := make(chan struct{})
	defer close(unblock)
	hub := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/golden-registry-token" {
			t.Error("wrong golden registry route")
		}
		var asked struct {
			ProjectID int64  `json:"projectId"`
			Host      string `json:"host"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Error(err)
		}
		if asked.ProjectID != 42 || asked.Host != "us-docker.pkg.dev" {
			t.Errorf("golden caller = %+v", asked)
		}
		entered <- struct{}{}
		select {
		case <-unblock:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, `{"accessToken":"golden-derived"}`)
	})}
	defer func() { _ = hub.Close() }()
	go func() { _ = hub.Serve(listener.Streams()) }()
	up, stopTunnel := startControlTunnel(t, ctx, listener, guest.Listener.Addr().String())
	defer stopTunnel()
	n.UseGoldenRegistryToken(hublink.NewControl(up).GoldenRegistryToken)
	for _, path := range []string{"/vault/profiles"} {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, guest.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+bearer)
		response, err := guest.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatal("golden caller gained topic access")
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, guest.URL+"/vault/registry-token", strings.NewReader(`{"host":"US-DOCKER.PKG.DEV"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	type result struct {
		status int
		body   string
		err    error
	}
	finished := make(chan result, 1)
	go func() {
		response, err := guest.Client().Do(request)
		if err != nil {
			finished <- result{err: err}
			return
		}
		body, readErr := io.ReadAll(response.Body)
		finished <- result{response.StatusCode, string(body), errors.Join(readErr, response.Body.Close())}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("golden request did not reach hub")
	}
	release()
	unblock <- struct{}{}
	select {
	case got := <-finished:
		if got.err != nil || got.status != http.StatusUnauthorized || strings.Contains(got.body, "golden-derived") {
			t.Fatalf("released golden request = %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("golden request did not finish")
	}
	if _, err := n.VaultRegistryToken(ctx, bearer, "us-docker.pkg.dev"); !errors.Is(err, node.ErrVaultUnauthorized) {
		t.Fatalf("released bearer = %v", err)
	}
}

func TestGoldenVaultBearerLifetimeAndFailures(t *testing.T) {
	n := nodeWith(t, node.Config{})
	if _, _, err := n.MintGoldenVaultBearer(0); !errors.Is(err, node.ErrVaultUnauthorized) {
		t.Fatalf("absent project = %v", err)
	}
	bearer, release, err := n.MintGoldenVaultBearer(42)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := n.VaultRegistryToken(t.Context(), bearer, "us-docker.pkg.dev"); !errors.Is(err, node.ErrVaultUnavailable) {
		t.Fatalf("unwired broker = %v", err)
	}
	for _, test := range []struct {
		name         string
		source, want error
	}{
		{"success", nil, nil},
		{"withdrawn", vault.ErrRegistryWithdrawn, node.ErrVaultDenied},
		{"upstream", errors.New("private source error"), node.ErrVaultUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			n.UseGoldenRegistryToken(func(_ context.Context, project int64, host string) (gcp.Token, error) {
				if project != 42 || host != "us-docker.pkg.dev" {
					t.Errorf("registry caller = %d %s", project, host)
				}
				return gcp.Token{AccessToken: "derived"}, test.source
			})
			token, err := n.VaultRegistryToken(t.Context(), bearer, "US-DOCKER.PKG.DEV")
			if !errors.Is(err, test.want) {
				t.Fatalf("registry token error = %v", err)
			}
			if err == nil && token.AccessToken != "derived" {
				t.Fatal("missing derived token")
			}
		})
	}
	if _, err := n.VaultRegistryToken(t.Context(), bearer, "https://bad/path"); !errors.Is(err, node.ErrVaultDenied) {
		t.Fatalf("invalid host = %v", err)
	}
	n.BeginShutdown()
	if _, err := n.VaultRegistryToken(t.Context(), bearer, "us-docker.pkg.dev"); !errors.Is(err, node.ErrVaultUnauthorized) {
		t.Fatalf("stopped caller = %v", err)
	}
	if _, _, err := n.MintGoldenVaultBearer(42); !errors.Is(err, node.ErrVaultUnauthorized) {
		t.Fatalf("mint after shutdown = %v", err)
	}
}
