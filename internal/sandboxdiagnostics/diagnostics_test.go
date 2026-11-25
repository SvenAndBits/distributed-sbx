package sandboxdiagnostics

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCollectorWithRealPython(t *testing.T) { Check(t) }

// The subprocess deliberately fails its test so we can inspect Fatal's output
// and ordering without replacing testing.T or the real process boundary.
func TestFailureObservesBeforeCleanupAndRedactsProbeErrors(t *testing.T) {
	const modeEnv = "DISTRIBUTED_DIAGNOSTIC_TEST_MODE"
	const secret = "probe-credential-must-never-be-logged"
	if mode := os.Getenv(modeEnv); mode != "" {
		home := t.TempDir()
		t.Cleanup(func() { t.Log("owned-fixture-cleanup") })
		Fail(t, errors.New("original-preparation-failure"), func(script string) ([]byte, error) {
			if mode == "command-error" {
				script = "import sys; print('" + secret + "'); print('" + secret + "',file=sys.stderr); sys.exit(7)"
			}
			if mode == "invalid-report" {
				script = "print('{\"UID\":\"" + secret + "\"}')"
			}
			cmd := exec.CommandContext(t.Context(), "python3", "-c", script)
			cmd.Env = []string{"HOME=" + home, "XDG_DATA_HOME=" + filepath.Join(home, "data"), "XDG_STATE_HOME=" + filepath.Join(home, "state"), "XDG_CONFIG_HOME=" + filepath.Join(home, "config")}
			return cmd.Output()
		})
		return
	}
	for _, mode := range []string{"success", "command-error", "invalid-report"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestFailureObservesBeforeCleanupAndRedactsProbeErrors$", "-test.v")
			cmd.Env = append(os.Environ(), modeEnv+"="+mode)
			output, err := cmd.CombinedOutput()
			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != 1 {
				t.Fatal("precondition: child test did not report the original failure")
			}
			if bytes.Contains(output, []byte(secret)) {
				t.Fatal("probe output or decoder error exposed a credential")
			}
			marker := []byte("OpenCode failure diagnostics unavailable")
			if mode == "success" {
				marker = []byte("OpenCode failure expected-path diagnostics")
			}
			observed := bytes.Index(output, marker)
			failed := bytes.Index(output, []byte("original-preparation-failure"))
			cleaned := bytes.Index(output, []byte("owned-fixture-cleanup"))
			if observed < 0 || failed <= observed || cleaned <= failed {
				t.Fatal("observations or original failure did not precede cleanup")
			}
		})
	}
}
