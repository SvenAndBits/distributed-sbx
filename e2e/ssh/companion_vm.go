//go:build sandboxvm

package sshproof

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"go.yaml.in/yaml/v4"
)

const (
	companionRecipePath     = "hub-only/Companion.Dockerfile"
	companionPayload        = "companion-checkout-payload"
	companionPayloadContent = "checkout payload\n"
	// Debian trixie's systemd mounts /tmp as tmpfs during distributed-init.
	// Image-baked proof files belong outside ephemeral and node-managed mounts.
	companionImageDir          = "/usr/local/share/companion-proof"
	companionImagePayload      = companionImageDir + "/payload"
	companionImageMarkerPrefix = companionImageDir + "/marker-"
)

func companionDockerfile(base, marker string) string {
	return "FROM " + base + "\nCOPY " + companionPayload + " " + companionImagePayload + "\nCOPY " + companionPayload + " " + companionImageMarkerPrefix + marker + "\n"
}

func (p *ProductionSandbox) checkCompanionImage(t *testing.T, ctx context.Context, marker, absent string) {
	t.Helper()
	fail := func(file, problem string) {
		t.Helper()
		// Only filesystem metadata for this public proof path is printed; no
		// process environment, checkout contents or registry credentials are read.
		stdout, stderr, code, err := vm.NewShell(p.Sandbox).Run(ctx, "findmnt --first-only --target "+ShellQuote(path.Dir(file))+" --noheadings --output TARGET,FSTYPE,OPTIONS", "/", nil)
		t.Fatalf("companion proof %s: %s\nmount diagnostic: exit=%d error=%v stdout=%q stderr=%q", file, problem, code, err, stdout, stderr)
	}
	for _, file := range []string{companionImageMarkerPrefix + marker, companionImagePayload} {
		data, err := p.Sandbox.FS().ReadString(ctx, file)
		if err != nil {
			fail(file, fmt.Sprintf("read failed: %v", err))
		}
		if data != companionPayloadContent {
			fail(file, fmt.Sprintf("content = %q, want %q", data, companionPayloadContent))
		}
	}
	for _, file := range []string{companionImageMarkerPrefix + absent, path.Join(p.WorkDir, "sandbox.yaml"), path.Join(p.WorkDir, ".distributed/sandbox.yaml"), path.Join(p.WorkDir, "Dockerfile"), path.Join(p.WorkDir, companionRecipePath)} {
		exists, err := p.Sandbox.FS().Exists(ctx, file)
		if err != nil {
			fail(file, fmt.Sprintf("check absence failed: %v", err))
		}
		if exists {
			fail(file, "unexpected file exists")
		}
	}
	assertCompanionCheckout(t, p.checkout)
}

func assertCompanionYAML(t *testing.T, encoded []byte) {
	t.Helper()
	var fields map[string]yaml.Node
	if err := yaml.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if _, present := fields["image"]; present {
		t.Fatalf("hub-only recipe YAML must omit image, including an empty declaration:\n%s", encoded)
	}
	cfg, err := sandbox.Decode(encoded)
	if err != nil {
		t.Fatalf("decode hub-only recipe YAML: %v\n%s", err, encoded)
	}
	if !cfg.Image.IsZero() || cfg.Build == nil || cfg.Build.Dockerfile != companionRecipePath {
		t.Fatalf("hub-only recipe YAML must select the companion build without an image: %+v", cfg)
	}
}

func saveCompanionBundle(t *testing.T, ctx context.Context, hub *Hub, projectID int64, bundle store.ProjectConfig) store.ProjectConfig {
	t.Helper()
	body, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	var saved store.ProjectConfig
	if err := json.Unmarshal(hub.Request(t, ctx, http.MethodPut, "/api/project-config/"+strconv.FormatInt(projectID, 10), body, http.StatusOK), &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.Present || saved.YAML != bundle.YAML || saved.Dockerfile != bundle.Dockerfile || !saved.DockerfileEnabled || saved.Generation <= bundle.Generation {
		t.Fatalf("hub did not persist the companion bundle: %+v", saved)
	}
	return saved
}

func assertCompanionCheckout(t *testing.T, checkout string) {
	t.Helper()
	for _, name := range []string{"sandbox.yaml", ".distributed/sandbox.yaml", "Dockerfile", companionRecipePath} {
		if _, err := os.Lstat(filepath.Join(checkout, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("hub-only checkout must have no %s: %v", name, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(checkout, companionPayload))
	if err != nil || string(data) != companionPayloadContent {
		t.Fatalf("checkout payload changed: %q, %v", data, err)
	}
}
