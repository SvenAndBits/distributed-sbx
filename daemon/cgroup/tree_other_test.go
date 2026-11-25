//go:build !linux

package cgroup

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestUnsupportedPlatform(t *testing.T) {
	var logs bytes.Buffer
	if tree := Open(slog.New(slog.NewTextHandler(&logs, nil))); tree != nil {
		t.Fatal("opened a cgroup tree outside Linux")
	}
	if text := logs.String(); strings.Count(text, "\n") != 1 || !strings.Contains(text, "requires Linux") {
		t.Fatalf("expected one unsupported-platform reason, got %q", text)
	}
}
