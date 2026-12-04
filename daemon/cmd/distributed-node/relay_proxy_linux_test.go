package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The supervisor must launch the shipped command, own only its child, and leave
// an application's listener alive when initial arming or re-arming conflicts.
func TestRelayProxyProcessLifecycle(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "distributed-node")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build node: %v\n%s", err, output)
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = fmt.Fprint(w, r.Host+r.URL.RequestURI()) }))
	defer app.Close()
	_, appPortText, err := net.SplitHostPort(app.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	appPort, err := strconv.Atoi(appPortText)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	hosts := filepath.Join(root, "hosts")
	if err := os.WriteFile(hosts, []byte("127.0.0.1 localhost\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := vm.RelayProxyConfig{TopicID: "tpc_0123456789abcdef", Relay: protocol.RelayAuthority{Scheme: "http", Authority: fmt.Sprintf("relay.localhost:%d", port)}, Leases: []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: appPort}}}
	run := func(action string, config vm.RelayProxyConfig) ([]byte, error) {
		t.Helper()
		encoded, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "relay-proxy", action, "--state-dir", root, "--hosts-file", hosts)
		cmd.Env = append(os.Environ(), vm.RelayProxyConfigEnv+"="+string(encoded))
		return cmd.CombinedOutput()
	}
	t.Cleanup(func() {
		output, err := run("stop", config)
		if err != nil {
			t.Errorf("stop relay: %v: %s", err, output)
		}
	})
	checkStatus := func(up bool) {
		t.Helper()
		output, err := run("status", config)
		if err != nil {
			t.Fatalf("status: %v: %s", err, output)
		}
		var status protocol.RelayProxyStatus
		if err := json.Unmarshal(output, &status); err != nil {
			t.Fatal(err)
		}
		if status.Up != up {
			t.Fatalf("status=%+v, want up=%v", status, up)
		}
	}
	checkStatus(false)
	client := &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	request := func(address, host string) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("request: %d: %s", response.StatusCode, body)
		}
		return string(body)
	}
	host := fmt.Sprintf("app.t0123456789abcdef.relay.localhost:%d", port)
	for range 2 {
		output, err := run("start", config)
		if err != nil {
			t.Fatalf("start relay: %v: %s", err, output)
		}
		checkStatus(true)
		if body := request(fmt.Sprintf("http://127.0.0.1:%d/path?q=1", port), host); body != host+"/path?q=1" {
			t.Fatalf("proxy response=%q", body)
		}
	}
	// Move the proxy's public port onto a live application. The replacement
	// cannot bind, and must report down without killing that application.
	conflict := config
	conflict.Relay.Authority = fmt.Sprintf("relay.localhost:%d", appPort)
	conflict.Leases = []protocol.RelayLeaseBoot{{Key: "other", Subdomain: "other", Port: port}}
	output, err := run("start", conflict)
	if err == nil || !strings.Contains(string(output), "relay_proxy_port_conflict") {
		t.Fatalf("port conflict: %v: %s", err, output)
	}
	checkStatus(false)
	if body := request(app.URL+"/alive", "application.local"); body != "application.local/alive" {
		t.Fatalf("application stopped: %q", body)
	}
	output, err = run("start", conflict)
	if err == nil || !strings.Contains(string(output), "relay_proxy_port_conflict") {
		t.Fatalf("initial port conflict: %v: %s", err, output)
	}
	if body := request(app.URL+"/still-alive", "application.local"); body != "application.local/still-alive" {
		t.Fatalf("application stopped: %q", body)
	}
}
