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
