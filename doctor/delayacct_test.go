package doctor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Delay accounting: kernel.task_delayacct, read from the fixture's /proc, and
// the sysctl.d drop-in the repair writes through sudo.

const delayAccountingCheck = "node.sandbox.delayacct"

// sandboxNode is a running user node that reports whether it can sandbox.
func sandboxNode(t *testing.T, f *fixture, supported bool) {
	t.Helper()
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "wss://hub.example/enroll")
	serves(t, f, diag.Report{
		Version: "7.2.0", Listener: "127.0.0.1:29777", Hub: "wss://hub.example/enroll",
		Sandbox: protocol.SandboxCapability{Supported: supported, Healthy: supported},
	})
}

func delayAccounting(f *fixture, value string) {
	f.t.Helper()

	f.write(filepath.Join(f.root, "proc", "sys", "kernel", "task_delayacct"), value)
}

func TestDelayAccountingOnPasses(t *testing.T) {
	f := newFixture(t)
	sandboxNode(t, f, true)

	wantStatus(t, result(t, f.check(), delayAccountingCheck), doctor.Pass)
}

func TestDelayAccountingOffIsEnabledPersistently(t *testing.T) {
	f := newFixture(t)
	sandboxNode(t, f, true)
	delayAccounting(f, "0\n")

	got := result(t, f.check(), delayAccountingCheck)
	wantStatus(t, got, doctor.Warn)
	if got.Repair == nil || got.Repair.Remedy != doctor.EnableDelayAccounting || !got.Repair.NeedsPrivilege || got.Repair.EndsTerminals {
		t.Fatalf("the finding proposes %+v", got.Repair)
	}
	dropIn := filepath.Join(f.root, "etc", "sysctl.d", "60-distributed-delayacct.conf")
	if want := "echo 'kernel.task_delayacct = 1' | sudo tee " + dropIn + " && sudo sysctl -p " + dropIn; got.Repair.Command != want {
		t.Errorf("the typed repair is %q, want %q", got.Repair.Command, want)
	}

	write := "sudo -n tee " + dropIn
	apply := "sudo -n sysctl -p " + dropIn
	f.says(write, "kernel.task_delayacct = 1\n")
	f.says(apply, "kernel.task_delayacct = 1\n")
	f.effect(write, func() { f.write(dropIn, f.stdin[write]) })
	f.effect(apply, func() { delayAccounting(f, "1\n") })

	fixed := fixed(t, f, []string{delayAccountingCheck}, agreed())
	if o := outcome(t, fixed, delayAccountingCheck); o.Did != doctor.Applied {
		t.Fatalf("the repair was not applied: %s %s", o.Did, o.Why)
	}
	if !f.ran(write) || !f.ran(apply) {
		t.Fatalf("the drop-in was not written and applied; the machine was asked %v", f.asked)
	}
	content, err := os.ReadFile(dropIn)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "kernel.task_delayacct = 1\n" {
		t.Errorf("the drop-in holds %q", content)
	}
	wantStatus(t, result(t, fixed.After, delayAccountingCheck), doctor.Pass)
	for _, asked := range f.asked {
		if strings.Contains(asked, "restart") {
			t.Errorf("enabling delay accounting restarted something: %q", asked)
		}
	}
}

// olderKernel removes the sysctl and names a release before Linux 5.14.
func olderKernel(f *fixture, cmdline string) {
	f.t.Helper()
	if err := os.Remove(filepath.Join(f.root, "proc", "sys", "kernel", "task_delayacct")); err != nil {
		f.t.Fatal(err)
	}
	f.write(filepath.Join(f.root, "proc", "sys", "kernel", "osrelease"), "5.10.0-21-amd64\n")
	f.write(filepath.Join(f.root, "proc", "cmdline"), cmdline)
}

func TestAKernelBeforeTheSysctlAccountsByDefault(t *testing.T) {
	f := newFixture(t)
	sandboxNode(t, f, true)
	olderKernel(f, "BOOT_IMAGE=/vmlinuz root=/dev/sda1 ro quiet\n")

	wantStatus(t, result(t, f.check(), delayAccountingCheck), doctor.Pass)
}

func TestAKernelBootedWithNodelayacctIsTheOperators(t *testing.T) {
	f := newFixture(t)
	sandboxNode(t, f, true)
	olderKernel(f, "BOOT_IMAGE=/vmlinuz root=/dev/sda1 ro nodelayacct\n")

	got := result(t, f.check(), delayAccountingCheck)
	wantStatus(t, got, doctor.Warn)
	if got.Repair == nil || got.Repair.Remedy != "" || got.Repair.Apply != nil || !strings.Contains(got.Repair.Command, "nodelayacct") {
		t.Fatalf("the finding proposes %+v", got.Repair)
	}
}

// A current kernel without the sysctl was built without delay accounting:
// nothing on the machine turns it on.
func TestAKernelBuiltWithoutDelayAccountingHasNoRepair(t *testing.T) {
	f := newFixture(t)
	sandboxNode(t, f, true)
	if err := os.Remove(filepath.Join(f.root, "proc", "sys", "kernel", "task_delayacct")); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(f.root, "proc", "sys", "kernel", "osrelease"), "6.8.0-45-generic\n")

	got := result(t, f.check(), delayAccountingCheck)
	wantStatus(t, got, doctor.Warn)
	if got.Repair != nil || !strings.Contains(got.Observed, "has no kernel.task_delayacct") {
		t.Fatalf("observed %q, repair %+v", got.Observed, got.Repair)
	}
}

// Only a node that can sandbox is instrumented, so only it is checked.
func TestANodeThatCannotSandboxHasNoDelayAccountingCheck(t *testing.T) {
	f := newFixture(t)
	sandboxNode(t, f, false)
	delayAccounting(f, "0\n")

	if _, found := f.check().Find(delayAccountingCheck); found {
		t.Error("a node without sandbox support reports kernel delay accounting")
	}
}

func TestAMacHasNoDelayAccountingCheck(t *testing.T) {
	f := newFixture(t)
	brewNode(t, f)
	f.says("sw_vers -productVersion", "26.0.1")

	if _, found := f.check().Find(delayAccountingCheck); found {
		t.Error("a Mac reports kernel delay accounting")
	}
}
