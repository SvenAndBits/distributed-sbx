package sshproof

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sharedir"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func TestProcessEnvironmentKeepsRuntimeArtifactsAndDropsCredentials(t *testing.T) {
	dir := t.TempDir()
	public := map[string]string{
		sharedir.Env:           filepath.Join(dir, "share", "distributed"),
		vm.GuestImageEnv:       filepath.Join(dir, "guest.img"),
		setup.RuntimeDirEnv:    filepath.Join(dir, "runtime"),
		setup.FFIPathEnv:       filepath.Join(dir, "runtime", "libmicrosandbox.so"),
		setup.MSBPathEnv:       filepath.Join(dir, "runtime", "msb"),
		setup.LibkrunfwPathEnv: filepath.Join(dir, "runtime", "libkrunfw.so"),
		setup.DataDirEnv:       filepath.Join(dir, "isolated-data-root"),
		"PATH":                 filepath.Join(dir, "native-tools"),
	}
	for name, value := range public {
		t.Setenv(name, value)
	}
	private := []string{
		"DISTRIBUTED_TEST_SSH_PRIVATE_KEY", "DISTRIBUTED_DEMO_PAT",
		"DISTRIBUTED_ENROLL_TOKEN", "DISTRIBUTED_TOKEN", "DISTRIBUTED_UNLISTED",
		"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0",
	}
	for _, name := range private {
		t.Setenv(name, "fixture-private-value")
	}
	got := make(map[string]string)
	for _, entry := range processEnvironment() {
		name, value, _ := strings.Cut(entry, "=")
		got[name] = value
	}
	for name, want := range public {
		if got[name] != want {
			t.Errorf("child environment lost required artifact/tool setting %s", name)
		}
	}
	for _, name := range private {
		if _, present := got[name]; present {
			t.Errorf("child environment inherited private/unlisted setting %s", name)
		}
	}
}
