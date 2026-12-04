package vm

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

func TestAdhocSandboxHasNoCloneSecret(t *testing.T) {
	t.Parallel()
	repo, clone, service, err := ProjectCloneSecrets(&sandbox.Config{}, "", nil)
	if err != nil || repo != "" || clone != nil || service != nil {
		t.Fatalf("ad-hoc repository authority = %q, %v, %v, %v", repo, clone, service, err)
	}
}

func TestAdhocSandboxEnvironmentReadsNoHostFiles(t *testing.T) {
	t.Parallel()
	cfg, err := sandbox.Decode([]byte(`
env:
  vars: {ADMIN_TOPIC: enabled}
  files: [{path: missing/environment}]
`))
	if err != nil {
		t.Fatal(err)
	}
	env, err := TopicGuestEnv("adhoc", cfg, "")
	if err != nil || env["ADMIN_TOPIC"] != "enabled" {
		t.Fatalf("ad-hoc environment = %v, %v", env, err)
	}
}
