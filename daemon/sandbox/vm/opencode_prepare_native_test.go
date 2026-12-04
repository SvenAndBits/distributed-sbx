//go:build opencodev2

package vm

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sharedir"
)

// This process-boundary proof checks the native API's composed provider config,
// not just the JSON mutation. It uses the pinned V2 binary and a temporary home.
// The guest's global document carries the transport; the project document, the
// operator's repository, is read and never written.
func TestOpenCodeGuestNativeAPIUsesHTTPFromTheGlobalDocument(t *testing.T) {
	home := t.TempDir()
	config := filepath.Join(home, "config", "opencode")
	work := filepath.Join(home, "work")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	probes := filepath.Join(work, ".opencode", "plugins")
	if err := os.MkdirAll(probes, 0o700); err != nil {
		t.Fatal(err)
	}
	// RPC dispatch awaits plugin activation, unlike the plugin list; the
	// project probe's ready method is dispatched before the list is read.
	ready := `import {Plugin,Rpc} from '@opencode/plugin';export default Plugin.define({id:'distributed.ready-proof',async setup(ctx){await ctx.rpc.register(Rpc.define({id:'distributed.ready-proof',methods:{ready:{input:{type:'object',properties:{},additionalProperties:false},output:{type:'object',additionalProperties:true}}},events:{}}),{ready:async()=>({})})}});`
	if err := os.WriteFile(filepath.Join(probes, "ready-proof.js"), []byte(ready), 0o600); err != nil {
		t.Fatal(err)
	}
	projectBody := []byte(`{"providers":{"openai":{"models":{"gpt-5":{"settings":{"temperature":0.2}}}}}}`)
	if err := os.WriteFile(filepath.Join(work, "opencode.json"), projectBody, 0o600); err != nil {
		t.Fatal(err)
	}
	share, err := filepath.Abs("../../../bin/share/distributed")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(sharedir.Env, share)
	install, err := guestHarnessInstallScripts(config)
	if err != nil {
		t.Fatal("build the OpenCode login plugin before the native proof", err)
	}
	for _, step := range install.Steps {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", step)
		cmd.Env = append(os.Environ(), "HOME="+home)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("package installation: %v %s", err, out)
		}
	}
	database := createGuestNativeStore(t, home)
	seed, host := registeredJWTGuestSeed(t, "openai", "fixture-only")
	if err := ApplyOpenCodeGuestRequest(t.Context(), database, config, OpenCodeGuestRequest{Seeds: []OpenCodeSeed{seed}, Configure: true}); err != nil {
		t.Fatal(err)
	}
	address, client, announcement := startGuestNativeFixture(t, home, work, nil)
	query := url.Values{"location[directory]": {work}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address+"/api/config?"+query.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("opencode", "guest-native-proof")
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatal(readErr, closeErr)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("native config HTTP %d: %s", response.StatusCode, body)
	}
	var sources []struct {
		Type, Path string
		Info       map[string]any
	}
	if err := json.Unmarshal(body, &sources); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, source := range sources {
		if source.Type != "document" {
			continue
		}
		providers, ok := source.Info["providers"].(map[string]any)
		if !ok {
			t.Fatalf("native config has no providers: %s", body)
		}
		openAI, ok := providers["openai"].(map[string]any)
		if !ok {
			t.Fatalf("native config rejected OpenAI input: %s", body)
		}
		if source.Path == filepath.Join(config, "opencode.json") && openAI["settings"].(map[string]any)["transport"] != "http" {
			t.Fatal("the global document does not select HTTP")
		}
		checked++
	}
	if checked != 2 {
		t.Fatalf("native config omitted contributing documents: %s", body)
	}
	if unchanged, err := os.ReadFile(filepath.Join(work, "opencode.json")); err != nil || !bytes.Equal(unchanged, projectBody) {
		t.Fatalf("the project document changed: %q %v", unchanged, err)
	}
	if bytes.Contains(body, []byte(host.Access)) || bytes.Contains(body, []byte(host.Refresh)) || strings.Contains(announcement.text(), host.Access) || strings.Contains(announcement.text(), host.Refresh) {
		t.Fatal("host fixture credential reached native config or output")
	}
	// The declared login plugin package loads.
	guestAuthRequest(t, client, address, http.MethodPost, "/api/rpc/distributed.ready-proof/ready", map[string]any{"input": map[string]any{}}, nil)
	var plugins struct{ Data []struct{ ID string } }
	guestAuthRequest(t, client, address, http.MethodGet, "/api/plugin", nil, &plugins)
	loaded := false
	for _, plugin := range plugins.Data {
		loaded = loaded || plugin.ID == "distributed-login"
	}
	if !loaded {
		t.Fatalf("the declared distributed-sbx login package did not load: %+v\n%s", plugins, announcement.text())
	}
}

type guestNativeAnnouncement struct {
	mu     sync.Mutex
	buffer bytes.Buffer
	ready  chan string
	once   sync.Once
}

func (a *guestNativeAnnouncement) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	n, err := a.buffer.Write(p)
	if address := regexp.MustCompile(`http://127\.0\.0\.1:[0-9]+`).FindString(a.buffer.String()); address != "" {
		a.once.Do(func() { a.ready <- strings.TrimSpace(address) })
	}
	return n, err
}

func (a *guestNativeAnnouncement) text() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.buffer.String()
}
