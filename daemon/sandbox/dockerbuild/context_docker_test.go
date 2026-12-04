//go:build hostdocker

package dockerbuild

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/buildctx"
)

// Named contexts must survive isolation as complete Docker connections.
func TestIsolatedBuildUsesTheOperatorsNamedDockerContext(t *testing.T) {
	b := builder(t)
	b.Project += "-context"
	b.StateDir = t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	connection, err := b.currentConnection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plugins, err := userCLIPlugins()
	if err != nil {
		t.Fatal(err)
	}
	config := t.TempDir()
	if err := os.Symlink(plugins, filepath.Join(config, "cli-plugins")); err != nil {
		t.Fatal(err)
	}
	create := exec.CommandContext(ctx, b.docker(), "--config", config, "context", "create", "vault-test-context", "--docker", "host="+connection.endpoint.Host)
	if out, err := create.CombinedOutput(); err != nil {
		t.Fatalf("create real Docker context: %v\n%s", err, out)
	}
	t.Setenv("DOCKER_CONFIG", config)
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "vault-test-context")
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), time.Minute)
		defer cleanupCancel()
		if err := removeTestBuilder(cleanupCtx, b); err != nil {
			t.Error(err)
		}
	})
	root := checkout(t, map[string]string{"Dockerfile": "FROM scratch\nCOPY payload /payload\n", "payload": "named context"})
	var tar bytes.Buffer
	if _, err := buildctx.Assemble(root, "Dockerfile", nil, buildctx.Exclusions{}, &tar); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Export(ctx, &tar, Build{Dockerfile: "Dockerfile"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	registered, err := b.registration()
	if err != nil || registered.endpoint != buildContextName {
		t.Fatalf("registered endpoint = %q, want isolated context %q; %v", registered.endpoint, buildContextName, err)
	}
}
