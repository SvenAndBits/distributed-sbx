package vm

import (
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

func TestNamesAreDerivedFromTheTopic(t *testing.T) {
	sandbox, err := SandboxName("tpc_01HZ", 7)
	if err != nil {
		t.Fatalf("SandboxName: %v", err)
	}
	if got, want := sandbox, "distributed-topic-tpc_01HZ-g7"; got != want {
		t.Errorf("SandboxName = %q, want %q", got, want)
	}

	legacySandbox, err := SandboxName("tpc_legacy", 0)
	if err != nil || legacySandbox != "distributed-topic-tpc_legacy" {
		t.Errorf("legacy SandboxName = %q, %v", legacySandbox, err)
	}
}

func TestNamesRejectATopicIDThatCannotBeAName(t *testing.T) {
	for name, topic := range map[string]string{
		"empty":     "",
		"space":     "tpc 01HZ",
		"slash":     "tpc/01HZ",
		"dot":       "tpc.01HZ",
		"leading -": "-tpc",
		"too long":  strings.Repeat("t", maxTopicIDLen+1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := SandboxName(topic, 1); err == nil {
				t.Errorf("SandboxName(%q) = no error, want one", topic)
			}
		})
	}
}

func TestTopicOfNameClaimsOnlyOurOwn(t *testing.T) {
	tests := []struct {
		name      string
		sandbox   string
		wantTopic string
		wantGen   uint64
		wantOurs  bool
	}{
		{name: "ours", sandbox: "distributed-topic-tpc_01HZ-g7", wantTopic: "tpc_01HZ", wantGen: 7, wantOurs: true},
		{name: "exact legacy", sandbox: "distributed-topic-tpc_legacy", wantTopic: "tpc_legacy", wantGen: 0, wantOurs: true},
		{name: "somebody else's", sandbox: "my-dev-box", wantOurs: false},
		{name: "the smoke test's", sandbox: "distributed-sandboxvm-smoke", wantOurs: false},
		{name: "the prefix alone", sandbox: "distributed-topic-", wantOurs: false},
		{name: "a prefix that only starts the same", sandbox: "distributed-topics-tpc_01HZ", wantOurs: false},
		{name: "a name we would never mint", sandbox: "distributed-topic-tpc 01HZ", wantOurs: false},
		{name: "zero generation suffix", sandbox: "distributed-topic-tpc_01HZ-g0", wantOurs: false},
		{name: "empty generation suffix", sandbox: "distributed-topic-tpc_01HZ-g", wantOurs: false},
		{name: "non-numeric generation suffix", sandbox: "distributed-topic-tpc_01HZ-gx", wantOurs: false},
		{name: "trailing generation text", sandbox: "distributed-topic-tpc_01HZ-g7-extra", wantOurs: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			topic, generation, ours := TopicOfSandbox(test.sandbox)
			if ours != test.wantOurs {
				t.Fatalf("TopicOfSandbox(%q) ours = %v, want %v", test.sandbox, ours, test.wantOurs)
			}
			if topic != test.wantTopic {
				t.Errorf("TopicOfSandbox(%q) topic = %q, want %q", test.sandbox, topic, test.wantTopic)
			}
			if ours && generation != test.wantGen {
				t.Errorf("TopicOfSandbox(%q) generation = %d, want %d", test.sandbox, generation, test.wantGen)
			}
		})
	}
}

// TestAGrantIDTakesExactlyTheTopicIDsANodeMints: `sandbox.SplitGrantID`
// restates this package's topicID regexp, because that is what makes the `/` in
// a grant id unambiguous and the two files cannot share it — one is read by
// every build. Restating it is only safe if a test says they agree, so this is
// that test: whatever topicID accepts, a grant id accepts, and nothing else.
func TestAGrantIDTakesExactlyTheTopicIDsANodeMints(t *testing.T) {
	for _, topic := range []string{
		"tpc_01HZ", "tpc-01HZ", "a", "0", "A0_-b",
		"", "-tpc", "_tpc", "tpc/01HZ", "tpc 01HZ", "tpc.01HZ", "tpc:01HZ",
	} {
		t.Run(topic, func(t *testing.T) {
			byRegexp := topicID.MatchString(topic)
			got, _, byGrantID := sandbox.SplitGrantID(sandbox.GrantID(topic, "anthropic"))
			if byGrantID != byRegexp {
				t.Fatalf("topicID accepts=%v, a grant id accepts=%v", byRegexp, byGrantID)
			}
			if byGrantID && got != topic {
				t.Errorf("grant id read the topic back as %q", got)
			}
		})
	}
}

// The failure names the sandbox, the runtime home the node exports, and the way
// back.
func TestMissingEnvironmentNamesTheSandboxAndTheRuntimeHome(t *testing.T) {
	t.Setenv("MSB_HOME", "/srv/data/runtime")
	got := MissingEnvironment("tpc_01HZ", 7).Error()
	for _, want := range []string{"distributed-topic-tpc_01HZ-g7", "/srv/data/runtime", "Destroy & recreate"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not mention %q", got, want)
		}
	}
}
