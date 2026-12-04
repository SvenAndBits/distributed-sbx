package node_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestTerminalWithoutCgroup(t *testing.T) {
	testTerminalCgroup(t, node.Config{}, readCgroupFile(t, "/proc/self/cgroup"), readCgroupFile(t, "/proc/self/oom_score_adj"))
}

// Exercise the node PTY spawn with a real host process. A topic terminal runs
// through the guest seam; the passthrough fake spawns it on this machine, under
// the node's cgroup. Guest execution and VM placement are separate.
func testTerminalCgroup(t *testing.T, cfg node.Config, membership, oom string) {
	t.Helper()
	parentMembership := readCgroupFile(t, "/proc/self/cgroup")
	parentOOM := readCgroupFile(t, "/proc/self/oom_score_adj")
	cfg.Env = []string{"PATH=" + os.Getenv("PATH")}
	n := nodeWith(t, cfg)
	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	fake.wrap = func(_ string, argv []string, _ string) ([]string, bool) { return argv, true }
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	prepareSandboxLifecycle(t, n, "tpc_cgroup_shell", sandboxedCheckout(t))
	terminal, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_cgroup_shell", Shells: shellsOf("/bin/sh")})
	if err != nil {
		t.Fatal(err)
	}
	term, err := n.LiveTerminal(terminal.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertCgroupProcess(t, term.PID(), membership, oom)
	if got := readCgroupFile(t, "/proc/self/cgroup"); got != parentMembership {
		t.Fatalf("node membership changed from %q to %q", parentMembership, got)
	}
	if got := readCgroupFile(t, "/proc/self/oom_score_adj"); got != parentOOM {
		t.Fatalf("node OOM score changed from %q to %q", parentOOM, got)
	}
}

func readCgroupFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func assertCgroupProcess(t *testing.T, pid int, membership, oom string) {
	t.Helper()
	for name, want := range map[string]string{"cgroup": membership, "oom_score_adj": oom} {
		if got := readCgroupFile(t, fmt.Sprintf("/proc/%d/%s", pid, name)); got != want {
			t.Fatalf("process %d %s = %q, want %q", pid, name, got, want)
		}
	}
	path := strings.TrimPrefix(membership, "0::/")
	procs := readCgroupFile(t, filepath.Join("/sys/fs/cgroup", path, "cgroup.procs"))
	if !slices.Contains(strings.Fields(procs), strconv.Itoa(pid)) {
		t.Fatalf("process %d not in cgroup.procs: %s", pid, procs)
	}
}
