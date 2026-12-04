package node

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// TestGuestListenerAllow pins how the guest-reachable endpoint becomes the egress
// allowlist entry that lets a VM reach it. The firewall matches on host and port,
// so the scheme is dropped and what is left is `host:port` — which sandbox's own
// SplitHost, the reader that compiles the allowlist into firewall rules, then
// splits back into the destination and port. A wrong entry here is a VM that can
// route to the node but is denied by policy, which is the exact failure this
// slice exists to prevent.
func TestGuestListenerAllow(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		endpoint  string
		wantAllow string
		wantHost  string
		wantPort  string
	}{
		{
			name:      "the runtime's host alias",
			endpoint:  "http://host.microsandbox.internal:41234",
			wantAllow: "host.microsandbox.internal:41234",
			wantHost:  "host.microsandbox.internal",
			wantPort:  "41234",
		},
		{
			// A node with no guest listener adds no rule rather than a malformed one.
			name:      "no endpoint",
			endpoint:  "",
			wantAllow: "",
		},
		{
			name:      "not a URL",
			endpoint:  "::::not-a-url",
			wantAllow: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := guestListenerAllow(tc.endpoint)
			if got != tc.wantAllow {
				t.Fatalf("guestListenerAllow(%q) = %q, want %q", tc.endpoint, got, tc.wantAllow)
			}
			if tc.wantAllow == "" {
				return
			}
			// The allowlist reader has to split it into the same destination and
			// port the firewall rule needs, or the rule allows the wrong thing.
			host, port := sandbox.SplitHost(got)
			if host != tc.wantHost || port != tc.wantPort {
				t.Fatalf("SplitHost(%q) = (%q, %q), want (%q, %q)",
					got, host, port, tc.wantHost, tc.wantPort)
			}
		})
	}
}

// TestPrepOutputTailAccumulates pins the create dialog's output panel: the node
// reports a phase's output in whatever chunks the guest happens to write, and
// what the operator was promised is the last 4 KiB of the *command* — not the
// last write. Each new fine phase starts the tail again, because the previous
// setup command's last bytes under the next command's header would be a lie.
func TestPrepOutputTailAccumulates(t *testing.T) {
	t.Parallel()

	n := &Node{prep: map[string]*sandboxPrep{}}
	preparation := &sandboxPrep{status: prepPreparing}
	n.prep["topic"] = preparation

	n.setPrepPhase("topic", preparation, protocol.PhaseRunningSetup, "setup 1/2: build", "")
	n.setPrepPhase("topic", preparation, protocol.PhaseRunningSetup, "setup 1/2: build", "one\n")
	n.setPrepPhase("topic", preparation, protocol.PhaseRunningSetup, "setup 1/2: build", "two\n")
	if preparation.output != "one\ntwo\n" {
		t.Fatalf("output = %q, want the two chunks accumulated", preparation.output)
	}

	// Past the bound, only the end survives, and it survives exactly.
	n.setPrepPhase("topic", preparation, protocol.PhaseRunningSetup, "setup 1/2: build",
		strings.Repeat("x", prepOutputTail)+"tail")
	if len(preparation.output) != prepOutputTail {
		t.Fatalf("len(output) = %d, want %d", len(preparation.output), prepOutputTail)
	}
	if !strings.HasSuffix(preparation.output, "tail") {
		t.Fatalf("output does not end in the newest bytes: %q", preparation.output[:32])
	}

	// A new command is a new tail.
	n.setPrepPhase("topic", preparation, protocol.PhaseRunningSetup, "setup 2/2: test", "")
	if preparation.output != "" {
		t.Fatalf("output = %q, want empty at a new phase", preparation.output)
	}
	n.setPrepPhase("topic", preparation, protocol.PhaseRunningSetup, "setup 2/2: test", "fresh")
	if preparation.output != "fresh" {
		t.Fatalf("output = %q, want the new phase's own output", preparation.output)
	}

	// A report for a preparation that has been replaced — a hard reset does
	// this — writes nothing at all.
	replaced := &sandboxPrep{status: prepPreparing}
	n.prep["topic"] = replaced
	n.setPrepPhase("topic", preparation, protocol.PhaseCloning, "cloning", "stale")
	if replaced.output != "" || replaced.phase != "" {
		t.Fatalf("stale report reached the new preparation: %+v", replaced)
	}
}

