package storage

import (
	"errors"
	"testing"
)

func TestSpaceErrorNamesReservationParts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		parts parts
		want  string
	}{
		{
			name:  "every part",
			parts: parts{reserve: 5 * uint64(GiB), roots: 40 * uint64(GiB), adding: 8 * uint64(GiB), active: 8 * uint64(GiB)},
			want:  "insufficient host space for storage reservation: need 61.0 GiB (Docker storage reserve 5.0 GiB, runtime VM reservations 40.0 GiB, requested Docker disk 8.0 GiB, Docker disks of running topics 8.0 GiB), available 43.5 GiB",
		},
		{
			// Activation and runtime-only boots request no Docker disk.
			name:  "zero parts left out",
			parts: parts{reserve: 5 * uint64(GiB), roots: 48 * uint64(GiB), active: 8 * uint64(GiB)},
			want:  "insufficient host space for storage reservation: need 61.0 GiB (Docker storage reserve 5.0 GiB, runtime VM reservations 48.0 GiB, Docker disks of running topics 8.0 GiB), available 43.5 GiB",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := spaceError(65498251264, 46729056256, tc.parts)
			if !errors.Is(err, ErrSpace) {
				t.Fatalf("not ErrSpace: %v", err)
			}
			if err.Error() != tc.want {
				t.Fatalf("got  %q\nwant %q", err, tc.want)
			}
		})
	}
}
