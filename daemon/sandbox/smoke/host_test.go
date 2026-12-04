//go:build sandboxvm

package smoke

import (
	"strings"
	"testing"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
)

// guestEnv is the environment the wrapper composes for a terminal on this
// topic: the node as the guest reaches it, with no topic bearer.
func (s *smoke) guestEnv() map[string]string {
	return vm.GuestEnv(s.host.endpoint, "", "", "xterm-256color", "truecolor", nil)
}

// stepBrowserRequest runs the shipped helper from the actual guest environment
// against the node's guest listener. This node holds no preparation for the
// smoke topic, so it has no topic Vault bearer to accept; the step proves the
// helper is wired, reaches the node and sends the topic credential, and that a
// bearer the node did not mint is refused. Acceptance with a minted bearer is
// TestBrowserHelperReportsAsTheTopicOfItsVaultBearer in daemon/node.
func stepBrowserRequest(t *testing.T, s *smoke) {
	env := s.guestEnv()
	sb := s.sandbox(t)
	const url = "https://example.com/authorize?secret=guest-browser-proof"
	for _, name := range []string{"BROWSER", "GH_BROWSER", "npm_config_browser"} {
		out, err := sb.Shell(s.ctx, `printf %s "$`+name+`"`, microsandbox.WithExecEnv(env))
		if err != nil || out.ExitCode() != 0 || out.Stdout() != vm.LayerBrowser {
			t.Fatalf("guest %s did not name the mounted helper: %v, %v", name, out, err)
		}
	}
	env["DISTRIBUTED_VAULT_TOKEN"] = "vlt_not-minted-by-this-node"
	out, err := sb.Shell(s.ctx, `"$BROWSER" '`+url+`'`, microsandbox.WithExecEnv(env))
	if err != nil {
		t.Fatal(err)
	}
	output := out.Stdout() + out.Stderr()
	if out.ExitCode() == 0 || !strings.Contains(output, "HTTP 401") || strings.Contains(output, "guest-browser-proof") {
		t.Fatalf("unminted guest browser request: status %d, %q", out.ExitCode(), output)
	}
}

// stepDenyRoundTrip is the deny loop: the guest reaches for a host its policy
// does not allow, the fork runtime's observer reports the denial on the
// system log, the manager's reader parses and sums it, and the node's
// ReportDenials hands the topic's aggregate on — a count above zero, nothing
// stubbed.
func stepDenyRoundTrip(t *testing.T, s *smoke) {
	sb := s.sandbox(t)
	// What earlier steps were denied is not this step's evidence: the denial
	// counted is the one provoked here.
	for drained := false; !drained; {
		select {
		case <-s.host.denials:
		default:
			drained = true
		}
	}
	// Repeated: one attempt that dies before the connect — a DNS hiccup on the
	// runner — produces no denial, and the subject is the loop, not a packet.
	provoke := func() {
		if _, err := sb.Exec(s.ctx, "sh", []string{"-c", "wget -T 5 -q -O /dev/null https://example.com || true"}); err != nil {
			t.Fatalf("provoking egress: %v", err)
		}
	}
	provoke()
	deadline := time.After(90 * time.Second)
	again := time.NewTicker(15 * time.Second)
	defer again.Stop()
	for {
		select {
		case <-again.C:
			provoke()
		case r := <-s.host.denials:
			if r.TopicID != smokeTopic {
				t.Fatalf("denials attributed to %q, want %q", r.TopicID, smokeTopic)
			}
			for _, h := range r.Hosts {
				if h.Port == "443" && h.Count > 0 {
					t.Logf("denied %s:%s ×%d", h.Peer, h.Port, h.Count)
					return
				}
			}
		case <-deadline:
			t.Fatal("no denial of the provoked https egress reached ReportDenials")
		}
	}
}
