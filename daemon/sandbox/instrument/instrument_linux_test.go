package instrument

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// helperEnv makes the test binary, started under an `msb machine` command
// line, wait for its standard input to close instead of running tests.
const helperEnv = "DISTRIBUTED_INSTRUMENT_TEST_MACHINE"

// helperReady is the line the stand-in writes to standard output once it
// runs.
const helperReady = "ready\n"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		if _, err := os.Stdout.WriteString(helperReady); err != nil {
			os.Exit(1)
		}
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// startMachine runs this test binary as a process whose command line is the
// runtime's `msb machine --name <sandbox>`, and returns it with a function
// that ends it. It returns once the stand-in has written its ready line:
// exec.Cmd.Start returns when the kernel has replaced the program, which is
// before /proc/<pid>/cmdline carries the new arguments.
func startMachine(t *testing.T, sandbox string) (*exec.Cmd, func()) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := &exec.Cmd{
		Path: self,
		Args: []string{filepath.Join(t.TempDir(), "msb"), "machine", "--debug", "--name", sandbox, "--sandbox-id", "1"},
		Env:  append(os.Environ(), helperEnv+"=1"),
	}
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
	stop := func() {
		_ = stdin.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("machine stand-in: %v", err)
		}
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			stop()
		}
	})
	ready := make([]byte, len(helperReady))
	if _, err := io.ReadFull(stdout, ready); err != nil || string(ready) != helperReady {
		t.Fatalf("machine stand-in did not start: read %q, %v", ready, err)
	}
	return cmd, stop
}

func TestMachinePID(t *testing.T) {
	name := "distributed-lookup-" + filepath.Base(t.TempDir())
	cmd, stop := startMachine(t, name)
	// A second name with the same prefix must never be mistaken for the target.
	startMachine(t, name+"-other")
	pid, err := MachinePID(name)
	if err != nil || pid != cmd.Process.Pid {
		t.Fatalf("MachinePID(%q) = %d, %v; want %d", name, pid, err, cmd.Process.Pid)
	}
	stop()
	if pid, err := MachinePID(name); err == nil || pid != 0 {
		t.Fatalf("exited machine lookup = %d, %v; want missing process", pid, err)
	}
}

