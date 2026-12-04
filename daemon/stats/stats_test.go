package stats_test

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
)

// sampleGap is how far apart the two snapshots in the rate test are taken.
//
// It is the one wait in this file and it is the thing under test rather than a
// synchronisation: a rate is a difference over an interval, so an interval has
// to pass for there to be one. 200ms is twenty of Linux's hundredths-of-a-
// second ticks, which is enough for a process doing nothing but spinning to
// register on a counter that coarse — and short enough that the whole suite
// does not notice.
const sampleGap = 200 * time.Millisecond

// TestABusySpinnerShowsUpAsCPU is the sampler end to end: a real child doing
// nothing but burning a processor, sampled twice, has to appear in the rates
// with a share of the machine above zero — and has to be found by a walk down
// from this test process, because that is how the daemon decides which
// processes belong to one topic.
func TestABusySpinnerShowsUpAsCPU(t *testing.T) {
	t.Parallel()

	spinner := spin(t)

	ctx := t.Context()

	before, err := stats.Sample(ctx)
	if err != nil {
		t.Fatalf("first sample: %v", err)
	}

	time.Sleep(sampleGap)

	after, err := stats.Sample(ctx)
	if err != nil {
		t.Fatalf("second sample: %v", err)
	}

	if before.CPUs < 1 {
		t.Errorf("the sample says this machine has %d processors", before.CPUs)
	}
	if before.Memory <= 0 {
		t.Errorf("the sample says this machine has %d bytes of memory", before.Memory)
	}

	found := false
	for _, one := range after.Processes {
		if one.PID != spinner {
			continue
		}
		found = true
		if one.PPID != os.Getpid() {
			t.Errorf("the spinner's parent is %d, want this test process %d", one.PPID, os.Getpid())
		}
		if one.Command == "" {
			t.Error("the spinner has no command line")
		}
		if one.Resident <= 0 {
			t.Errorf("the spinner has %d bytes resident", one.Resident)
		}
	}
	if !found {
		t.Fatalf("the sample does not contain the spinner, pid %d", spinner)
	}

	burnt := 0.0
	for _, rate := range stats.Rates(before, after) {
		if rate.PID == spinner {
			burnt = rate.Percent
		}
	}
	if burnt <= 0 {
		t.Errorf("the spinner burnt %.2f%% of the machine over %s, want more than none", burnt, sampleGap)
	}
}

// spin starts a shell doing nothing but using a processor, and returns its pid
// once it is genuinely running.
//
// The readiness line is what makes this deterministic: the shell prints it
// after it has been exec'd and immediately before it starts spinning, so a read
// of that line is proof the process the sampler is about to be asked for exists
// and is busy. Nothing here waits a guessed amount of time for that to become
// true.
func spin(t *testing.T) int {
	t.Helper()

	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("this test spins a real shell and there is no bash on PATH: %v", err)
	}

	// The context is the test's, so the shell is killed when the test ends
	// however it ends — including a failure before the cleanup below runs.
	cmd := exec.CommandContext(t.Context(), shell, "-c", "echo spinning; while :; do :; done")
	ready, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("pipe for the spinner's output: %v", err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatalf("start the spinner: %v", err)
	}
	t.Cleanup(func() {
		// Killed by the context; waited for here so that it is reaped rather
		// than left a zombie in the table the next test samples.
		_ = cmd.Wait()
	})

	line, err := bufio.NewReader(ready).ReadString('\n')
	if err != nil {
		t.Fatalf("the spinner never said it had started: %v", err)
	}
	if line != "spinning\n" {
		t.Fatalf("the spinner said %q rather than that it had started", line)
	}

	return cmd.Process.Pid
}

