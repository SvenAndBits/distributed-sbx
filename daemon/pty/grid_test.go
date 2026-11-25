package pty

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/vt"
)

// The daemon decides what a terminal screen is; the browser has to arrive at
// the same answer. These are two independent VT implementations, so the only
// honest way to know they agree is to run real harness output through both and
// diff the result.
//
// This half writes the goldens: for each recording in testdata/terminal, the
// grid the daemon's emulator produces, and the snapshot it would send a client.
// hub/lib/grid.test.ts replays the same recordings through @xterm/headless and
// checks it lands on the same grid — both from the raw bytes and from the
// snapshot.
//
// Refresh them with `make golden` after changing the emulator or the snapshot
// renderer. Recordings themselves are made by hand with cmd/recordterm.

const (
	fixtureDir = "../../testdata/terminal"

	// Recordings are made at this size, and replayed at it on both sides.
	fixtureCols = 100
	fixtureRows = 30
)

func fixtures(t *testing.T) []string {
	t.Helper()

	matches, err := filepath.Glob(filepath.Join(fixtureDir, "*.raw"))
	if err != nil {
		t.Fatalf("glob fixtures: %v", err)
	}
	if len(matches) == 0 {
		t.Fatal("no recordings in " + fixtureDir)
	}

	names := make([]string, len(matches))
	for i, path := range matches {
		names[i] = strings.TrimSuffix(filepath.Base(path), ".raw")
	}

	return names
}

// screenOf replays a recording through a screen at the fixture size.
func screenOf(t *testing.T, name string) *screen {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(fixtureDir, name+".raw"))
	if err != nil {
		t.Fatalf("read recording: %v", err)
	}

	s := newScreen(fixtureCols, fixtureRows)
	s.write(raw)

	return s
}

func encodeGrid(t *testing.T, grid Grid) []byte {
	t.Helper()

	encoded, err := json.MarshalIndent(grid, "", "  ")
	if err != nil {
		t.Fatalf("encode grid: %v", err)
	}

	return append(encoded, '\n')
}

func TestGoldenGridsMatch(t *testing.T) {
	update := os.Getenv("UPDATE_GOLDEN") != ""

	for _, name := range fixtures(t) {
		t.Run(name, func(t *testing.T) {
			s := screenOf(t, name)
			grid := encodeGrid(t, GridOf(s.emu))
			snapshot := []byte(s.snapshot())

			gridPath := filepath.Join(fixtureDir, name+".grid.json")
			snapshotPath := filepath.Join(fixtureDir, name+".snapshot.ansi")

			if update {
				if err := os.WriteFile(gridPath, grid, 0o644); err != nil { //nolint:gosec // a fixture is not a secret
					t.Fatalf("write grid golden: %v", err)
				}
				if err := os.WriteFile(snapshotPath, snapshot, 0o644); err != nil { //nolint:gosec // a fixture is not a secret
					t.Fatalf("write snapshot golden: %v", err)
				}
				return
			}

			assertFileMatches(t, gridPath, grid)
			assertFileMatches(t, snapshotPath, snapshot)
		})
	}
}

func assertFileMatches(t *testing.T, path string, want []byte) {
	t.Helper()

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run `make golden`): %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("%s is stale; run `make golden`", path)
	}
}

// TestSnapshotsReproduceEveryRecordedScreen is the Go half of the fidelity
// check: the snapshot must land on the same grid as the recording it came from.
// The hub's test then proves xterm.js lands there too.
func TestSnapshotsReproduceEveryRecordedScreen(t *testing.T) {
	for _, name := range fixtures(t) {
		t.Run(name, func(t *testing.T) {
			s := screenOf(t, name)

			fresh := vt.NewEmulator(fixtureCols, fixtureRows)
			if _, err := fresh.Write([]byte(s.snapshot())); err != nil {
				t.Fatalf("replay snapshot: %v", err)
			}

			want, got := GridOf(s.emu), GridOf(fresh)
			if want.Cols != got.Cols || want.Rows != got.Rows {
				t.Fatalf("size = %dx%d, want %dx%d", got.Cols, got.Rows, want.Cols, want.Rows)
			}

			for y := range want.Lines {
				if diff := diffLine(want.Lines[y], got.Lines[y]); diff != "" {
					t.Errorf("line %d: %s", y, diff)
				}
			}
		})
	}
}

func diffLine(want, got Line) string {
	if want.Text != got.Text {
		return "text\n want: " + want.Text + "\n  got: " + got.Text
	}
	if len(want.Runs) != len(got.Runs) {
		return "run count differs"
	}
	for i := range want.Runs {
		if want.Runs[i] != got.Runs[i] {
			return fmt.Sprintf("run %d: %+v != %+v", i, want.Runs[i], got.Runs[i])
		}
	}
	return ""
}
