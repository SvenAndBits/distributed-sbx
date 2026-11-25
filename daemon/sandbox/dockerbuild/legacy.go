package dockerbuild

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// legacyBuilders are the single shared builders this package created before
// every project got one of its own: the name the node wired, and the name
// this package defaulted to. Nothing builds through either any more, and a
// builder nobody uses is a container plus up to 10 GiB of BuildKit cache
// sitting on the operator's machine forever.
var legacyBuilders = []string{"distributed-node", "distributed-builder"}

// RemoveLegacyBuilders takes those builders and their caches off the machine,
// and removes the state directory they were registered in. A node that finds
// no registration does nothing, so this is a no-op on every start after the
// first — and on a machine that never built a project Dockerfile.
//
// Best effort by contract, and the caller bounds the context: a node whose
// Docker is missing or not answering starts and serves exactly as before,
// and tries again next time. The caller logs.
func (b *Builder) RemoveLegacyBuilders(ctx context.Context) error {
	legacyState := filepath.Join(b.StateDir, "buildx")
	if _, err := os.Stat(filepath.Join(legacyState, "instances")); err != nil {
		return nil // No shared builder was ever registered here.
	}
	if err := b.Available(); err != nil {
		return err
	}
	config, err := b.isolatedDockerConfig(nil)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(config) }()
	connection, err := b.currentConnection(ctx)
	if err != nil {
		return err
	}
	if err := connection.install(config); err != nil {
		return err
	}

	for _, name := range legacyBuilders {
		if _, err := os.Stat(filepath.Join(legacyState, "instances", name)); err != nil {
			continue
		}
		var out bytes.Buffer
		remove := exec.CommandContext(ctx, b.docker(), "buildx", "rm", "--force", name)
		remove.Env = append(
			os.Environ(),
			"DOCKER_CONFIG="+config,
			"BUILDX_CONFIG="+legacyState,
			"DOCKER_CONTEXT="+buildContextName,
		)
		remove.Stdout, remove.Stderr = &out, &out
		if err := remove.Run(); err != nil {
			return fmt.Errorf("remove the shared project builder %s: %w\n%s", name, err, out.String())
		}
	}
	// The registration directory and the config beside it described the
	// shared builder alone; per-project state lives elsewhere.
	if err := os.RemoveAll(legacyState); err != nil {
		return fmt.Errorf("remove the shared project builder's state: %w", err)
	}
	if err := os.Remove(filepath.Join(b.StateDir, "buildkitd.toml")); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove the shared project builder's config: %w", err)
	}
	return nil
}
