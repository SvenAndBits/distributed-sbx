package sandbox

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/buildctx"
)

func TestRepositorySandboxConfig(t *testing.T) {
	root := filepath.Join("..", "..")
	catalog, err := DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(filepath.Join(root, ".distributed", "sandbox.yaml"), catalog)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Build == nil {
		t.Fatal("repository sandbox must build its development toolchain")
	}
	baseImage, ok := cfg.Build.Args["BASE_IMAGE"]
	if !ok || !pinnedDefaultImage(baseImage.Const()) {
		t.Fatalf("BASE_IMAGE = %q, want the default image pinned to an exact version or digest", baseImage.Const())
	}
	if _, err := os.Stat(filepath.Join(root, cfg.Build.Dockerfile)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.Harnesses, []string{"claude-code", "opencode"}) {
		t.Fatalf("harnesses = %v", cfg.Harnesses)
	}
	if !slices.Contains(cfg.Secrets.Services, "github") {
		t.Fatal("repository sandbox needs the clone credential for GitHub operations")
	}
	if len(cfg.Host.Expose) != 0 || len(cfg.Secrets.Sources) != 0 || len(cfg.Env.Files) != 0 {
		t.Fatal("repository sandbox must not import operator files or secrets")
	}
}

func TestRepositorySandboxBuildContext(t *testing.T) {
	root := filepath.Join("..", "..")
	checkout := t.TempDir()
	inputs := []string{".distributed/Dockerfile", "packaging/opencode/install.sh", "devbox.json", "devbox.lock", "packaging/devbox/playwright/flake.nix", "packaging/devbox/playwright/flake.lock", "packaging/devbox/terraform/flake.nix", "packaging/devbox/terraform/flake.lock"}
	for _, name := range append([]string{".dockerignore"}, inputs...) {
		body, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(checkout, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	excluded := []string{".env.secrets", ".distributed/local-secret", "web/node_modules/dependency/index.js", "bin/distributed-node", ".cache/build/output"}
	for _, name := range excluded {
		file := filepath.Join(checkout, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("must not enter the context"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var context bytes.Buffer
	if _, err := buildctx.Assemble(checkout, ".distributed/Dockerfile", nil, buildctx.Exclusions{}, &context); err != nil {
		t.Fatal(err)
	}
	files := make(map[string]bool)
	reader := tar.NewReader(&context)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		files[header.Name] = true
	}
	for _, name := range inputs {
		if !files[name] {
			t.Errorf("build input %s missing from context", name)
		}
	}
	for _, name := range excluded {
		if files[name] {
			t.Errorf("excluded file %s entered context", name)
		}
	}
}

// pinnedDefaultImage is whether ref names the combined default image at an
// exact X.Y.Z version or a digest, never a moving tag.
func pinnedDefaultImage(ref string) bool {
	rest, ok := strings.CutPrefix(ref, "ghcr.io/svenandbits/distributed-sandbox")
	if !ok {
		return false
	}
	if digest, ok := strings.CutPrefix(rest, "@sha256:"); ok {
		return len(digest) == 64
	}
	version, ok := strings.CutPrefix(rest, ":")
	parts := strings.Split(version, ".")
	if !ok || len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" || strings.Trim(part, "0123456789") != "" {
			return false
		}
	}

	return true
}
