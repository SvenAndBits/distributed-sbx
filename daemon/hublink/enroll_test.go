package hublink_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
)

// Enrollment is the handshake without the daemon: no port bound, no tunnel
// served, and one file written. These run against the same real WebSocket hub
// the link tests do.

func enrollment(t *testing.T, h *hub, token string) hublink.Enrollment {
	t.Helper()

	return hublink.Enrollment{
		Hub:            h.URL,
		Token:          token,
		CredentialPath: filepath.Join(t.TempDir(), "credentials.json"),
		Describe:       described,
	}
}

func TestEnrollingWritesTheCredentialAndNothingElse(t *testing.T) {
	h := newHub(t, &hub{})
	e := enrollment(t, h, "enr_first")

	earned, err := e.Run(t.Context())
	if err != nil {
		t.Fatalf("Run() = %v", err)
	}

	if earned.NodeID != "nod_test" || earned.Credential != "ndc_issued" {
		t.Errorf("earned = %+v, want the identity the hub issued", earned)
	}

	saved, err := hublink.LoadCredentials(e.CredentialPath)
	if err != nil {
		t.Fatalf("load credentials: %v", err)
	}
	if saved != earned {
		t.Errorf("saved = %+v, want %+v", saved, earned)
	}
	if saved.Hub != h.URL {
		t.Errorf("saved hub = %q, want %q", saved.Hub, h.URL)
	}

	seen := h.connections()
	if len(seen) != 1 {
		t.Fatalf("the hub saw %d connections, want exactly 1", len(seen))
	}
	if seen[0].secret != "enr_first" {
		t.Errorf("secret = %q, want the enrollment token", seen[0].secret)
	}
	if seen[0].described.Name != described.Name {
		t.Errorf("described = %+v, want this machine", seen[0].described)
	}
}

// Re-enrolling a machine the hub still knows keeps the node it already is —
// which is what keeps the operator's topics attached to something that will
// reconnect — and leaves the token unspent.
func TestReEnrollingPresentsTheCredentialFirst(t *testing.T) {
	h := newHub(t, &hub{})
	e := enrollment(t, h, "enr_unspent")

	if err := hublink.SaveCredentials(e.CredentialPath, hublink.Credentials{
		Hub:        h.URL,
		NodeID:     "nod_test",
		Credential: "ndc_issued",
	}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	if _, err := e.Run(t.Context()); err != nil {
		t.Fatalf("Run() = %v", err)
	}

	seen := h.connections()
	if len(seen) != 1 || seen[0].secret != "ndc_issued" {
		t.Fatalf("connections = %+v, want one with the credential", seen)
	}
}

func TestEnrollingFallsBackToTheTokenWhenTheHubHasForgottenThisNode(t *testing.T) {
	h := newHub(t, &hub{
		refuses: func(secret string) websocket.StatusCode {
			if strings.HasPrefix(secret, "ndc_") {
				return 4401
			}

			return 0
		},
	})
	e := enrollment(t, h, "enr_fresh")

	if err := hublink.SaveCredentials(e.CredentialPath, hublink.Credentials{
		Hub:        h.URL,
		NodeID:     "nod_forgotten",
		Credential: "ndc_forgotten",
	}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	earned, err := e.Run(t.Context())
	if err != nil {
		t.Fatalf("Run() = %v", err)
	}
	if earned.NodeID != "nod_test" {
		t.Errorf("earned = %+v, want the identity the token bought", earned)
	}

	seen := h.connections()
	if len(seen) != 2 {
		t.Fatalf("the hub saw %d connections, want 2", len(seen))
	}
	if seen[0].secret != "ndc_forgotten" || seen[1].secret != "enr_fresh" {
		t.Errorf("secrets = %q then %q, want the credential then the token",
			seen[0].secret, seen[1].secret)
	}
}

// --new-identity is the operator asking for a second node on purpose, which is
// the only way to get one: everything else about this command is arranged so
// that a machine keeps the identity it has.
func TestANewIdentityIgnoresTheCredentialThisMachineHolds(t *testing.T) {
	h := newHub(t, &hub{})
	e := enrollment(t, h, "enr_second")
	e.NewIdentity = true

	if err := hublink.SaveCredentials(e.CredentialPath, hublink.Credentials{
		Hub:        h.URL,
		NodeID:     "nod_test",
		Credential: "ndc_issued",
	}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	if _, err := e.Run(t.Context()); err != nil {
		t.Fatalf("Run() = %v", err)
	}

	seen := h.connections()
	if len(seen) != 1 || seen[0].secret != "enr_second" {
		t.Fatalf("connections = %+v, want one with the token", seen)
	}
}

func TestEnrollingWithNothingToPresentSaysSo(t *testing.T) {
	h := newHub(t, &hub{})

	_, err := enrollment(t, h, "").Run(t.Context())
	if !errors.Is(err, hublink.ErrNoSecret) {
		t.Fatalf("Run() = %v, want ErrNoSecret", err)
	}
	if got := len(h.connections()); got != 0 {
		t.Errorf("the hub saw %d connections, want none", got)
	}
}

// A refusal with no token behind it is the operator's problem to fix, and has to
// arrive as one rather than as a credential file quietly left alone.
func TestARefusedEnrollmentIsReported(t *testing.T) {
	h := newHub(t, &hub{refuse: 4401})

	_, err := enrollment(t, h, "enr_spent").Run(t.Context())
	if !errors.Is(err, hublink.ErrRefused) {
		t.Fatalf("Run() = %v, want ErrRefused", err)
	}
}
