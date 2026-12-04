//go:build sandboxvm

package smoke

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/instrument"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// assertSandboxInstrumented proves the real node instrumented a real VM's
// preparation: phase markers written as the node reported phases, the
// preparation's end, and a sample naming the runtime's `msb machine` process
// with its vCPU threads.
func assertSandboxInstrumented(t *testing.T, ctx context.Context, recorder *instrument.Recorder, sandbox string) {
	t.Helper()

	// The end record is written as the preparation goroutine returns, which
	// may be after the hub saw the operation succeed.
	poll := time.NewTicker(snapshotPollInterval)
	defer poll.Stop()
	var records []map[string]any
	for {
		records = instrumentationRecords(t, recorder, sandbox)
		if hasRecord(records, func(r map[string]any) bool { return r["kind"] == "end" }) {
			break
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			t.Fatalf("no end record for %s: %v", sandbox, ctx.Err())
		}
	}
	// One sample taken now, while the VM certainly runs.
	recorder.Sample()
	records = instrumentationRecords(t, recorder, sandbox)

	if !hasRecord(records, func(r map[string]any) bool { return r["kind"] == "phase" && r["phase"] == protocol.PhaseCloning }) {
		t.Fatalf("no %q phase marker in %s's instrumentation", protocol.PhaseCloning, sandbox)
	}
	if !hasRecord(records, func(r map[string]any) bool { return r["kind"] == "end" && r["outcome"] == "ready" }) {
		t.Fatalf("no ready end record in %s's instrumentation", sandbox)
	}
	last := records[len(records)-1]
	if last["kind"] != "sample" {
		t.Fatalf("last record = %v, want the sample just taken", last)
	}
	// The kernel's own answer where it gives one, the sysctl; without it the
	// release decides, which instrument.PredatesDelayAccountingSysctl covers.
	want := false
	delay, err := os.ReadFile("/proc/sys/kernel/task_delayacct")
	switch {
	case err == nil:
		want = strings.TrimSpace(string(delay)) == "1"
	case os.IsNotExist(err):
		release, err := os.ReadFile("/proc/sys/kernel/osrelease")
		if err != nil {
			t.Fatal(err)
		}
		cmdline, err := os.ReadFile("/proc/cmdline")
		if err != nil {
			t.Fatal(err)
		}
		want = instrument.PredatesDelayAccountingSysctl(string(release)) &&
			!slices.Contains(strings.Fields(string(cmdline)), "nodelayacct")
	default:
		t.Fatal(err)
	}
	if last["delayacct"] != want {
		t.Fatalf("delayacct = %v, want %v", last["delayacct"], want)
	}
	msb, ok := last["msb"].(map[string]any)
	if !ok {
		t.Fatalf("a sample of the running VM names no msb process: %v", last)
	}
	vcpu := 0.0
	for name, raw := range msb["threads"].(map[string]any) {
		if strings.HasPrefix(name, "fc_vcpu") {
			vcpu += raw.(map[string]any)["cpuSeconds"].(float64)
		}
	}
	if vcpu <= 0 {
		t.Fatalf("no vCPU thread time in the msb process's threads: %v", msb["threads"])
	}
}

func instrumentationRecords(t *testing.T, recorder *instrument.Recorder, sandbox string) []map[string]any {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(recorder.Root(), sandbox, "samples.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(content), "\n")
	// The last element is empty, or a line the recorder is still writing.
	lines = lines[:len(lines)-1]
	records := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("%s's instrumentation has a line that is not JSON: %q: %v", sandbox, line, err)
		}
		records = append(records, record)
	}
	return records
}

func hasRecord(records []map[string]any, match func(map[string]any) bool) bool {
	for _, record := range records {
		if match(record) {
			return true
		}
	}
	return false
}