// TestAListeningSocketIsFoundUnderItsProcess opens a real listener in this test
// process and asks the sampler about this test process. Both address families,
// because they are two different files on Linux and two different words out of
// lsof on macOS, and a report that quietly only ever showed one of them would
// look exactly like a machine that only listens on the other.
func TestAListeningSocketIsFoundUnderItsProcess(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name     string
		on       string
		protocol string
		address  string
	}{
		{name: "IPv4", on: "127.0.0.1:0", protocol: "tcp", address: "127.0.0.1"},
		{name: "IPv6", on: "[::1]:0", protocol: "tcp6", address: "::1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var listen net.ListenConfig
			listener, err := listen.Listen(t.Context(), "tcp", test.on)
			if err != nil {
				t.Fatalf("listen on %s: %v", test.on, err)
			}
			t.Cleanup(func() { _ = listener.Close() })

			_, service, err := net.SplitHostPort(listener.Addr().String())
			if err != nil {
				t.Fatalf("split %s: %v", listener.Addr(), err)
			}
			port, err := strconv.Atoi(service)
			if err != nil {
				t.Fatalf("the listener's port %q is not a number: %v", service, err)
			}

			ports, err := stats.Ports(t.Context(), []int{os.Getpid()})
			if err != nil {
				t.Fatalf("read the listening sockets: %v", err)
			}

			here, err := os.Getwd()
			if err != nil {
				t.Fatalf("this process's working directory: %v", err)
			}
			// The kernel reports it resolved.
			here, err = filepath.EvalSymlinks(here)
			if err != nil {
				t.Fatalf("resolving this process's working directory: %v", err)
			}
			want := stats.Port{
				Protocol: test.protocol, Address: test.address, Port: port, PID: os.Getpid(), Cwd: here,
			}
			for _, one := range ports {
				if one == want {
					return
				}
			}

			t.Errorf("the listener %+v is not among the %d sockets found: %+v", want, len(ports), ports)
		})
	}
}

// TestPortsAreOnlyReportedForTheProcessesAskedAbout is the other half of the
// same question: the host sampler reports one topic's tree, so a socket held by
// a process outside the pids it was given must not be in the answer.
//
// Asked with a real, live, unrelated pid rather than with none, because none is
// a question the Linux implementation answers without looking at anything. The
// spinning shell is that pid: it exists, it is running, and it holds no
// listening socket — Go opens its descriptors close-on-exec, so the listener
// this test is holding does not survive into it.
func TestPortsAreOnlyReportedForTheProcessesAskedAbout(t *testing.T) {
	t.Parallel()

	stranger := spin(t)

	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	_, service, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("split %s: %v", listener.Addr(), err)
	}
	port, err := strconv.Atoi(service)
	if err != nil {
		t.Fatalf("the listener's port %q is not a number: %v", service, err)
	}

	held := func(pids []int) bool {
		t.Helper()

		ports, err := stats.Ports(t.Context(), pids)
		if err != nil {
			t.Fatalf("read the listening sockets of %v: %v", pids, err)
		}
		for _, one := range ports {
			if one.Port == port {
				return true
			}
		}

		return false
	}

	if held([]int{stranger}) {
		t.Errorf("port %d was reported for pid %d, which does not hold it", port, stranger)
	}
	if !held([]int{os.Getpid()}) {
		t.Errorf("port %d was not reported for pid %d, which does hold it", port, os.Getpid())
	}
}

// TestRatesRefuseARecycledPID is the reason a rate is keyed on more than a pid.
//
// The same number, a different start time and a cumulative counter that went
// backwards: that is a pid the kernel handed to somebody else between two
// samples, and subtracting one program's cpu time from another's would report a
// number that describes nothing.
func TestRatesRefuseARecycledPID(t *testing.T) {
	t.Parallel()

	at := time.Now()
	born := at.Add(-time.Hour)

	before := stats.Snapshot{
		At: at, CPUs: 4,
		Processes: []stats.Process{{PID: 4242, Started: born, CPU: 30 * time.Second}},
	}
	after := stats.Snapshot{
		At: at.Add(2 * time.Second), CPUs: 4,
		// Started an hour after the process that used to hold this pid, so a
		// different process by any tolerance either platform has.
		Processes: []stats.Process{{PID: 4242, Started: at, CPU: time.Second}},
	}

	if rates := stats.Rates(before, after); len(rates) != 0 {
		t.Errorf("a recycled pid was given a rate: %+v", rates)
	}
}

// TestRatesAreAShareOfTheWholeMachine pins the arithmetic: one second of
// processor time over one second of wall clock on a four-processor machine is a
// quarter of that machine.
func TestRatesAreAShareOfTheWholeMachine(t *testing.T) {
	t.Parallel()

	at := time.Now()
	born := at.Add(-time.Hour)

	rates := stats.Rates(
		stats.Snapshot{
			At: at, CPUs: 4,
			Processes: []stats.Process{{PID: 7, Started: born, CPU: 5 * time.Second}},
		},
		stats.Snapshot{
			At: at.Add(time.Second), CPUs: 4,
			Processes: []stats.Process{{PID: 7, Started: born, CPU: 6 * time.Second}},
		},
	)

	if len(rates) != 1 || rates[0].PID != 7 || rates[0].Percent != 25 {
		t.Errorf("one second of cpu over one second on four processors read as %+v, want 25%% for pid 7", rates)
	}
}
