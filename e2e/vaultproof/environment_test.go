package main

import (
	"strings"
	"testing"
)

func TestFixtureCannotInheritProviderOrBackendCredentials(t *testing.T) {
	parent := []string{
		"PATH=/tools/bin", "HTTPS_PROXY=http://proxy.example:8080", "HOME=/operator",
		"GOOGLE_APPLICATION_CREDENTIALS=ambient-fixture", "GOOGLE_CREDENTIALS=ambient-fixture",
		"GOOGLE_BACKEND_CREDENTIALS=ambient-fixture", "GOOGLE_OAUTH_ACCESS_TOKEN=ambient-fixture",
		"GOOGLE_CLOUD_KEYFILE_JSON=ambient-fixture", "GCLOUD_KEYFILE_JSON=ambient-fixture",
		"GOOGLE_IMPERSONATE_SERVICE_ACCOUNT=ambient-fixture", "GOOGLE_BACKEND_IMPERSONATE_SERVICE_ACCOUNT=ambient-fixture",
		"CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE=ambient-fixture", "TF_CLI_ARGS_init=ambient-fixture",
		"TF_CLI_ARGS=ambient-fixture", "TF_CLI_CONFIG_FILE=ambient-fixture", "TF_LOG=ambient-fixture",
		"TF_VAR_credentials=ambient-fixture", "STORAGE_EMULATOR_HOST=ambient-fixture",
	}
	env := credentialEnv(parent, "/proof/shared-home", "/proof/profile-a", "http://127.0.0.1:1234", "test-project")
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "ambient-fixture") || strings.Contains(joined, "HOME=/operator") {
		t.Fatal("proof inherited an ambient credential, argument or emulator override")
	}
	for _, required := range []string{"PATH=/tools/bin", "HTTPS_PROXY=http://proxy.example:8080", "HOME=/proof/shared-home", "DISTRIBUTED_VAULT_PROOF_ENDPOINT=http://127.0.0.1:1234", "CLOUDSDK_CONFIG=/proof/profile-a"} {
		if !strings.Contains(joined, required) {
			t.Fatalf("proof lost required execution configuration %s", required)
		}
	}
}