func recorder(t *testing.T) *Recorder {
	t.Helper()
	r, err := New(filepath.Join(t.TempDir(), "instrumentation"), t.TempDir(), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// records reads every record of a sandbox, archives first, in write order.
func records(t *testing.T, r *Recorder, sandbox string) []map[string]any {
	t.Helper()
	dir := filepath.Join(r.Root(), sandbox)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	// Archive names sort by rotation time; the current file is the newest.
	slices.Sort(names)
	if slices.Contains(names, currentFile) {
		names = append(slices.DeleteFunc(names, func(n string) bool { return n == currentFile }), currentFile)
	}

	var out []map[string]any
	for _, name := range names {
		var source io.Reader
		file, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		switch {
		case name == currentFile:
			source = file
		case strings.HasSuffix(name, ".jsonl.gz"):
			zipped, err := gzip.NewReader(file)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			source = zipped
		default:
			t.Fatalf("unexpected file %s in %s", name, dir)
		}
		scanner := bufio.NewScanner(source)
		scanner.Buffer(nil, MaxFileBytes)
		for scanner.Scan() {
			var record map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
				t.Fatalf("%s: %q is not JSON: %v", name, scanner.Text(), err)
			}
			out = append(out, record)
		}
		if err := scanner.Err(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	return out
}

func kinds(records []map[string]any) []string {
	var out []string
	for _, record := range records {
		out = append(out, record["kind"].(string))
	}
	return out
}

func TestRecorderSamplesTheSandboxProcessAndPhases(t *testing.T) {
	t.Parallel()

	const sandbox = "distributed-topic-tpc_sample-g1"
	r := recorder(t)
	r.Begin(sandbox)
	r.Phase(sandbox, "preparing image", "pulling example")
	// Repeated progress under one phase is not a new phase.
	r.Phase(sandbox, "preparing image", "pulling example")
	r.Sample()

	machine, stop := startMachine(t, sandbox)
	r.Phase(sandbox, "booting", "booting")
	r.Sample()
	r.End(sandbox, "ready")
	r.Sample()
	if !r.Active()[sandbox] {
		t.Fatal("a sandbox whose process runs stopped being tracked when its preparation ended")
	}

	stop()
	r.Sample()
	if r.Active()[sandbox] {
		t.Fatal("a sandbox whose preparation ended and whose process is gone is still tracked")
	}
	// An untracked sandbox writes nothing more.
	r.Phase(sandbox, "late", "late")
	r.Sample()

	got := records(t, r, sandbox)
	want := []string{"phase", "sample", "phase", "sample", "end", "sample", "sample"}
	if !slices.Equal(kinds(got), want) {
		t.Fatalf("record kinds = %v, want %v", kinds(got), want)
	}
	if got[0]["phase"] != "preparing image" || got[0]["detail"] != "pulling example" {
		t.Fatalf("first phase marker = %v", got[0])
	}
	if got[4]["outcome"] != "ready" {
		t.Fatalf("end record = %v", got[4])
	}
	if got[1]["msb"] != nil {
		t.Fatalf("a sample before the process existed names one: %v", got[1]["msb"])
	}

	delay := kernelAccountsDelays(t)
	sample := got[3]
	if sample["delayacct"] != delay {
		t.Fatalf("delayacct = %v, want %v as the kernel says", sample["delayacct"], delay)
	}
	msb, ok := sample["msb"].(map[string]any)
	if !ok {
		t.Fatalf("a sample while the process ran has no msb: %v", sample)
	}
	if int(msb["pid"].(float64)) != machine.Process.Pid {
		t.Fatalf("msb pid = %v, want %d", msb["pid"], machine.Process.Pid)
	}
	if rss, ok := msb["rssKb"].(float64); !ok || rss <= 0 {
		t.Fatalf("msb rssKb = %v, want > 0", msb["rssKb"])
	}
	if _, ok := msb["cpuSeconds"].(float64); !ok {
		t.Fatalf("msb cpuSeconds = %v, want a number", msb["cpuSeconds"])
	}
	if _, ok := msb["io"].(map[string]any)["rchar"]; !ok {
		t.Fatalf("msb io has no rchar: %v", msb["io"])
	}
	threads := msb["threads"].(map[string]any)
	if len(threads) == 0 {
		t.Fatal("msb has no threads")
	}
	for name, raw := range threads {
		group := raw.(map[string]any)
		if group["count"].(float64) < 1 {
			t.Fatalf("thread group %q count = %v", name, group["count"])
		}
		if _, has := group["blkioSeconds"]; has != delay {
			t.Fatalf("thread group %q has blkioSeconds = %v with delay accounting %v", name, has, delay)
		}
	}

	host := sample["host"].(map[string]any)
	// The disk behind the runtime home is recorded wherever it is a block
	// device the kernel lists.
	if device := diskName(r.msbHome); device != "" {
		disk, ok := host["disk"].(map[string]any)
		if !ok || disk["device"] != device {
			t.Fatalf("host disk = %v, want %s's counters", host["disk"], device)
		}
	}
	cpu := host["cpuTicks"].(map[string]any)
	for _, field := range []string{"user", "system", "idle", "iowait"} {
		if _, ok := cpu[field]; !ok {
			t.Fatalf("host cpuTicks has no %s: %v", field, cpu)
		}
	}
	if _, ok := host["memoryKb"].(map[string]any)["MemAvailable"]; !ok {
		t.Fatalf("host memoryKb has no MemAvailable: %v", host["memoryKb"])
	}
	if _, err := os.Stat("/proc/pressure/io"); err == nil {
		if _, ok := host["pressure"].(map[string]any)["io"]; !ok {
			t.Fatalf("host pressure has no io although /proc/pressure/io exists: %v", host["pressure"])
		}
	}
}

func TestRecorderStopsTrackingAPreparationThatNeverBooted(t *testing.T) {
	t.Parallel()

	const sandbox = "distributed-topic-tpc_failed-g1"
	r := recorder(t)
	r.Begin(sandbox)
	r.End(sandbox, "failed")
	r.Sample()
	if r.Active()[sandbox] {
		t.Fatal("a failed preparation without a process is still tracked")
	}
	if got := kinds(records(t, r, sandbox)); !slices.Equal(got, []string{"end", "sample"}) {
		t.Fatalf("record kinds = %v", got)
	}
}

func TestRecorderRotatesAndCompresses(t *testing.T) {
	t.Parallel()

	const sandbox = "distributed-topic-tpc_rotate-g1"
	r := recorder(t)
	// A small limit, so a handful of samples rotates several times.
	r.maxBytes = 4 << 10
	clock := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	r.now = func() time.Time {
		clock = clock.Add(time.Second)
		return clock
	}
	r.Begin(sandbox)
	const samples = 40
	for range samples {
		r.Sample()
	}
	r.compressing.Wait()

	entries, err := os.ReadDir(filepath.Join(r.Root(), sandbox))
	if err != nil {
		t.Fatal(err)
	}
	archives := 0
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v, want 0600", entry.Name(), info.Mode().Perm())
		}
		switch {
		case entry.Name() == currentFile:
		case strings.HasPrefix(entry.Name(), "samples-") && strings.HasSuffix(entry.Name(), ".jsonl.gz"):
			archives++
		default:
			t.Fatalf("unexpected file %s after rotation", entry.Name())
		}
	}
	if archives < 2 {
		t.Fatalf("%d archives after %d samples at a %d byte limit, want at least 2", archives, samples, r.maxBytes)
	}
	if got := len(records(t, r, sandbox)); got != samples {
		t.Fatalf("%d records across the files, want %d", got, samples)
	}
}

// kernelAccountsDelays reads the kernel's own answer where it gives one: the
// sysctl. Without it the release decides (see PredatesDelayAccountingSysctl).
func kernelAccountsDelays(t *testing.T) bool {
	t.Helper()
	value, err := os.ReadFile("/proc/sys/kernel/task_delayacct")
	if err == nil {
		return strings.TrimSpace(string(value)) == "1"
	}
	if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return PredatesDelayAccountingSysctl(read("/proc/sys/kernel/osrelease")) &&
		!slices.Contains(strings.Fields(read("/proc/cmdline")), "nodelayacct")
}

func TestPredatesDelayAccountingSysctl(t *testing.T) {
	t.Parallel()

	for release, want := range map[string]bool{
		"5.10.0-21-amd64\n":     true,
		"4.18.0-513.el8.x86_64": true,
		"5.13.19":               true,
		"5.14.0-362.el9.x86_64": false,
		"6.8.0-45-generic":      false,
		"7.0.0-38-generic":      false,
		"":                      false,
		"not a release":         false,
	} {
		if got := PredatesDelayAccountingSysctl(release); got != want {
			t.Errorf("PredatesDelayAccountingSysctl(%q) = %v, want %v", release, got, want)
		}
	}
}

func TestStopEndsSamplingAndClosesTheFile(t *testing.T) {
	t.Parallel()

	const sandbox = "distributed-topic-tpc_stop-g1"
	r := recorder(t)
	r.Begin(sandbox)
	r.Sample()
	r.Stop(sandbox)
	if r.Active()[sandbox] {
		t.Fatal("a stopped sandbox is still tracked")
	}
	r.Phase(sandbox, "booting", "booting")
	r.Sample()
	if got := kinds(records(t, r, sandbox)); !slices.Equal(got, []string{"sample"}) {
		t.Fatalf("record kinds = %v, want only the sample before Stop", got)
	}
}

// The test process's own cgroup is read when the host has the unified
// hierarchy, and nothing is invented when it does not.
func TestReadCgroupOfThisProcess(t *testing.T) {
	t.Parallel()

	var path string
	for line := range strings.SplitSeq(read("/proc/self/cgroup"), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			path = rest
		}
	}
	cgroup := readCgroup()
	if _, err := os.Stat(filepath.Join("/sys/fs/cgroup", path, "cpu.stat")); path == "" || err != nil {
		if cgroup != nil && path == "" {
			t.Fatalf("a cgroup was read without a unified hierarchy entry: %+v", cgroup)
		}
		return
	}
	if cgroup == nil {
		t.Fatalf("no cgroup read for %s", path)
	}
	if cgroup.Path != path {
		t.Fatalf("cgroup path = %q, want %q", cgroup.Path, path)
	}
	if _, ok := cgroup.CPU["usage_usec"]; !ok {
		t.Fatalf("cgroup cpu.stat has no usage_usec: %v", cgroup.CPU)
	}
}

