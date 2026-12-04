//go:build hostdocker && runtimeimport

// The pipeline's far end against the FORK runtime: `make sandbox-import`,
// run by the `sandbox-package` job once the runtime artifact is unpacked. MSB_PATH
// must name that runtime's msb — there is no fallback and no skip, because
// this proves a project archive is imported and inspected, not a VM boot.
package projectimage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/imageload"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func TestABuildLandsInTheRuntimeCache(t *testing.T) {
	msb := os.Getenv(setup.MSBPathEnv)
	if msb == "" {
		t.Fatalf("%s is unset: this test needs the fork runtime's msb, and names no other", setup.MSBPathEnv)
	}

	root := checkout(t, map[string]string{
		"Dockerfile": "FROM scratch\nCOPY hello.txt /hello.txt\n",
		"hello.txt":  "a project build, in the runtime's own cache",
	})
	const ref = "distributed-build/tpc_runtimeimport:latest"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	// Both phases retain the instance/ID/name builder key supplied by the node.
	request := Request{Project: suiteProject, Checkout: root, Dockerfile: "Dockerfile"}
	b := builder(t)
	digest, err := b.Digest(ctx, request)
	if err != nil {
		t.Fatalf("the cache-only phase: %v", err)
	}
	archive, err := b.Export(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := archive.Close(); err != nil {
			t.Error(err)
		}
	})
	if archive.Digest != digest {
		t.Fatalf("unchanged fixture exported %s, probed %s", archive.Digest, digest)
	}
	if err := imageload.Load(ctx, ref, archive.Path, request.Progress); err != nil {
		t.Fatalf("export: %v", err)
	}
	if _, err := os.Stat(archive.Path); err != nil {
		t.Fatalf("import removed caller-owned archive: %v", err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	assertStagingEmpty(t, b)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
		defer cancel()
		if out, err := exec.CommandContext(ctx, msb, "image", "remove", "--force", "--quiet", ref).CombinedOutput(); err != nil {
			t.Errorf("remove imported image: %v: %s", err, out)
		}
	})

	// The runtime, asked in its own words what it holds under the reference:
	// the same manifest BuildKit reported, or the import lied.
	out, err := exec.CommandContext(ctx, msb, "image", "inspect", "--format", "json", ref).Output()
	if err != nil {
		var stderr string
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			stderr = string(exitErr.Stderr)
		}
		t.Fatalf("the runtime does not hold %s after the import: %v\n%s", ref, err, stderr)
	}
	var inspected struct {
		Reference string `json:"reference"`
		Digest    string `json:"digest"`
	}
	if err := json.Unmarshal(out, &inspected); err != nil {
		t.Fatalf("decode the runtime's answer: %v\n%s", err, out)
	}
	if !strings.HasPrefix(digest, "sha256:") || inspected.Digest != digest {
		t.Fatalf("the runtime holds %s as %s; the build reported %s", ref, inspected.Digest, digest)
	}
}

// The real Docker/import pipeline uses one external snapshot across both phases,
// even when a local recipe appears or changes between Digest and Load.
func TestABuildLandsInTheRuntimeWithExternalRecipe(t *testing.T) {
	msb := os.Getenv(setup.MSBPathEnv)
	if msb == "" {
		t.Fatalf("%s must name the fork runtime", setup.MSBPathEnv)
	}
	for _, local := range []bool{false, true} {
		name := "absent"
		if local {
			name = "replacement"
		}
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"hello.txt": "external recipe copies this checkout payload", ".dockerignore": "recipes\n"}
			if local {
				files["recipes/Buildfile"] = "FROM invalid.local/never\n"
			}
			root := checkout(t, files)
			request := Request{Project: suiteProject, Checkout: root, Dockerfile: "recipes/Buildfile", DockerfileBytes: []byte("FROM scratch\nCOPY hello.txt /hello.txt\n")}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			b := builder(t)
			digest, err := b.Digest(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			destination := filepath.Join(root, "recipes", "Buildfile")
			if local {
				if got, err := os.ReadFile(destination); err != nil || string(got) != files["recipes/Buildfile"] {
					t.Fatalf("Digest changed local recipe: %q, %v", got, err)
				}
			} else if _, err := os.Lstat(destination); !os.IsNotExist(err) {
				t.Fatalf("Digest wrote external recipe to checkout: %v", err)
			}
			if err := os.MkdirAll(filepath.Join(root, "recipes"), 0o755); err != nil {
				t.Fatal(err)
			}
			const changed = "FROM invalid.local/changed-between-phases\n"
			if err := os.WriteFile(destination, []byte(changed), 0o644); err != nil {
				t.Fatal(err)
			}
			ref := "distributed-build/tpc_external_" + name + ":latest"
			if err := exportAndImport(ctx, b, request, ref); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
				defer cancel()
				if out, err := exec.CommandContext(ctx, msb, "image", "remove", "--force", "--quiet", ref).CombinedOutput(); err != nil {
					t.Errorf("remove imported image: %v: %s", err, out)
				}
			})
			out, err := exec.CommandContext(ctx, msb, "image", "inspect", "--format", "json", ref).Output()
			if err != nil {
				t.Fatal(err)
			}
			var inspected struct {
				Digest string `json:"digest"`
			}
			if err := json.Unmarshal(out, &inspected); err != nil {
				t.Fatal(err)
			}
			if inspected.Digest != digest {
				t.Fatalf("import digest = %s, want %s", inspected.Digest, digest)
			}
			if got, err := os.ReadFile(destination); err != nil || string(got) != changed {
				t.Fatalf("checkout recipe changed: %q, %v", got, err)
			}
		})
	}
}
