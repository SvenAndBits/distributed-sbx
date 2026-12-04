//go:build hostdocker

package dockerbuild

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/buildctx"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func TestProjectRenameLeavesFormerBuilderForManualCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	root := checkout(t, map[string]string{"Dockerfile": "FROM scratch\nCOPY payload /payload\n", "payload": "rename"})
	var tar bytes.Buffer
	if _, err := buildctx.Assemble(root, "Dockerfile", nil, buildctx.Exclusions{}, &tar); err != nil {
		t.Fatal(err)
	}
	id := int64(101)
	project := projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://github.com", Namespace: fmt.Sprintf("acme/api-%d", os.Getpid()), UpstreamID: &id}
	state := t.TempDir()
	build := func() *Builder {
		t.Helper()
		key, err := project.BuilderKey()
		if err != nil {
			t.Fatal(err)
		}
		b := &Builder{Project: key, StateDir: state}
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := b.Remove(cleanup); err != nil {
				t.Error(err)
			}
		})
		if _, err := b.Digest(ctx, bytes.NewReader(tar.Bytes()), Build{Dockerfile: "Dockerfile"}); err != nil {
			t.Fatal(err)
		}
		return b
	}
	former := build()
	formerContainer := containerID(ctx, t, former)
	project.Namespace = fmt.Sprintf("acme/renamed-%d", os.Getpid())
	renamed := build()
	if renamed.Name() == former.Name() || renamed.projectState() == former.projectState() {
		t.Fatal("rename reused the former builder or cache state")
	}
	if containerID(ctx, t, former) != formerContainer || containerID(ctx, t, renamed) == formerContainer {
		t.Fatal("rename replaced or reused the former builder container")
	}
	if _, err := os.Stat(former.buildxState()); err != nil {
		t.Fatalf("former builder registration was removed: %v", err)
	}
}
