package setup_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The file fills in what the environment leaves unset and nothing else: a
// variable already set is what somebody said on purpose, as it is under
// systemd's own Environment= beside an EnvironmentFile.
//
// Not parallel: it sets environment variables, which the whole process shares.
// t.Setenv puts each back afterwards.
func TestLoadEnvFillsOnlyWhatTheEnvironmentLeavesUnset(t *testing.T) {
	t.Setenv("DISTRIBUTED_TEST_SAID", "the environment")
	t.Setenv("DISTRIBUTED_TEST_UNSAID", "")

	path := filepath.Join(t.TempDir(), "node.env")
	content := "DISTRIBUTED_TEST_SAID=the file\nDISTRIBUTED_TEST_UNSAID=\"the file\"\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := setup.LoadEnv(path); err != nil {
		t.Fatalf("LoadEnv: %v", err)
	}
	if got := os.Getenv("DISTRIBUTED_TEST_SAID"); got != "the environment" {
		t.Errorf("a variable already set became %q", got)
	}
	if got := os.Getenv("DISTRIBUTED_TEST_UNSAID"); got != "the file" {
		t.Errorf("an unset variable became %q, want the file's value", got)
	}
}

// A Homebrew service starts before anybody has run `setup`, so a file that is
// not there yet is no settings rather than a daemon that will not start.
func TestLoadEnvOfAFileThatIsNotThereIsNothing(t *testing.T) {
	t.Parallel()

	if err := setup.LoadEnv(filepath.Join(t.TempDir(), "node.env")); err != nil {
		t.Fatalf("LoadEnv: %v", err)
	}
}
