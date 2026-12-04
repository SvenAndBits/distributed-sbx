package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func TestRelayFlagsAndHostRouterBeforeCORS(t *testing.T) {
	t.Setenv("DISTRIBUTED_RELAY_HOST", "relay.example:8443")
	t.Setenv("DISTRIBUTED_RELAY_SCHEME", "https")
	h := start(t, hubdArgs(t, storetest.New(t)))
	if !strings.Contains(h.said, "relay https://*.relay.example:8443") {
		t.Fatal(h.said)
	}
	r, err := http.NewRequestWithContext(t.Context(), "GET", "http://"+h.addr+"/api/hub", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Host = "unknown.relay.example:8443"
	r.Header.Set("Origin", "https://foreign.example")
	response, err := h.client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusUnauthorized || response.Header.Get("Access-Control-Allow-Origin") != "" || response.Header.Get("Content-Security-Policy") != "" {
		t.Fatalf("relay went through hub middleware: %d %v", response.StatusCode, response.Header)
	}
	for _, originFlag := range []string{"--public-url", "--origins"} {
		err := run(t.Context(), append([]string{"serve", originFlag, "https://hub.relay.example"}, hubdArgs(t, storetest.New(t))...), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "outside the relay host namespace") {
			t.Fatalf("%s overlap: %v", originFlag, err)
		}
	}
	local := start(t, hubdArgs(t, storetest.New(t)), "--relay-host", "proxy.localhost:29300", "--relay-scheme", "http")
	if !strings.Contains(local.said, "relay http://*.proxy.localhost:29300") {
		t.Fatal(local.said)
	}
}

func TestInvalidRelaySetupLeavesConfigurationUntouched(t *testing.T) {
	m := newMachine(t)
	var out bytes.Buffer
	if err := runSetupHub(t.Context(), "", map[string]string{"DISTRIBUTED_PUBLIC_URL": "https://hub.example", "DISTRIBUTED_ORIGINS": appOrigin}, m.host, &out); err != nil {
		t.Fatal(err)
	}
	path, err := m.host.EnvPath(setup.Hub, setup.System)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changes := len(m.changes())
	for _, args := range [][]string{
		{"--relay-host", "relay.example", "--relay-scheme", "http"},
		{"--relay-host", "example", "--relay-scheme", "https"},
	} {
		cmd := newSetupCommand(m.host, &out)
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("invalid merged relay config accepted: %v", args)
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) || len(m.changes()) != changes {
			t.Fatal("invalid relay settings changed the config file or service")
		}
	}
}

func TestSetupCarriesRelayAndPreservesExistingAddresses(t *testing.T) {
	m := newMachine(t)
	var out bytes.Buffer
	if err := runSetupHub(t.Context(), "", map[string]string{"DISTRIBUTED_PUBLIC_URL": "https://hub.example", "DISTRIBUTED_ORIGINS": appOrigin}, m.host, &out); err != nil {
		t.Fatal(err)
	}
	before := m.env(t)
	cmd := newSetupCommand(m.host, &out)
	cmd.SetArgs([]string{"--relay-host", "relay.example:8443", "--relay-scheme", "https", "--relay-listen", "127.0.0.1:29301"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	after := m.env(t)
	for _, key := range []string{"DISTRIBUTED_PUBLIC_URL", "DISTRIBUTED_ORIGINS", "DISTRIBUTED_ADDR", "DISTRIBUTED_DB"} {
		if before[key] != after[key] {
			t.Fatalf("relay setup moved %s", key)
		}
	}
	if after["DISTRIBUTED_RELAY_HOST"] != "relay.example:8443" || after["DISTRIBUTED_RELAY_SCHEME"] != "https" {
		t.Fatal(after)
	}
	if after["DISTRIBUTED_RELAY_LISTEN"] != "127.0.0.1:29301" {
		t.Fatal("relay TLS listener was not saved")
	}
	cmd = newSetupCommand(m.host, &out)
	cmd.SetArgs([]string{"--relay-host=", "--relay-listen="})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if m.env(t)["DISTRIBUTED_RELAY_HOST"] != "" {
		t.Fatal("explicit disable was not saved")
	}
}
