package pty

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"time"
)

func TestProcessStatConfirmsFinalThreadExit(t *testing.T) {
	for _, test := range []struct {
		name    string
		threads int
		birth   string
		err     error
		exiting bool
		dead    bool
	}{
		{name: "confirmed", threads: 1, birth: "999", exiting: true},
		{name: "worker-created-before-exit", threads: 2, birth: "999"},
		{name: "replaced", threads: 1, birth: "1000"},
		{name: "gone", err: os.ErrNotExist, dead: true},
		{name: "reaped-between-confirmation-queries", err: syscall.ESRCH, dead: true},
		{name: "unreadable", err: os.ErrPermission},
	} {
		t.Run(test.name, func(t *testing.T) {
			reads := 0
			id, err := processStatWith(123, func() ([]byte, error) {
				reads++
				threads, birth := 1, "999"
				if reads == 2 {
					threads, birth = test.threads, test.birth
					if test.err != nil {
						return nil, test.err
					}
				}
				return []byte(fmt.Sprintf("123 (shell) R 42 123 123 0 -1 4194308 0 0 0 0 0 0 0 0 20 0 %d 0 %s", threads, birth)), nil
			})
			wantError := test.err != nil || test.birth == "1000"
			if reads != 2 || (err != nil) != wantError || id.Exiting != test.exiting || id.Dead != test.dead {
				t.Fatalf("exit confirmation: reads=%d identity=%+v err=%v", reads, id, err)
			}
		})
	}
}

func TestProcessStatExitingBeforeZombie(t *testing.T) {
	for _, test := range []struct {
		name    string
		state   string
		flags   string
		threads string
		dead    bool
		exiting bool
		invalid bool
	}{
		{name: "running", state: "R", flags: "4194304", threads: "1"},
		{name: "exiting-running", state: "R", flags: "4194308", threads: "1", exiting: true},
		{name: "exiting-sleeping", state: "S", flags: "4194308", threads: "1", exiting: true},
		{name: "leader-exiting-workers-live", state: "R", flags: "4194308", threads: "2"},
		{name: "zombie-leader-workers-live", state: "Z", flags: "4194308", threads: "2"},
		{name: "zombie", state: "Z", flags: "4194308", threads: "1", dead: true, exiting: true},
		{name: "stopped", state: "T", flags: "4194304", threads: "1"},
		{name: "invalid-flags", state: "R", flags: "invalid", threads: "1", invalid: true},
		{name: "invalid-threads", state: "R", flags: "4194308", threads: "invalid", invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			// /proc stat fields 3 (state), 9 (flags), 20 (threads), 22
			// (starttime). A command containing ')' must not shift the fields.
			data := fmt.Sprintf("123 (shell (worker)) %s 42 123 123 0 -1 %s 0 0 0 0 0 0 0 0 20 0 %s 0 999", test.state, test.flags, test.threads)
			id, err := parseProcessStat(123, []byte(data))
			if test.invalid {
				if err == nil || id.Dead {
					t.Fatalf("invalid native state treated as exit: %+v, %v", id, err)
				}
				return
			}
			if err != nil || id.Dead != test.dead || id.TaskDead != (test.state == "Z") || id.Exiting != test.exiting || id.Birth != "999" || id.PPID != 42 || id.PGID != 123 || id.Stopped != (test.state == "T") {
				t.Fatalf("incorrect native identity: %+v, %v", id, err)
			}
		})
	}
}

func TestExitingProcessRetainsDescendantAncestry(t *testing.T) {
	children := map[int][]int{1: {2}, 2: {3, 4}, 4: {5}}
	table := map[int]Proc{
		1: {PID: 1},
		2: {PID: 2, PPID: 1},
		3: {PID: 3, PPID: 2},
		4: {PID: 4, PPID: 2},
		5: {PID: 5, PPID: 4},
	}
	state := func(pid int) Identity {
		return Identity{PPID: table[pid].PPID, PGID: pid, Birth: fmt.Sprint(pid), Exiting: pid == 2}
	}
	found, err := captureDescendants(1, children, table, state)
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, one := range found {
		pids = append(pids, one.PID)
	}
	if !slices.Equal(pids, []int{1, 2, 3, 4, 5}) {
		t.Fatalf("exiting intermediate hid live descendants: %v", pids)
	}
	// An exiting intermediate parent stays in the cleanup set: its live
	// descendants are reached through it.
	private, err := privateWith(found, state)
	if err != nil || len(private) != 5 {
		t.Fatalf("exiting parent dropped from cleanup: private=%+v err=%v", private, err)
	}
}

func TestSignalExitingProcessDoesNotRequireReadableState(t *testing.T) {
	// A deterministic kernel-state transition at signal revalidation: the read
	// failed but final-thread PF_EXITING is authoritative.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-c", `while IFS= read -r line; do printf '%s\n' "$line"; done`)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	identity := readProcessState(cmd.Process.Pid)
	if identity.Err != nil || identity.Dead || identity.Exiting || identity.Birth == "" {
		t.Fatalf("incomplete live precondition: %+v", identity)
	}
	one := Proc{PID: cmd.Process.Pid, Identity: identity}
	for _, exiting := range []bool{false, true} {
		err := signalIdentityWith(one, syscall.SIGKILL, func(int) Identity {
			return Identity{Birth: identity.Birth, PGID: identity.PGID, Exiting: exiting, Err: syscall.ENOENT}
		})
		if exiting && err != nil {
			t.Fatalf("confirmed kernel teardown failed: %v", err)
		}
		if !exiting && !errors.Is(err, syscall.ENOENT) {
			t.Fatalf("live unreadable identity did not fail closed: %v", err)
		}
	}
	if _, err := fmt.Fprintln(stdin, "not-signalled"); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "not-signalled\n" {
		t.Fatalf("process received signal during exit revalidation: %q %v", line, err)
	}
}

func TestPrivateTreeOmitsOnlyConfirmedExitingLeaves(t *testing.T) {
	for _, test := range []struct {
		name     string
		exiting  bool
		children bool
		reused   bool
		omitted  bool
	}{
		{name: "exiting-leaf", exiting: true, omitted: true},
		{name: "exiting-parent-unresolved", exiting: true, children: true},
		{name: "live-leaf-unresolved"},
		{name: "replaced-leaf", exiting: true, reused: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := Proc{PID: 100, Identity: Identity{Birth: "root", PGID: 100}}
			found := []Proc{root}
			if test.children {
				found = append(found, Proc{PID: 200, PPID: 100, Identity: Identity{Birth: "child", PGID: 200}})
			}
			private, err := privateWith(found, func(pid int) Identity {
				id := root.Identity
				if pid != root.PID {
					return found[1].Identity
				}
				id.Exiting, id.Err = test.exiting, syscall.ENOENT
				if test.reused {
					id.Birth = "replacement"
				}
				return id
			})
			if test.omitted {
				if err != nil || len(private) != 0 {
					t.Fatalf("confirmed exiting leaf was classified as live work: %+v %v", private, err)
				}
			} else if err == nil {
				t.Fatal("unresolved live ownership was accepted")
			}
		})
	}
}
