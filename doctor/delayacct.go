package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/instrument"
)

// Whether the kernel accounts per-task block I/O delay, which sandbox
// instrumentation records for each thread of a sandbox's runtime process.
// Without it the kernel reports no delay at all, and the samples say so.

const (
	checkDelayAccounting = "node.sandbox.delayacct"
	// delayAccountingDropIn is the sysctl.d file the repair writes, so the
	// setting survives a reboot.
	delayAccountingDropIn = "60-distributed-delayacct.conf"
	delayAccountingLine   = "kernel.task_delayacct = 1\n"
)

// delayAccountingChecks are the delay-accounting check of a node that can
// sandbox on Linux, and nothing elsewhere: no other platform has the setting,
// and only a sandboxed topic is instrumented.
func delayAccountingChecks(m Machine) []Result {
	if m.goos() != "linux" {
		return nil
	}

	return []Result{delayAccountingCheck(m)}
}

func delayAccountingCheck(m Machine) Result {
	const rule = "kernel.task_delayacct is 1, so sandbox instrumentation records each thread's block I/O delay"

	value, err := os.ReadFile(m.path("proc", "sys", "kernel", "task_delayacct"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// Before Linux 5.14 there is no sysctl: accounting is on unless the
		// kernel was booted with nodelayacct. From 5.14 a missing sysctl is a
		// kernel built without delay accounting.
		release, err := os.ReadFile(m.path("proc", "sys", "kernel", "osrelease"))
		if err != nil {
			return warn(Node, checkDelayAccounting,
				fmt.Sprintf("This kernel has no kernel.task_delayacct and its release could not be read: %v.", err), rule, nil)
		}
		if !instrument.PredatesDelayAccountingSysctl(string(release)) {
			// A 5.14 or later kernel without the sysctl, or a release that
			// does not read as a version: stated as observed.
			return warn(Node, checkDelayAccounting,
				"This kernel ("+strings.TrimSpace(string(release))+") has no kernel.task_delayacct;"+
					" sandbox instrumentation records no block I/O delay.", rule, nil)
		}
		cmdline, err := os.ReadFile(m.path("proc", "cmdline"))
		if err != nil {
			return warn(Node, checkDelayAccounting,
				fmt.Sprintf("This kernel's command line could not be read: %v.", err), rule, nil)
		}
		if slices.Contains(strings.Fields(string(cmdline)), "nodelayacct") {
			return warn(Node, checkDelayAccounting,
				"This kernel was booted with nodelayacct; sandbox instrumentation records no block I/O delay.", rule,
				&Repair{What: "remove nodelayacct from the kernel command line and reboot", Command: "Remove nodelayacct from the kernel command line and reboot."})
		}
		return pass(Node, checkDelayAccounting,
			"This kernel accounts task delays by default; it predates kernel.task_delayacct.", rule)
	case err != nil:
		return warn(Node, checkDelayAccounting,
			fmt.Sprintf("kernel.task_delayacct could not be read: %v.", err), rule, nil)
	case strings.TrimSpace(string(value)) == "1":
		return pass(Node, checkDelayAccounting, "kernel.task_delayacct is 1.", rule)
	}

	file := m.path("etc", "sysctl.d", delayAccountingDropIn)
	return warn(Node, checkDelayAccounting,
		"kernel.task_delayacct is "+strings.TrimSpace(string(value))+"; sandbox instrumentation records no block I/O delay.",
		rule, &Repair{
			What: "set kernel.task_delayacct to 1 now and at every boot, in " + file,
			Command: fmt.Sprintf("echo '%s' | sudo tee %s && sudo sysctl -p %s",
				strings.TrimSpace(delayAccountingLine), file, file),
			NeedsPrivilege: true,
			Remedy:         EnableDelayAccounting,
		})
}

// enableDelayAccounting is what fix does about delay accounting being off:
// the drop-in for every boot, then applied to the running kernel. Rerun, it
// writes the same file and applies the same value. Nothing restarts.
func (m Machine) enableDelayAccounting(r *Repair) {
	file := m.path("etc", "sysctl.d", delayAccountingDropIn)
	r.Step = "set kernel.task_delayacct to 1 in " + file + " and apply it"
	r.Done, r.Fix = "kernel.task_delayacct set to 1", "sets it to 1"
	step := r.Step
	r.Apply = func(ctx context.Context, m Machine) error {
		if said, err := m.asRoot(ctx, promptTimeout, step, strings.NewReader(delayAccountingLine), "tee", file); err != nil {
			return fmt.Errorf("write %s: %w: %s", file, err, said)
		}
		if said, err := m.asRoot(ctx, promptTimeout, step, nil, "sysctl", "-p", file); err != nil {
			return fmt.Errorf("apply %s: %w: %s", file, err, said)
		}

		return nil
	}
}