func TestNothingIsRecordedAfterRunEnds(t *testing.T) {
	t.Parallel()

	const sandbox = "distributed-topic-tpc_closed-g1"
	r := recorder(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx)
	}()
	r.Begin(sandbox)
	cancel()
	<-done

	r.Begin(sandbox)
	r.Phase(sandbox, "booting", "booting")
	r.End(sandbox, "ready")
	r.Sample()
	if len(r.Active()) != 0 {
		t.Fatalf("sandboxes tracked after Run ended: %v", r.Active())
	}
	if _, err := os.Stat(filepath.Join(r.Root(), sandbox)); !os.IsNotExist(err) {
		t.Fatalf("a directory was written for %s after Run ended: %v", sandbox, err)
	}
}

func TestMachineName(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		argv []string
		want string
	}{
		{[]string{"/opt/runtime/bin/msb", "machine", "--name", "box", "--sandbox-id", "1"}, "box"},
		{[]string{"msb", "machine", "--trace", "--name=box"}, "box"},
		{[]string{"/usr/bin/msb", "sandbox", "list", "--name", "box"}, ""},
		{[]string{"/usr/bin/not-msb", "machine", "--name", "box"}, ""},
		{[]string{"msb", "machine", "--name"}, ""},
		{[]string{"msb"}, ""},
	} {
		if got := machineName(test.argv); got != test.want {
			t.Errorf("machineName(%q) = %q, want %q", test.argv, got, test.want)
		}
	}
}

