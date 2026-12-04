//go:build sandboxvm

package vm

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestAdhocSandboxUsesAnEmptyWorkingDisk(t *testing.T) {
	t.Parallel()
	m := &Manager{golden: &golden.Store{}}
	template, closeTemplate := m.workingTemplate(protocol.ProjectDescriptor{}, true)
	defer closeTemplate()
	if template.Source != nil || template.Seed.GoldenID != "" || template.Seed.Reason != "no project golden disk" {
		t.Fatalf("ad-hoc working disk template = %+v", template)
	}
}

func TestAdhocSandboxNeverExposesHostPaths(t *testing.T) {
	t.Parallel()
	cfg := &sandbox.Config{}
	cfg.Host.Expose = []string{"missing/host-file"}
	mounts, err := hostMounts(cfg, "")
	if err != nil || len(mounts) != 0 {
		t.Fatalf("ad-hoc host mounts = %v, %v", mounts, err)
	}
}
