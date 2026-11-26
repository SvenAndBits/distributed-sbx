package storage

import (
	"errors"
	"testing"
)

func TestSpaceErrorNamesReservationParts(t *testing.T) {
	err := spaceError(65498251264, 46729056256, parts{reserve: 5 * uint64(GiB), roots: 40 * uint64(GiB), adding: 8 * uint64(GiB), active: 8 * uint64(GiB)})
	if !errors.Is(err, ErrSpace) {
		t.Fatalf("not ErrSpace: %v", err)
	}
	const want = "insufficient host space for storage reservation: need 61.0 GiB (Docker storage reserve 5.0 GiB, root disks 40.0 GiB, new Docker disk 8.0 GiB, Docker working data and volumes of running topics 8.0 GiB), available 43.5 GiB"
	if err.Error() != want {
		t.Fatalf("got  %q\nwant %q", err, want)
	}
}
