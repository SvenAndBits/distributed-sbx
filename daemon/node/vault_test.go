package node_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

// The manager seam cannot boot a VM in ordinary CI. The wrapper is a real bash
// process that delivers its actual environment over loopback. GuestEnv's reserved
// composition is tested in vm; the hardware suite must still prove the SDK exec.
func TestVaultGuestHTTPAndOperatorTerminalsShareTopicAuthority(t *testing.T) {
	captured := make(chan string, 4)
	capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		captured <- string(body)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(capture.Close)
	u, err := url.Parse(capture.URL)
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`body="${DISTRIBUTED_VAULT_TOKEN}"
exec 3<>/dev/tcp/%s/%s
printf 'POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: %%s\r\nConnection: close\r\n\r\n%%s' "${#body}" "$body" >&3
exec 3>&-
exec cat`, host, port)
	manager := newRecordingSandbox()
	manager.guestShell = hostShell{}
	manager.wrap = func(_ string, _ []string, _ string) ([]string, bool) {
		return []string{bash, "-c", script}, true
	}
	n := nodeWith(t, node.Config{Env: []string{"PATH=" + os.Getenv("PATH")}})
	n.UseSandbox(manager, catalog(t), tokenFor("clone"), registryFor("registry"))
	var mu sync.Mutex
	enabled, broken := true, false
	accessEpoch := uint64(4)
	networkReported := make(chan []string, 1)
	n.UseVault(func(_ context.Context, topic string) (vault.Status, error) {
		mu.Lock()
		defer mu.Unlock()
		if topic != "tpc_vault" {
			return vault.Status{}, errors.New("other topic")
		}
		if broken {
			return vault.Status{}, errors.New("source-secret-must-not-leak")
		}
		return vault.Status{AccessEpoch: accessEpoch, Enabled: enabled, Grants: []vault.Grant{{
			ID: "approved", Kind: vault.AgentGrant,
			Network: vault.Network{Allow: []string{"storage.googleapis.com"}},
		}, {
			ID: "guest-pull", Kind: vault.BuildGrant, Host: "europe-docker.pkg.dev", Guest: true,
		}, {
			ID: "node-build", Kind: vault.BuildGrant, Host: "us-docker.pkg.dev",
		}}}, nil
	}, func(_ context.Context, topic, grant string, boundEpoch uint64) (gcp.Token, error) {
		mu.Lock()
		defer mu.Unlock()
		if topic != "tpc_vault" || grant != "approved" || boundEpoch != accessEpoch {
			return gcp.Token{}, errors.New("wrong authority")
		}
		return gcp.Token{AccessToken: "derived", ExpiresAt: time.Now().Add(time.Minute)}, nil
	}, nil, func(_ context.Context, topic, host string, boundEpoch uint64) (gcp.Token, error) {
		mu.Lock()
		defer mu.Unlock()
		if topic != "tpc_vault" || host != "europe-docker.pkg.dev" || boundEpoch != accessEpoch {
			return gcp.Token{}, errors.New("wrong registry authority")
		}
		return gcp.Token{AccessToken: "registry-derived", ExpiresAt: time.Now().Add(time.Hour)}, nil
	},
		func(_ context.Context, topic string, generation uint64, operationID, incarnation string, hosts []string) error {
			if operationID != "opn_tpc_vault" || incarnation == "" {
				t.Error("network report has no current preparation identity")
			}
			if topic != "tpc_vault" || generation != 1 || !manager.Sandboxed(topic, generation) {
				t.Error("network report did not describe the applied VM generation")
			}
			networkReported <- hosts
			return nil
		})

	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_vault", checkout)
	awaitPrep(t, n, "tpc_vault", "ready")
	if hosts := <-networkReported; !slices.Equal(hosts, []string{"storage.googleapis.com"}) {
		t.Fatalf("reported vault hosts = %v", hosts)
	}
	if hosts := <-manager.allows; !slices.Contains(hosts, "storage.googleapis.com") {
		t.Fatal("reported vault policy was not passed to the manager")
	}
	awaitCredentials := func() string {
		t.Helper()
		select {
		case bearer := <-captured:
			return bearer
		case <-time.After(callBudget):
			t.Fatal("wrapper did not deliver credentials")
			return ""
		}
	}
	openTerminal := func() string {
		t.Helper()
		if _, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_vault", Shells: shellsOf("/bin/sh", "-l")}); err != nil {
			t.Fatal(err)
		}
		return awaitCredentials()
	}
	first := openTerminal()
	if first == "" {
		t.Fatal("the terminal did not receive the topic's Vault bearer")
	}
	if second := openTerminal(); second != first {
		t.Fatal("two terminals of one topic received different Vault bearers")
	}
	api := &httpapi.Server{Node: n, Token: "hub-token"}
	guest := httptest.NewServer(api.GuestHandler())
	t.Cleanup(guest.Close)
	main := httptest.NewServer(api.Handler())
	t.Cleanup(main.Close)
	ask := func(server *httptest.Server, token, method, path, body string, want int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := resp.Body.Close(); err != nil {
				t.Error(err)
			}
		}()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d, want %d", method, path, resp.StatusCode, want)
		}
		return string(raw)
	}
	for _, token := range []string{"", "hub-token", "other-topic-token"} {
		ask(guest, token, "GET", "/vault/profiles", "", http.StatusUnauthorized)
		ask(guest, token, "POST", "/vault/token", `{"grantId":"approved"}`, http.StatusUnauthorized)
	}
	// The guest listener has no hub plane even for a valid sandbox-topic bearer
	// or the actual hub credential; those paths are absent rather than gated.
	ask(guest, first, "GET", "/inventory", "", http.StatusNotFound)
	ask(guest, "hub-token", "GET", "/inventory", "", http.StatusNotFound)
	ask(main, first, "GET", "/health", "", http.StatusUnauthorized)
	ask(main, "hub-token", "GET", "/vault/profiles", "", http.StatusNotFound)
	ask(guest, first, "POST", "/vault/token", `{"grantId":"other-topic-grant"}`, http.StatusForbidden)
	ask(guest, first, "POST", "/vault/token", `{"grantId":"approved","topicId":"elsewhere"}`, http.StatusBadRequest)
	ask(guest, first, "POST", "/vault/token", `{"grantId":"approved","accessEpoch":99}`, http.StatusBadRequest)
	ask(guest, first, "POST", "/vault/token", `{"grantId":"approved"} {}`, http.StatusBadRequest)
	ask(guest, first, "GET", "/vault/profiles", "", http.StatusOK)
	ask(guest, first, "POST", "/vault/token", `{"grantId":"approved"}`, http.StatusOK)
	// The guest credential helper's route, on the same listener and the same
	// bearer. Only the mapping approved to reach the guest answers; the one
	// approved for the node's own image build is refused, as is a host with no
	// mapping at all, and the node's hub plane does not carry the route.
	ask(guest, first, "POST", "/vault/registry-token", `{"host":"EUROPE-DOCKER.PKG.DEV"}`, http.StatusOK)
	ask(guest, first, "POST", "/vault/registry-token", `{"host":"us-docker.pkg.dev"}`, http.StatusForbidden)
	ask(guest, first, "POST", "/vault/registry-token", `{"host":"ghcr.io"}`, http.StatusForbidden)
	ask(guest, first, "POST", "/vault/registry-token", `{"host":""}`, http.StatusBadRequest)
	ask(guest, first, "POST", "/vault/registry-token", `{"host":"x","topicId":"elsewhere"}`, http.StatusBadRequest)
	ask(guest, "hub-token", "POST", "/vault/registry-token", `{"host":"europe-docker.pkg.dev"}`, http.StatusUnauthorized)
	ask(main, "hub-token", "POST", "/vault/registry-token", `{"host":"europe-docker.pkg.dev"}`, http.StatusNotFound)
	mu.Lock()
	enabled = false
	mu.Unlock()
	if body := ask(guest, first, "GET", "/vault/profiles", "", http.StatusOK); strings.TrimSpace(body) != `{"profiles":[]}` {
		t.Fatalf("disabled discovery = %s", body)
	}
	ask(guest, first, "POST", "/vault/token", `{"grantId":"approved"}`, http.StatusForbidden)
	mu.Lock()
	enabled = true
	broken = true
	mu.Unlock()
	if body := ask(guest, first, "GET", "/vault/profiles", "", http.StatusServiceUnavailable); strings.Contains(body, "source-secret") {
		t.Fatal("source error leaked")
	}
	if _, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_vault", Shells: shellsOf("/bin/sh", "-l")}); err == nil || strings.Contains(err.Error(), "source-secret") {
		t.Fatal("terminal launch reused a cached epoch or leaked the failed source response")
	}
	mu.Lock()
	broken = false
	// The node never sees Archived=true: both archive and unarchive happened
	// while disconnected. Only the durable epoch records that access was ended.
	accessEpoch++
	mu.Unlock()
	ask(guest, first, "GET", "/vault/profiles", "", http.StatusUnauthorized)
	ask(guest, first, "POST", "/vault/token", `{"grantId":"approved"}`, http.StatusUnauthorized)
	fresh := openTerminal()
	if fresh == "" || fresh == first {
		t.Fatal("a new terminal did not receive the new epoch's bearer")
	}
	ask(guest, fresh, "POST", "/vault/token", `{"grantId":"approved"}`, http.StatusOK)
	mu.Lock()
	accessEpoch++
	mu.Unlock()
	freshTerminal := openTerminal()
	if freshTerminal == "" || freshTerminal == fresh {
		t.Fatal("terminal launch did not observe the new access epoch independently")
	}
	ask(guest, fresh, "POST", "/vault/token", `{"grantId":"approved"}`, http.StatusUnauthorized)
	ask(guest, freshTerminal, "POST", "/vault/token", `{"grantId":"approved"}`, http.StatusOK)
}
