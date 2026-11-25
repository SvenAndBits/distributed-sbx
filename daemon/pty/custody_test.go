package pty

import (
	"bufio"
	"context"
	"os/exec"
	"testing"
	"time"
)

func TestEndDoesNotTargetReplacementLifetime(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	target := exec.CommandContext(ctx, "cat")
	input, err := target.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := target.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := target.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = target.Process.Kill()
		_ = target.Wait()
	}()
	id := readProcessState(target.Process.Pid)
	if id.Err != nil || id.Dead || id.Birth == "" {
		t.Fatalf("replacement target is not live: %+v", id)
	}
	p, err := Start(Spec{Argv: []string{"sh", "-c", "exit 0"}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	<-p.Exited()
	// PID reuse is nondeterministic. Bind the stale record to a real live PID
	// with a different birth token; confirmation must release only old custody.
	old := id
	old.Birth += "-previous-lifetime"
	p.pending = []Proc{{PID: target.Process.Pid, Identity: old}}
	if err := p.End(); err != nil {
		t.Fatal(err)
	}
	if len(p.pending) != 0 {
		t.Fatal("confirmed replacement retained stale custody")
	}
	if current := readProcessState(target.Process.Pid); current.Dead || current.Birth != id.Birth {
		t.Fatalf("confirmation targeted the replacement process: %+v", current)
	}
	// A native state read immediately after an erroneous KILL could still see
	// the target before signal delivery. Require work from the process itself.
	const marker = "replacement-lifetime-is-live\n"
	if _, err := input.Write([]byte(marker)); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(output).ReadString('\n'); err != nil || line != marker {
		t.Fatalf("replacement did not respond after confirmation: %q %v", line, err)
	}
}