func TestParseDiskstats(t *testing.T) {
	t.Parallel()

	const text = `259       0 nvme0n1 100 5 2000 30 200 7 4000 60 1 90 120 0 0 0 0 12 34
259       1 nvme0n1p1 1 0 8 0 0 0 0 0 0 1 1 0 0 0 0 0 0
   8       0 sda 3 0 24 1 4 0 32 2 0 5 6`
	disk := parseDiskstats(text, "nvme0n1")
	if disk == nil {
		t.Fatal("nvme0n1 not found")
	}
	if disk.Reads != 100 || disk.ReadBytes != 2000*sectorBytes || disk.Writes != 200 || disk.WriteBytes != 4000*sectorBytes ||
		disk.InFlight != 1 || disk.IOMs != 90 || disk.WeightedMs != 120 {
		t.Fatalf("nvme0n1 = %+v", disk)
	}
	if disk.Flushes == nil || *disk.Flushes != 12 || disk.FlushMs == nil || *disk.FlushMs != 34 {
		t.Fatalf("nvme0n1 flushes = %v, %v; want 12, 34", disk.Flushes, disk.FlushMs)
	}
	// A kernel before 5.5 reports no flush counters; they are null, not zero.
	old := parseDiskstats(text, "sda")
	if old == nil || old.Flushes != nil || old.FlushMs != nil {
		t.Fatalf("sda = %+v, want flushes absent", old)
	}
	if parseDiskstats(text, "vda") != nil {
		t.Fatal("found a device that is not listed")
	}
	// A counter that does not parse is no disk, not zeros.
	if bad := parseDiskstats("8 0 sdb 3 0 x 1 4 0 32 2 0 5 6", "sdb"); bad != nil {
		t.Fatalf("an unparsable line read as %+v", bad)
	}
}

// The disk of the root filesystem is named when the kernel lists its device
// under /sys/dev/block, and nothing is invented when it does not.
func TestDiskNameFollowsSysDevBlock(t *testing.T) {
	t.Parallel()

	var st unix.Stat_t
	if err := unix.Stat("/", &st); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(sysBlock(st.Dev))
	name := diskName("/")
	switch {
	case err == nil && name == "":
		t.Fatalf("%s exists but no disk was named", sysBlock(st.Dev))
	case err != nil && name != "":
		t.Fatalf("named disk %q for a device without %s", name, sysBlock(st.Dev))
	}
	if name != "" && !strings.Contains(read("/proc/diskstats"), " "+name+" ") {
		t.Fatalf("disk %q is not in /proc/diskstats", name)
	}
}

func TestParseStatRefusesAnUnparsableField(t *testing.T) {
	t.Parallel()

	fields := make([]string, 50)
	for i := range fields {
		fields[i] = "0"
	}
	line := "42 (fc_vcpu 0) S " + strings.Join(fields, " ")
	if comm, _, ok := parseStat(line); !ok || comm != "fc_vcpu 0" {
		t.Fatalf("parseStat(%q) = %q, %v", line, comm, ok)
	}
	// After the state (field 3), fields[0] is field 4, so utime (field 14) is fields[10].
	fields[10] = "garbage"
	if _, _, ok := parseStat("42 (fc_vcpu 0) S " + strings.Join(fields, " ")); ok {
		t.Fatal("a stat line with an unparsable utime read as valid")
	}
}

func TestParsePressure(t *testing.T) {
	t.Parallel()

	p := parsePressure("some avg10=1.50 avg60=0.20 avg300=0.00 total=12345\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=99\n")
	if p["some"]["avg10"] != 1.5 || p["some"]["total"] != 12345 || p["full"]["total"] != 99 {
		t.Fatalf("pressure = %v", p)
	}
	if parsePressure("") != nil {
		t.Fatal("a missing pressure file parsed as present")
	}
}
