package cgroup

import (
	"errors"
	"os"
	"testing"
)

func TestCloseReleasesDirectory(t *testing.T) {
	f, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree := &Tree{workloads: f}
	if err := tree.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("workloads descriptor remains open: %v", err)
	}
}
