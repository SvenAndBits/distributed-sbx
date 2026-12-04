//go:build sandboxvm

package vm

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/dockerbuild"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/projectimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
)

// A project image outlives the topic that built it. Against the real runtime
// and a real host-Docker build: the image is loaded under the digest's own
// reference, Delete takes the topic away and leaves it, and a rebuild of the
// unchanged project reports that same digest — which the node's record
// already holds, so the second build exports and imports nothing. Only the
// last topic letting go takes it out of the cache.
//
// This is what a Destroy & recreate rests on: the recreate's cleanup takes
// the VM and leaves the image, and the preparation that follows finds its
// digest already there instead of paying the export and the import again.
// Which topics still want an image is the node's record, exercised here as
// the node exercises it.
func TestAProjectImageOutlivesTheTopicThatBuiltIt(t *testing.T) {
	sandboxtest.Require(t)
	m, ctx := newManager(t)
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatal("this test builds a real project image and needs docker on PATH")
	}

	root := t.TempDir()
	for name, content := range map[string]string{
		"Dockerfile": "FROM scratch\nCOPY payload /payload\n",
		"payload":    "a project's own bytes",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	state := t.TempDir()
	project := fmt.Sprintf("built-image-test-%d", os.Getpid())
	builder, err := projectimage.New(dockerbuild.Builder{StateDir: state}, filepath.Join(t.TempDir(), "staging"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := (&dockerbuild.Builder{Project: project, StateDir: state}).Remove(cleanupCtx); err != nil {
			t.Error(err)
		}
	})
	request := projectimage.Request{Project: project, Checkout: root, Dockerfile: "Dockerfile"}

	digest, err := builder.Digest(ctx, request)
	if err != nil {
		t.Fatalf("the cache-only phase: %v", err)
	}
	ref := BuiltImageRef(digest)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = m.RemoveImage(cleanupCtx, ref, true)
	})
	archive, err := builder.Export(ctx, request)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	t.Cleanup(func() {
		if err := archive.Close(); err != nil {
			t.Error(err)
		}
	})
	if archive.Digest != digest {
		t.Fatalf("export = %s, probe = %s", archive.Digest, digest)
	}
	if err := builder.Import(ctx, ref, archive.Path, nil); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	index := &builtimage.Index{Path: filepath.Join(t.TempDir(), builtimage.FileName)}
	if err := index.Add("tpc_built", digest, ref); err != nil {
		t.Fatal(err)
	}
	if got, err := m.ImageDigest(ctx, ref); err != nil || got != digest {
		t.Fatalf("the runtime holds %q (%v) under %s, want the built digest %s", got, err, ref, digest)
	}

	// The topic goes; the image stays.
	if err := m.Delete(ctx, "tpc_built", 1); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got, err := m.ImageDigest(ctx, ref); err != nil || got != digest {
		t.Fatalf("Delete took the project image with it: %q, %v", got, err)
	}

	// The recreate: the same context, the same digest, already held — so
	// nothing is exported.
	again, err := builder.Digest(ctx, request)
	if err != nil {
		t.Fatalf("the second cache-only phase: %v", err)
	}
	if again != digest {
		t.Fatalf("an unchanged project rebuilt as %s, want %s", again, digest)
	}
	heldRef, held, err := index.Holds(again)
	if err != nil || !held || heldRef != ref {
		t.Fatalf("the record answers %q, %v (%v) for a digest the runtime holds", heldRef, held, err)
	}

	// The last topic letting go is what takes it out of the cache.
	var orphaned []string
	err = index.Release(ctx, "tpc_built", func(ref string) error {
		orphaned = append(orphaned, ref)
		return m.RemoveImage(ctx, ref, true)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(orphaned) != 1 || orphaned[0] != ref {
		t.Fatalf("releasing the only topic orphaned %v, want %q", orphaned, ref)
	}
	if _, err := m.ImageDigest(ctx, ref); err == nil {
		t.Fatalf("%s is still in the runtime's cache after the last topic let go", ref)
	}
}
