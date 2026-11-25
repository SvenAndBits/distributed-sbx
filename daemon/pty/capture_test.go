package pty

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAncestryCaptureRejectsForeignReplacement(t *testing.T) {
	root := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-c", "read -r _")
	rootIn, err := root.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rootIn.Close(); _ = root.Process.Kill(); _ = root.Wait() })
	foreign := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-c", "read -r _")
	foreignIn, err := foreign.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := foreign.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = foreignIn.Close(); _ = foreign.Process.Kill(); _ = foreign.Wait() })
	rid, fid := root.Process.Pid, foreign.Process.Pid
	rstate, fstate := readProcessState(rid), readProcessState(fid)
	if rstate.Err != nil || fstate.Err != nil || fstate.PPID == rid {
		t.Fatalf("invalid replacement precondition: %+v %+v", rstate, fstate)
	}
	// A stale ps row claimed the prior occupant of fid was root's child. Its
	// replacement has a perfectly readable identity but a different native parent.
	_, err = captureDescendants(rid, map[int][]int{rid: {fid}}, map[int]Proc{rid: {PID: rid, PPID: rstate.PPID}, fid: {PID: fid, PPID: rid}}, readProcessState)
	var ownership *OwnershipError
	if !errors.As(err, &ownership) || ownership.PID != fid {
		t.Fatalf("accepted foreign replacement from stale ancestry: %v", err)
	}
	if current := readProcessState(fid); current.Dead || current.Stopped {
		t.Fatalf("foreign process was touched: %+v", current)
	}
}

func TestRootGroupSweepReachesUnlistedPrivateChild(t *testing.T) {
	p, a, err := StartAttached(Spec{Argv: []string{"bash", "--noprofile", "--norc", "-c", `sleep 300 & printf '__forked__\n'; read -r _`}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Detach()
	t.Cleanup(func() { _ = p.Close() })
	var output strings.Builder
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for !strings.Contains(output.String(), "__forked__") {
		select {
		case event, ok := <-a.Output():
			if !ok {
				t.Fatal("root exited before fork readiness")
			}
			output.Write(event.Data)
		case <-deadline.C:
			t.Fatal("root did not fork")
		}
	}
	initial, err := p.Tree()
	if err != nil || len(initial) != 2 {
		t.Fatalf("missing initial child: %+v %v", initial, err)
	}
	t.Cleanup(func() {
		for _, one := range initial[1:] {
			if current := readProcessState(one.PID); current.Birth == one.Identity.Birth {
				_ = syscall.Kill(one.PID, syscall.SIGKILL)
			}
		}
	})
	// Model a private child absent from every census. The group sweep must
	// still reach it; an individual-only kill of the captured root cannot.
	census := func(ctx context.Context, pid int) ([]Proc, error) {
		found, err := descendants(ctx, pid)
		if len(found) > 0 {
			found = found[:1]
		}
		return found, err
	}
	held, err := p.freezeWith(p.cmd.Process.Pid, census, waitStopped)
	if err != nil || len(held) != 1 {
		t.Fatalf("unexpected capture: %+v %v", held, err)
	}
	p.mu.Lock()
	err = signalRootGroup(held[0], syscall.SIGKILL)
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := gone(initial[1:]); err != nil {
		t.Fatalf("group sweep missed the unlisted child: %v", err)
	}
	if err := p.closeWithin(killPatience); err != nil {
		t.Fatal(err)
	}
}

func TestPrivateRejectsPIDReuseAfterAncestryCapture(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-c", "read -r _")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	id := readProcessState(cmd.Process.Pid)
	if id.Err != nil || id.Birth == "" {
		t.Fatalf("missing native lifetime: %+v", id)
	}
	id.Birth += "-prior-occupant"
	_, err = private([]Proc{{PID: cmd.Process.Pid, PPID: id.PPID, Identity: id}})
	var ownership *OwnershipError
	if !errors.As(err, &ownership) {
		t.Fatalf("replacement gained cleanup authority: %v", err)
	}
}

func TestFreezeConfirmsStopBeforeFinalCensus(t *testing.T) {
	p, attachment, err := StartAttached(Spec{Argv: []string{"bash", "--noprofile", "--norc", "-c", `bash --noprofile --norc -c 'printf "__childready__\n"; read -r _ </dev/tty' & read -r _`}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer attachment.Detach()
	t.Cleanup(func() { _ = p.End() })
	var output strings.Builder
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for !strings.Contains(output.String(), "__childready__") {
		select {
		case event, ok := <-attachment.Output():
			if !ok {
				t.Fatal("child exited before readiness")
			}
			output.Write(event.Data)
		case <-deadline.C:
			t.Fatal("private child did not become ready")
		}
	}
	root := p.cmd.Process.Pid
	initial, err := p.Tree()
	if err != nil || len(initial) != 2 {
		t.Fatalf("missing active private descendant: %+v %v", initial, err)
	}
	acknowledged := false
	reads := 0
	census := func(ctx context.Context, pid int) ([]Proc, error) {
		reads++
		if reads > 1 && !acknowledged {
			return nil, errors.New("final census ran before kernel stop acknowledgment")
		}
		found, err := descendants(ctx, pid)
		if reads == 1 && len(found) > 1 {
			found = found[:1]
		}
		return found, err
	}
	ack := func(ctx context.Context, one Proc) error {
		if err := waitStopped(ctx, one); err != nil {
			return err
		}
		if one.PID == root {
			acknowledged = true
		}
		return nil
	}
	held, err := p.freezeWith(root, census, ack)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := resume(held); err != nil {
			t.Error(err)
		}
	}()
	if !acknowledged || reads < 2 {
		t.Fatalf("missing stop barrier/final census: acknowledged=%v reads=%d", acknowledged, reads)
	}
	if len(held) != 2 {
		t.Fatalf("late-visible descendant escaped final census: %+v", held)
	}
	for _, one := range held {
		stopped, err := stoppedState(one)
		if err != nil || !stopped {
			t.Fatalf("captured process %d is not kernel-stopped: %v %v", one.PID, stopped, err)
		}
	}
}
