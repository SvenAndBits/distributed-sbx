package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFleetApprovalConfiguredLifetime(t *testing.T) {
	t.Parallel()
	const lifetime = 10 * time.Second
	now := epoch
	path := freshDatabase(t)
	s, err := openTestWithClock(t.Context(), path, testCipher(t), func() time.Time { return now }, lifetime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	f := fleetSigningOn(t, s, &now)
	pending := f.pending(t)
	if pending.Deadline != Stamp(now.Add(lifetime)) {
		t.Fatalf("deadline = %s, want %s", pending.Deadline, Stamp(now.Add(lifetime)))
	}
	now = now.Add(lifetime - time.Millisecond)
	requests, err := s.FleetRequests(t.Context())
	if err != nil || len(requests) != 1 {
		t.Fatalf("request before deadline: %v %v", requests, err)
	}
	now = now.Add(time.Millisecond)
	if err := s.DecideFleetRequest(t.Context(), f.authority, pending.ID, "once", fleetSigningLive); !errors.Is(err, ErrFleetRequestGone) {
		t.Fatalf("decision at configured deadline: %v", err)
	}
	requests, err = s.FleetRequests(t.Context())
	if err != nil || len(requests) != 0 {
		t.Fatalf("requests at deadline: %v %v", requests, err)
	}
}

func TestFleetApprovalLifetimeRejectsInvalidStoreOptions(t *testing.T) {
	t.Parallel()
	for _, lifetime := range []time.Duration{0, -time.Second, 91 * time.Second} {
		t.Run(lifetime.String(), func(t *testing.T) {
			path := freshDatabase(t)
			s, err := openTest(t.Context(), path, nil, lifetime)
			if s != nil {
				_ = s.Close()
				t.Fatal("invalid lifetime opened a store")
			}
			if err == nil || !strings.Contains(err.Error(), "must be positive and at most 1m30s") {
				t.Fatalf("invalid lifetime: %v", err)
			}
		})
	}
}
