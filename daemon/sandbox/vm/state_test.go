package vm

import "testing"

func TestStateOfStatus(t *testing.T) {
	for status, want := range map[string]State{
		"running":  StateRunning,
		"draining": StateRunning,
		"stopped":  StateStopped,
		"crashed":  StateStopped,
		"paused":   StateStopped,
	} {
		got, err := stateOfStatus(status)
		if err != nil {
			t.Errorf("stateOfStatus(%q): %v", status, err)
			continue
		}
		if got != want {
			t.Errorf("stateOfStatus(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestStateOfStatusRefusesAStatusItDoesNotKnow(t *testing.T) {
	// The alternative is calling a status nobody has read "stopped", which is
	// how a VM holding a machine's memory becomes invisible.
	if _, err := stateOfStatus("hibernating"); err == nil {
		t.Fatal("stateOfStatus of an unknown status = no error, want one")
	}
}
