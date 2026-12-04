package vm

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// TestTopicGuestEnvMatchesTheRuntimeSecretRegistration holds preparation and
// later process spawns to the exact placeholder registered at VM boot.
func TestTopicGuestEnvMatchesTheRuntimeSecretRegistration(t *testing.T) {
	const topic = "tpc_topic_environment"
	allow := map[string][]string{"ANTHROPIC_API_KEY": {"api.anthropic.com"}}
	cfg := &sandbox.Config{
		Env: sandbox.Env{Vars: map[string]string{
			"ANTHROPIC_API_KEY": "plaintext-must-not-win",
			"NODE_ENV":          "test",
		}},
		Secrets: sandbox.Secrets{Allow: allow},
	}

	env, err := TopicGuestEnv(topic, cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registered, err := NewStaticSecrets(topic, allow, map[string]string{
		"ANTHROPIC_API_KEY": "sk-ant-real~host~side~value",
	})
	if err != nil {
		t.Fatal(err)
	}

	if got, want := env["ANTHROPIC_API_KEY"], registered[0].Placeholder(); got != want {
		t.Errorf("guest ANTHROPIC_API_KEY = %q, want runtime placeholder %q", got, want)
	}
	if got := env["NODE_ENV"]; got != "test" {
		t.Errorf("guest NODE_ENV = %q, want the declared plaintext value", got)
	}
}

// Declarations cannot claim that a running guest holds an interception anchor.
// The execution boundary supplies the CA path from that guest's filesystem.
func TestTopicGuestEnvDoesNotInventAnInterceptionCA(t *testing.T) {
	cfg := &sandbox.Config{Env: sandbox.Env{Vars: map[string]string{
		CAGuestEnvVar: "/tmp/a-path-the-guest-does-not-have",
	}}}

	env, err := TopicGuestEnv("tpc_guest_ca", cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got, present := env[CAGuestEnvVar]; present {
		t.Errorf("declarations invented guest %s = %q", CAGuestEnvVar, got)
	}
}
