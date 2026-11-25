package logging

import (
	"log/slog"
	"testing"
)

// Not parallel: the level is process-wide state, put back afterwards so the
// order tests run in does not matter.
func TestSetupHonoursTheLevel(t *testing.T) {
	t.Cleanup(func() { slog.SetLogLoggerLevel(slog.LevelInfo) })

	if err := Setup("debug"); err != nil {
		t.Fatalf("Setup(debug) = %v", err)
	}
	if !slog.Default().Enabled(t.Context(), slog.LevelDebug) {
		t.Error("debug lines are still off after Setup(debug)")
	}

	if err := Setup("warn"); err != nil {
		t.Fatalf("Setup(warn) = %v", err)
	}
	if slog.Default().Enabled(t.Context(), slog.LevelInfo) {
		t.Error("info lines are still on after Setup(warn)")
	}
	if !slog.Default().Enabled(t.Context(), slog.LevelWarn) {
		t.Error("warn lines are off after Setup(warn)")
	}
}

func TestSetupRefusesNonsense(t *testing.T) {
	if err := Setup("chatty"); err == nil {
		t.Fatal("Setup(chatty) accepted a level that is not one")
	}
	// slog's own parser would take this offset form; the documented contract is
	// exactly four words, and what is accepted must match what is documented.
	if err := Setup("warn+2"); err == nil {
		t.Fatal("Setup(warn+2) accepted a level outside the documented four")
	}
}
