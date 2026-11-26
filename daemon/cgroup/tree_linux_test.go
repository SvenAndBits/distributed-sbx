package cgroup

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMissingDelegation(t *testing.T) {
	for _, controllers := range []string{"missing", "memory pids\n"} {
		t.Run(controllers, func(t *testing.T) {
			root := t.TempDir()
			if controllers != "missing" {
				if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte(controllers), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			if tree := open(log, root); tree != nil {
				t.Fatal("opened an undelegated tree")
			}
			if text := logs.String(); strings.Count(text, "\n") != 1 || !strings.Contains(text, filepath.Join(root, "cgroup.controllers")) {
				t.Fatalf("expected one reason naming controllers file, got %q", text)
			}
			if _, err := os.Stat(filepath.Join(root, "daemon")); !os.IsNotExist(err) {
				t.Fatalf("created daemon group without delegation: %v", err)
			}
		})
	}
}

// restartedTree is the unit cgroup a service restart left in place, as the
// kernel shows it once the new daemon is in its root: the previous
// instance's cpu controller is still enabled, so the root is a threaded root
// and both children are invalid domains.
func restartedTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"cgroup.controllers":     "cpu memory pids\n",
		"cgroup.subtree_control": "cpu\n",
		"cgroup.type":            "domain threaded\n",
		"daemon/cgroup.type":     "domain invalid\n",
		"daemon/cgroup.procs":    "",
		"daemon/cpu.weight":      "",
		"workloads/cgroup.type":  "domain invalid\n",
		"workloads/cgroup.procs": "",
		"workloads/cpu.weight":   "",
	}
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// The threaded root is left before the daemon moves: a root whose controller
// cannot be disabled fails with the reason, and nothing has moved yet.
func TestRestartedThreadedRootIsLeftBeforeTheMove(t *testing.T) {
	root := restartedTree(t)
	if err := os.Chmod(filepath.Join(root, "cgroup.subtree_control"), 0o400); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	if tree := open(slog.New(slog.NewTextHandler(&logs, nil)), root); tree != nil {
		t.Fatal("opened a threaded root whose controller could not be disabled")
	}
	if text := logs.String(); !strings.Contains(text, "threaded root") || !strings.Contains(text, "disable its cpu controller") {
		t.Fatalf("the failure does not name the threaded root: %q", text)
	}
	if procs, err := os.ReadFile(filepath.Join(root, "daemon", "cgroup.procs")); err != nil || len(procs) != 0 {
		t.Fatalf("the daemon moved before the root was repaired: %q, %v", procs, err)
	}
}

// A group the kernel still reports in another mode after the setup fails
// once, naming the group, its mode and the way out.
func TestOpenRequiresDomainGroups(t *testing.T) {
	root := restartedTree(t)
	var logs bytes.Buffer
	if tree := open(slog.New(slog.NewTextHandler(&logs, nil)), root); tree != nil {
		t.Fatal("opened a tree whose groups are not domains")
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "level=INFO") || !strings.Contains(lines[0], "threaded root left by an earlier instance") {
		t.Fatalf("want the repair named first, got %q", lines)
	}
	if !strings.Contains(lines[1], "level=WARN") || !strings.Contains(lines[1], `cgroup.type \"domain threaded\"`) || !strings.Contains(lines[1], "stop and start the node's service") {
		t.Fatalf("want one warning naming the mode and the remedy, got %q", lines[1])
	}
	if subtree, err := os.ReadFile(filepath.Join(root, "cgroup.subtree_control")); err != nil || string(subtree) != "+cpu" {
		t.Fatalf("the controller was not enabled again after the move: %q, %v", subtree, err)
	}
}
