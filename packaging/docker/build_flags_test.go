package docker_test

import (
	"os/exec"
	"strings"
	"testing"
)

func TestImageBuildFlags(t *testing.T) {
	for _, target := range []struct {
		name   string
		builds int
	}{
		{"image", 1},
		{"sandbox-managed-image", 1},
		{"sandbox-smoke-image", 1},
	} {
		t.Run(target.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "make", "-n", target.name, "IMAGE_BUILD_FLAGS=--pull --no-cache")
			cmd.Dir = "../.."
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("image target dry run: %v\n%s", err, output)
			}
			builds := 0
			for line := range strings.SplitSeq(string(output), "\n") {
				if strings.HasPrefix(line, "docker build ") {
					builds++
					if !strings.HasPrefix(line, "docker build --pull --no-cache ") {
						t.Errorf("image build does not receive requested flags: %s", line)
					}
				}
			}
			if builds != target.builds {
				t.Errorf("image builds = %d, want %d", builds, target.builds)
			}
		})
	}
}
