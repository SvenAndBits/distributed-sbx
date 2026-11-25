package storage

import (
	"errors"
	"os"
	"os/exec"
	"testing"
)

// dirty leaves a real ext4 image the way a killed guest does: the
// needs_recovery feature set and the state not clean, so the journal has to be
// replayed before anything may read or mount it. corrupt additionally breaks an
// inode a replay would have repaired, which is what makes the read-only
// `e2fsck -f -n` refuse the image with exit 4 — the failure that used to end
// every observation, deletion and boot of a force-stopped topic.
func dirty(t *testing.T, path string, corrupt bool) {
	t.Helper()
	commands := []string{"feature needs_recovery", "ssv state 0"}
	if corrupt {
		commands = append(commands, "sif <11> block[0] 999999")
	}
	for _, command := range commands {
		if err := tool(t.Context(), "debugfs", "-w", "-R", command, path); err != nil {
			t.Fatal(err)
		}
	}
	err := exec.CommandContext(t.Context(), "e2fsck", "-f", "-n", path).Run()
	var exit *exec.ExitError
	if corrupt != (errors.As(err, &exit) && exit.ExitCode() == 4) {
		t.Fatalf("e2fsck -f -n on the fixture: %v", err)
	}
}

// TestUncleanDiskIsObservedRecoveredAndDeletable walks a force stop's aftermath:
// the disk is reported rather than refused, nothing attaches it until it is
// repaired into a new artifact, and deleting it never needs it to be readable.
func TestUncleanDiskIsObservedRecoveredAndDeletable(t *testing.T) {
	s, token, r := testStore(t)
	volume := pathOf(t, s, r.Volumes)
	dirty(t, volume, false)

	observed, err := s.Observe(t.Context(), token.Topic)
	if err != nil {
		t.Fatalf("observing an unclean disk: %v", err)
	}
	if !observed.Volumes.NeedsRecovery || observed.Volumes.Filesystem != nil {
		t.Fatalf("volume observation = %+v", observed.Volumes)
	}
	if observed.Volumes.HostAllocatedBytes == 0 {
		t.Fatal("host allocation of an unclean disk is unknown")
	}
	if observed.Working.NeedsRecovery || observed.Working.Filesystem == nil {
		t.Fatalf("clean working disk reported as dirty: %+v", observed.Working)
	}

	if _, err := s.Ensure(t.Context(), token, Capacities{testCapacity, testCapacity}, false); !errors.Is(err, ErrRecovery) {
		t.Fatalf("Ensure over an unclean disk: %v", err)
	}
	if _, err := s.Activate(t.Context(), token); !errors.Is(err, ErrRecovery) {
		t.Fatalf("Activate over an unclean disk: %v", err)
	}

	recovered, err := s.RecoverFilesystem(t.Context(), Stopped{token, true}, Volumes)
	if err != nil {
		t.Fatalf("recovering the volume disk: %v", err)
	}
	if recovered.Volumes.ID == r.Volumes.ID {
		t.Fatal("recovery repaired the retained artifact in place")
	}
	if _, err := os.Stat(volume); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the unclean artifact survived publication: %v", err)
	}
	observed, err = s.Observe(t.Context(), token.Topic)
	if err != nil {
		t.Fatal(err)
	}
	if observed.Volumes.NeedsRecovery || observed.Volumes.Filesystem.CapacityBytes != testCapacity {
		t.Fatalf("recovered observation = %+v", observed.Volumes)
	}
	if _, err := s.Ensure(t.Context(), token, Capacities{testCapacity, testCapacity}, false); err != nil {
		t.Fatalf("Ensure after recovery: %v", err)
	}

	// Deletion reads the manifest, not the filesystem: a disk nobody can check
	// is still the disk this topic owns, and Delete Docker data removes it.
	repaired := pathOf(t, s, recovered.Volumes)
	working := pathOf(t, s, recovered.Working)
	dirty(t, repaired, true)
	dirty(t, working, true)
	if _, err := s.Observe(t.Context(), token.Topic); err != nil {
		t.Fatalf("observing an unreadable disk: %v", err)
	}
	if err := s.Purge(t.Context(), Stopped{token, true}); err != nil {
		t.Fatalf("purging unclean disks: %v", err)
	}
	for _, path := range []string{repaired, working} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s survived the purge: %v", path, err)
		}
	}
}