// SBX-04.5: what a project Dockerfile build may never see, and what it may.
//
// Every path `env.files` and `secrets.sources` name is forced out, so a build
// cannot copy the node's own inputs into an image an operator may push.
// `host.expose` is not: it names ordinary project input the project chose to
// let the guest read, and forcing it out would break builds over a guarantee
// nobody asked for. `.git` is buildctx's own and is not composed here.
func TestForcedExclusionsDenyTheNodesInputsAndNotTheProjects(t *testing.T) {
	t.Parallel()

	cfg := &sandbox.Config{}
	cfg.Env.Files = []sandbox.EnvFile{{Path: ".env"}, {Path: "config/local.env", Optional: true}}
	cfg.Secrets.Sources = []string{".env.secrets"}
	cfg.Host.Expose = []string{"fixtures", "docs/schema.json"}

	exclusions := forcedExclusions(cfg)

	for _, denied := range []string{".env", "config/local.env", ".env.secrets"} {
		if !slices.Contains(exclusions.Files, denied) {
			t.Errorf("a build could copy %q, which is the node's own input: %v", denied, exclusions.Files)
		}
	}
	for _, allowed := range []string{"fixtures", "docs/schema.json"} {
		if slices.Contains(exclusions.Files, allowed) || slices.Contains(exclusions.Dirs, allowed) {
			t.Errorf("host.expose path %q was forced out of the build context: %+v", allowed, exclusions)
		}
	}
}

// Which preparation a deletion is allowed to cancel.
//
// `CleanupTopic` cancels before it contends for the topic's operation lock, so
// that a deletion does not sit through the build it is deleting — but that cancel
// runs ahead of the fence that refuses a stale command, and a stale command must
// leave the machine exactly as it found it. Two conditions decide it, and both are
// checked here because neither is observable from outside once the goroutines are
// racing.
func TestCancelPreparationCancelsOnlyWhatTheCleanupIsAbout(t *testing.T) {
	t.Parallel()

	preparing := func(generation uint64, status prepStatus) (*sandboxPrep, context.Context) {
		ctx, cancel := context.WithCancel(context.Background())
		return &sandboxPrep{status: status, generation: generation, cancel: cancel}, ctx
	}
	cancelled := func(ctx context.Context) bool {
		select {
		case <-ctx.Done():
			return true
		default:
			return false
		}
	}

	for _, tc := range []struct {
		name       string
		generation uint64
		status     prepStatus
		command    uint64
		want       bool
	}{
		// The case the cancel exists for: the deletion is about this work.
		{"its own generation", 2, prepPreparing, 2, true},
		// A deletion of an older generation while a newer one is being built —
		// a late errand arriving during a recreate. The fence refuses it a
		// moment later without touching a thing, so this must not either.
		{"a generation the node has moved past", 2, prepPreparing, 1, false},
		// A deletion of a generation newer than the one being prepared is not a
		// thing the hub sends, and cancelling is right if it ever does: the
		// work is about to be removed.
		{"a newer generation", 1, prepPreparing, 2, true},
		// A settled preparation's goroutine may still be winding down, and
		// cancelling it there turns an ordinary finish into the
		// cancelled-preparation teardown, which races the cleanup's own
		// removals.
		{"a preparation that is already ready", 2, prepReady, 2, false},
		{"a preparation that already failed", 2, prepFailed, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			preparation, ctx := preparing(tc.generation, tc.status)
			n := &Node{prep: map[string]*sandboxPrep{"tpc_1": preparation}}
			n.cancelPreparation("tpc_1", tc.command)

			if cancelled(ctx) != tc.want {
				t.Errorf("cancelled = %v, want %v", cancelled(ctx), tc.want)
			}
		})
	}

	// A topic this node is not preparing at all is not an error.
	(&Node{prep: map[string]*sandboxPrep{}}).cancelPreparation("tpc_absent", 1)
}

// The VM package's fine phases fold onto the dialog's steps, so a
// preparation's progress never folds back onto an earlier step.
func TestCoarsePhaseFoldsFinePhasesOntoTheirStep(t *testing.T) {
	for fine, want := range map[string]string{
		"checking the image":                 protocol.PhaseCreatingVM,
		"configuring SSH access and signing": protocol.PhaseCloning,
		"cloning":                            protocol.PhaseCloning,
		"setup 1/1: make":                    protocol.PhaseRunningSetup,
	} {
		if got := coarsePhase(fine); got != want {
			t.Errorf("coarsePhase(%q) = %q, want %q", fine, got, want)
		}
	}
}
