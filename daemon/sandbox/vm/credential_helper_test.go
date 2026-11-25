package vm

import "testing"

func TestEnvCredentialHelperReadsOnlyTheNamedVariable(t *testing.T) {
	t.Parallel()

	got := EnvCredentialHelper("DISTRIBUTED_SETUP_GITHUB_TOKEN")
	want := `!f() { printf 'username=x-access-token\npassword=%s\n' "$DISTRIBUTED_SETUP_GITHUB_TOKEN"; }; f`
	if got != want {
		t.Fatalf("helper = %q, want %q", got, want)
	}
}
