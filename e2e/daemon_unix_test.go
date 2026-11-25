//go:build linux || darwin

package e2e_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// daemonEnvironment keeps native setup and discovery inside this fixture, even
// when the operator exports XDG directories. Explicit fixture settings and proof
// credentials are applied last by callers.
func daemonEnvironment(t *testing.T, home string) []string {
	t.Helper()
	share, err := filepath.Abs(filepath.Join("..", "bin", "share", "distributed"))
	if err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "OPENCODE_CONFIG_DIR", "OPENCODE_CONFIG", "OPENCODE_CONFIG_CONTENT", "OPENCODE_DB":
			// Fixture isolation: native overrides bypass HOME and XDG stores,
			// including the private service settings that Locate reads.
			continue
		}
		env = append(env, entry)
	}
	return append(
		env,
		"HOME="+home,
		"CLAUDE_CONFIG_DIR="+filepath.Join(home, ".claude"),
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"),
		"XDG_DATA_HOME="+filepath.Join(home, "data"),
		"XDG_STATE_HOME="+filepath.Join(home, "state"),
		"XDG_CACHE_HOME="+filepath.Join(home, "cache"),
		"DISTRIBUTED_SHARE_DIR="+share,
		"DISTRIBUTED_OPENCODE_INSTALL_CONFIG_DIR="+filepath.Join(home, "config", "opencode"),
	)
}

type relayOutput struct {
	mu      sync.Mutex
	buffer  bytes.Buffer
	match   *regexp.Regexp
	ready   chan string
	once    sync.Once
	changed chan struct{}
}

func (s *relayOutput) Write(data []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.buffer.Write(data)
	if found := s.match.FindStringSubmatch(s.buffer.String()); found != nil {
		s.once.Do(func() { s.ready <- found[1] })
	}
	select {
	case s.changed <- struct{}{}:
	default:
		// Notifications coalesce; waitFor checks the complete retained output.
	}
	return n, err
}

func daemonWithOutput(t *testing.T, home, binary string, match *regexp.Regexp, env []string, args ...string) (string, func(), *relayOutput) {
	t.Helper()
	output := &relayOutput{match: match, ready: make(chan string, 1), changed: make(chan struct{}, 1)}
	// Testing cancels t.Context before cleanup callbacks. Cleanup owns the
	// interrupt and Wait so the daemon can join its children before TempDir removal.
	cmd := exec.CommandContext(context.WithoutCancel(t.Context()), binary, args...)
	cmd.Env = append(daemonEnvironment(t, home), env...)
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- cmd.Wait() }()
	stop := sync.OnceFunc(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case err := <-finished:
			if err != nil {
				t.Errorf("%s did not stop cleanly: %v", binary, err)
			}
		case <-time.After(patience):
			_ = cmd.Process.Kill()
			err := <-finished
			t.Errorf("%s did not stop within %s; process wait: %v", binary, patience, err)
		}
		if t.Failed() {
			output.mu.Lock()
			t.Logf("%s output:\n%s", binary, output.buffer.String())
			output.mu.Unlock()
		}
	})
	t.Cleanup(stop)
	select {
	case found := <-output.ready:
		return found, stop, output
	case err := <-finished:
		finished <- err
		output.mu.Lock()
		said := output.buffer.String()
		output.mu.Unlock()
		t.Fatalf("%s exited before readiness: %v\n%s", binary, err, said)
	case <-time.After(ready):
		output.mu.Lock()
		said := output.buffer.String()
		output.mu.Unlock()
		t.Fatalf("%s did not announce readiness:\n%s", binary, said)
	}
	return "", stop, output
}
