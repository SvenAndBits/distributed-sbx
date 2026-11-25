// Package claudecredentials provides Claude Code's native macOS credential access.
// It does not select a plaintext fallback on unsupported platforms or builds.
package claudecredentials

import "fmt"

// Provider documents are small. Bound native allocations independently of usage HTTP responses.
const maxDocumentBytes = 1 << 20

type Failure string

const (
	Missing            Failure = "missing"
	Denied             Failure = "denied"
	Locked             Failure = "locked"
	Malformed          Failure = "malformed"
	UnsupportedBuild   Failure = "unsupported-build"
	UnsupportedProfile Failure = "unsupported-profile"
	Unavailable        Failure = "unavailable"
	Conflict           Failure = "conflict"
	InvalidRequest     Failure = "invalid-request"
)

// Error deliberately carries no item name, path, payload or underlying parser error.
type Error struct {
	Kind     Failure
	Status   int
	ExitCode int
}

func (e *Error) Error() string {
	if e.ExitCode != 0 {
		return fmt.Sprintf("Claude Keychain: %s (security exit %d)", e.Kind, e.ExitCode)
	}
	return fmt.Sprintf("Claude Keychain: %s (macOS status %d)", e.Kind, e.Status)
}
