package hublink_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
)

// The hub was reset, and this node still holds the credential the old one
// issued.
//
// Until now that was terminal: a refusal stops the link for good, and the
// enrollment token sitting in the same configuration was never reached, because
// it is only presented by a node with no credential at all. So a node whose hub
// had been reset could never enrol again however many tokens it was given, and
// the only way back was to delete a file on the machine by hand.
func TestARefusedCredentialFallsBackToTheToken(t *testing.T) {
	h := newHub(t, &hub{
		refuses: func(secret string) websocket.StatusCode {
			if strings.HasPrefix(secret, "ndc_") {
				return 4401
			}

			return 0
		},
	})
	l := link(t, h, "enr_fresh")

	if err := hublink.SaveCredentials(l.CredentialPath, hublink.Credentials{
		Hub:        h.URL,
		NodeID:     "nod_forgotten",
		Credential: "ndc_forgotten",
	}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	cancel, stopped := run(t, l)
	seen := h.awaitConnections(t, 2)
	// Waited for while the node is still running, because the node is what
	// writes it: the second connection is recorded before the enrollment
	// response is written, so stopping on the count and reading afterwards is
	// reading a file whose author was cancelled on the way to it.
	saved := awaitCredentials(t, l.CredentialPath, "ndc_forgotten")
	cancel()
	_ = stopped()

	if seen[0].secret != "ndc_forgotten" {
		t.Errorf("first secret = %q, want the credential this machine holds", seen[0].secret)
	}
	if seen[1].secret != "enr_fresh" {
		t.Errorf("second secret = %q, want the enrollment token", seen[1].secret)
	}

	if saved.Credential != "ndc_issued" || saved.NodeID != "nod_test" {
		t.Errorf("credentials = %+v, want the identity the hub just issued", saved)
	}
}

// A node with no token has nothing to fall back to — but that is a node waiting
// to be enrolled, not one that is finished. Enrolling the machine again is
// exactly the repair, and what it leaves behind is a credential this link
// re-reads on its next attempt.
func TestARefusedCredentialWithNoTokenWaitsForAFreshOne(t *testing.T) {
	h := newHub(t, &hub{
		refuses: func(secret string) websocket.StatusCode {
			if secret == "ndc_forgotten" {
				return 4401
			}

			return 0
		},
	})
	l := link(t, h, "")

	if err := hublink.SaveCredentials(l.CredentialPath, hublink.Credentials{
		Hub:        h.URL,
		NodeID:     "nod_forgotten",
		Credential: "ndc_forgotten",
	}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	cancel, stopped := run(t, l)
	h.awaitSecret(t, "ndc_forgotten")

	// The operator enrols the machine again while the daemon is still running.
	if err := hublink.SaveCredentials(l.CredentialPath, hublink.Credentials{
		Hub:        h.URL,
		NodeID:     "nod_test",
		Credential: "ndc_issued",
	}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	h.awaitSecret(t, "ndc_issued")
	cancel()
	_ = stopped()
}

// A credential the hub still recognises is the whole point of holding one: the
// token beside it stays unspent, so re-running an enrollment on a machine the
// hub already knows does not leave a second node behind.
func TestAGoodCredentialIsPresentedAndTheTokenIsNotSpent(t *testing.T) {
	h := newHub(t, &hub{})
	l := link(t, h, "enr_unspent")

	if err := hublink.SaveCredentials(l.CredentialPath, hublink.Credentials{
		Hub:        h.URL,
		NodeID:     "nod_test",
		Credential: "ndc_issued",
	}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	cancel, stopped := run(t, l)
	seen := h.awaitConnections(t, 2)
	cancel()
	_ = stopped()

	for i, connection := range seen[:2] {
		if connection.secret != "ndc_issued" {
			t.Errorf("secret %d = %q, want the credential every time", i, connection.secret)
		}
	}
}

// The fallback is for a hub that would not take the credential, not for a
// session that ended badly.
//
// A close code arriving in the middle of a working tunnel used to read the same
// way, because the same wrapper marks refusals on both sides of the handshake —
// so a node whose session was cut off would have spent an enrollment token and
// come back as a second node, with none of the first one's topics. This hub does
// not send one there, deliberately, but the fallback should be no wider than the
// case it exists for.
func TestARefusalAfterTheHandshakeDoesNotSpendTheToken(t *testing.T) {
	h := newHub(t, &hub{
		after: func(_ *testing.T, _ context.Context, ws *websocket.Conn, _ int) {
			// Enrolled, and then told to go away mid-session.
			_ = ws.Close(4401, "not now")
		},
	})
	l := link(t, h, "enr_unspent")

	if err := hublink.SaveCredentials(l.CredentialPath, hublink.Credentials{
		Hub:        h.URL,
		NodeID:     "nod_test",
		Credential: "ndc_issued",
	}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	_, stopped := run(t, l)

	if err := stopped(); !errors.Is(err, hublink.ErrRefused) {
		t.Fatalf("Run() = %v, want ErrRefused", err)
	}

	// One connection, with the credential. A second one carrying the token is
	// the failure this is about.
	seen := h.connections()
	if len(seen) != 1 {
		t.Fatalf("the hub saw %d connections, want 1", len(seen))
	}
	if seen[0].secret != "ndc_issued" {
		t.Errorf("secret = %q, want the credential", seen[0].secret)
	}
}
