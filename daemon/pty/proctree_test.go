package pty_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
)

// Ending a process is tested against real processes and nothing else. A fake
// process tree would be a fake of exactly the thing that has been wrong: what
// the kernel does with a harness's descendants when the harness is killed.
//
// Both ordinary and detached descendants must be captured and ended. Process
// groups are not ownership boundaries: private work may leave the root group.

// escapeeEnv turns this test binary into the harness for the second of those.
const escapeeEnv = "DISTRIBUTED_TEST_ESCAPEE"

// spawnerEnv turns it into the harness for the third: a tree that is still
// making processes while it is being ended. spawnerFile says where to record
// them.
const (
	spawnerEnv  = "DISTRIBUTED_TEST_SPAWNER"
	spawnerFile = "DISTRIBUTED_TEST_SPAWNER_FILE"
)

// TestMain re-enters as a harness when asked to.
//
// A shell cannot be talked into leaving its process group without a controlling
// terminal it does not have here, and `setsid` is a Linux program this daemon's
// other platform does not ship — so the one program certain to exist on the
// machine running the test is the test.
func TestMain(m *testing.M) {
	if os.Getenv(escapeeEnv) == "1" {
		escapee()

		return
	}
	if os.Getenv(spawnerEnv) == "1" {
		spawner()

		return
	}

	os.Exit(m.Run())
}

// escapee starts a child in a session of its own, says where both of them are,
// and waits to be killed. Setsid is what puts the child beyond `kill(-pgid)` on
// this process's group, which is the case the captured list exists for.
func escapee() {
	// Context.Background rather than a deadline: this child's whole job is to
	// still be running when somebody tries to end it.
	child := exec.CommandContext(context.Background(), "sleep", "300")
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		fmt.Printf("escapee failed: %v\n", err)

		return
	}

	fmt.Printf("harness %d\nescapee %d\n", os.Getpid(), child.Process.Pid)

	// Wait on actual external work. An empty select leaves every Go goroutine
	// asleep and can terminate this helper through deadlock detection instead
	// of keeping it alive until the test ends its process tree.
	err := child.Wait()
	fmt.Printf("reaped %d\n", child.Process.Pid)
	if err != nil {
		fmt.Printf("escapee child ended: %v\n", err)
	}
}

// spawnKeep is how long a spawned child would live if nothing killed it. Long
// enough that anything still alive when the test looks is a survivor rather
// than a process that simply finished.
const spawnKeep = "300"

// spawnMost bounds the storm. Reached only if nothing ends it, which is not
// what this fixture is for — the test kills it long before, and this is here so
// a test that fails to does not fill the machine.
const spawnMost = 400

// spawnEvery paces it, so that the storm is still going when the kill starts
// rather than being over before it. Reading the process table is the slow part
// of ending a tree, and this is what puts new processes inside that window.
const spawnEvery = 5 * time.Millisecond

// spawner makes a new session-of-its-own child every few milliseconds and
// records each one, until it is killed.
//
// This is the case a capture taken before anything was signalled cannot cover
// on its own: these children are born after the read, and setsid puts them
// beyond the process group as well. Recorded to a file rather than printed,
// because what this proves is about every one of them and a PTY is free to
// drop nothing but is not free of buffering.
func spawner() {
	record, err := os.OpenFile(os.Getenv(spawnerFile), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Printf("spawner failed: %v\n", err)

		return
	}

	fmt.Printf("harness %d\n", os.Getpid())

	for range spawnMost {
		// Context.Background, like the escapee's: a child whose whole job is to
		// still be running when somebody tries to end it.
		child := exec.CommandContext(context.Background(), "sleep", spawnKeep)
		child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := child.Start(); err != nil {
			fmt.Printf("spawner failed: %v\n", err)

			return
		}

		// Written before the next one is started, so the file is always a
		// superset of what is alive: a child killed before its line was written
		// is a child nothing asserts about, and one alive with no line would be
		// the failure this cannot see.
		if _, err := fmt.Fprintf(record, "%d\n", child.Process.Pid); err != nil {
			fmt.Printf("spawner failed: %v\n", err)

			return
		}
		// The parent reads these writes through the same kernel; this temporary
		// record needs visibility, not crash durability. A disk flush here can
		// stall the spawner before the test has processes to end.

		time.Sleep(spawnEvery)
	}

	select {}
}

// recorded is the pids a spawner wrote down.
func recorded(t *testing.T, path string) []int {
	t.Helper()

	body, err := os.ReadFile(path) //nolint:gosec // a file this test told the fixture to write
	if err != nil {
		t.Fatalf("read the spawner's record: %v", err)
	}

	pids := []int{}
	for _, line := range strings.Fields(string(body)) {
		pid, err := strconv.Atoi(line)
		if err != nil {
			t.Fatalf("the spawner recorded %q as a pid: %v", line, err)
		}
		pids = append(pids, pid)
	}

	return pids
}

// tree is a shell that starts a child and a grandchild, prints all three pids,
// and then waits forever. `wait` is what makes the root stay alive; the two
// sleeps are what a real harness leaves behind — a build, a dev server, a test
// run — and neither of them is reached by killing the process on the PTY.
const tree = `
echo "root $$"
sleep 300 &
echo "kid $!"
sh -c 'sleep 300 & echo "grandkid $!"; wait' &
echo "middle $!"
wait
`

// named reads the "<name> <pid>" lines a harness printed to its terminal.
//
// Anchored to the end of the line, because a PTY read splits wherever it likes:
// an unanchored match against a chunk that ended mid-number yields a shorter
// number that still parses, still counts, and still names some process — which
// this test would then send SIGKILL to.
func named(t *testing.T, seen string, want ...string) map[string]int {
	t.Helper()

	pids := map[string]int{}
	for _, line := range regexp.MustCompile(`(\w+) (\d+)\r?\n`).FindAllStringSubmatch(seen, -1) {
		pid, err := strconv.Atoi(line[2])
		if err != nil {
			t.Fatalf("the harness printed %q as a pid: %v", line[2], err)
		}
		pids[line[1]] = pid
	}

	for _, name := range want {
		pid, said := pids[name]
		if !said {
			t.Fatalf("the harness never named %s; it said %q", name, seen)
		}
		// The precondition this test can otherwise pass without: these have to
		// be running before killing them proves anything.
		if !alive(pid) {
			t.Fatalf("%s (%d) was not running before the kill", name, pid)
		}
	}

	return pids
}

// namesEveryChild is whether a tree read names each of the fixture's children
// (by the pid it printed) with the command it was told to run.
func namesEveryChild(found []pty.Proc, pids map[string]int, running map[string]string) bool {
	commands := map[int]string{}
	for _, one := range found {
		commands[one.PID] = one.Command
	}
	for name, want := range running {
		if !strings.Contains(commands[pids[name]], want) {
			return false
		}
	}

	return true
}

// alive is whether the kernel still has a process with this id. Signal zero
// performs the permission checks and delivers nothing.
func alive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// waitFor blocks until something a fixture does off its own bat has happened.
// Nothing signals it, so asking repeatedly is the only way to know.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()

	deadline := time.Now().Add(testTimeout)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// pidLine is a marker followed by a pid, on a line of its own that has ended.
//
// Both ends matter. The terminator is the one `named` insists on above, for the
// reason given there: a PTY splits a read wherever it likes, and a number that
// arrived half-written is still a number. The anchor is because `kid ` is the
// tail of `grandkid `, so an unanchored wait for the one is satisfied by the
// other — which is not a wait at all, and hid the real cause of a flake here
// by reporting the wrong marker as the missing one.
func pidLine(marker string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(marker) + `\d+\r?\n`)
}

// `kid ` is the tail of `grandkid `, and an unanchored wait for the one is
// satisfied by the other. That is not a wait, and it is worse than not waiting:
// it reports the wrong marker as the missing one, which is how a lost `kid`
// line came to be diagnosed as a missing `middle`.
func TestWaitingForOneMarkerIsNotSatisfiedByAnother(t *testing.T) {
	grandkid := "grandkid 4321\r\n"

	if pidLine("kid ").MatchString(grandkid) {
		t.Errorf("waiting for `kid ` was satisfied by %q", grandkid)
	}
	if !pidLine("grandkid ").MatchString(grandkid) {
		t.Errorf("waiting for `grandkid ` was not satisfied by %q", grandkid)
	}
	if !pidLine("kid ").MatchString("kid 1234\r\n") {
		t.Error("waiting for `kid ` was not satisfied by its own line")
	}
}

// watch reads a process's output until every marker has been named with a pid,
// on a line that has ended.
//
// The attachment comes from `startAttached` rather than from `Attach`, because
// these harnesses print their pids the instant they start: attaching afterwards
// races that first write and loses it, and a lost pid line is a test that fails
// saying a process was never named.
//
// Waiting for the line rather than the marker is what keeps this in step with
// `named`. Waiting for `escapee ` returns the moment those eight bytes land,
// which can be before the digits after them and their newline — and `named`
// then refuses to read a line it is looking straight at.
func watch(t *testing.T, a *pty.Attachment, markers ...string) string {
	t.Helper()

	d := newDrain(a)
	seen := ""
	for _, marker := range markers {
		seen = d.waitForMatch(t, pidLine(marker))
	}

	return seen
}

// The race that made this necessary, against a real PTY.
//
// The fixture writes the pid and its newline in two writes with a pause
// between, which is what a loaded runner does to one write by splitting the
// read. `watch` has to still be waiting when the first half lands, because
// `named` cannot read a pid out of a line that has not ended — and a `watch`
// that returns early hands it exactly that and is told the process was never
// named.
//
// Deterministic in both directions: waiting for the bare marker returns before
// the sleep and fails, waiting for the line returns after it and passes.
func TestWatchWaitsForTheEndOfTheLine(t *testing.T) {
	// Three writes with pauses between them: the marker, then the pid, then the
	// newline. One write split by a slow read looks exactly like this.
	_, a := startAttached(t, "sh", "-c",
		`printf 'harness '; sleep 1; printf '%d' "$$"; sleep 1; printf '\n'; sleep 30`)

	pids := named(t, watch(t, a, "harness "), "harness")

	if !alive(pids["harness"]) {
		t.Errorf("harness (%d) is not a running process", pids["harness"])
	}
}

func TestEndingAProcessKillsEveryProcessItStarted(t *testing.T) {
	script := filepath.Join(t.TempDir(), "tree.sh")
	if err := os.WriteFile(script, []byte(tree), 0o700); err != nil { //nolint:gosec // a script this test is about to run
		t.Fatalf("write the script: %v", err)
	}

	s, a := startAttached(t, "sh", script)
	pids := named(t, watch(t, a, "kid ", "middle ", "grandkid "), "kid", "middle", "grandkid")

	if err := s.End(); err != nil {
		t.Fatalf("End: %v", err)
	}

	for name, pid := range pids {
		if alive(pid) {
			t.Errorf("%s (%d) survived", name, pid)
		}
	}

	if code := s.ExitCode(); code != 137 {
		t.Errorf("exit code = %d, want 137 (SIGKILL)", code)
	}
}

// A descendant that left the process group is the case the group kill cannot
// reach, and the only thing that does is the list captured before anything was
// signalled.
func TestEndingAProcessReachesAChildThatLeftTheGroup(t *testing.T) {
	s, a, err := pty.StartAttached(pty.Spec{
		Argv: []string{os.Args[0]},
		Env:  append(os.Environ(), escapeeEnv+"=1"),
		Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatalf("start the harness: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	t.Cleanup(a.Detach)

	pids := named(t, watch(t, a, "harness ", "escapee "), "harness", "escapee")

	// The assertion that makes the rest of this test mean what it says. Without
	// it, a harness that failed to detach its child would leave this passing on
	// the group kill alone and prove nothing about the sweep.
	harness, err := syscall.Getpgid(pids["harness"])
	if err != nil {
		t.Fatalf("read the harness's process group: %v", err)
	}
	escaped, err := syscall.Getpgid(pids["escapee"])
	if err != nil {
		t.Fatalf("read the escapee's process group: %v", err)
	}
	if harness == escaped {
		t.Fatalf("the escapee is in group %d, the same as the harness: it never left", escaped)
	}

	if err := s.End(); err != nil {
		// Failure evidence identifies this fixture's two roles without dumping
		// command arguments or the invoking runner's environment.
		for _, name := range []string{"harness", "escapee"} {
			id := pty.ReadProcessState(pids[name])
			t.Logf("%s pid=%d ppid=%d pgid=%d birth=%s stopped=%t dead=%t state_error=%v", name, pids[name], id.PPID, id.PGID, id.Birth, id.Stopped, id.Dead, id.Err)
		}
		t.Fatalf("End: %v", err)
	}

	for name, pid := range pids {
		if alive(pid) {
			t.Errorf("%s (%d) survived", name, pid)
		}
	}
}

func TestEndingFixtureWaitsForItsEscapedChild(t *testing.T) {
	home := t.TempDir()
	env := append(os.Environ(), escapeeEnv+"=1", "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_DATA_HOME="+filepath.Join(home, "data"), "XDG_STATE_HOME="+filepath.Join(home, "state"))
	s, a, err := pty.StartAttached(pty.Spec{Argv: []string{os.Args[0]}, Env: env, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	t.Cleanup(a.Detach)
	d := newDrain(a)
	pids := named(t, d.waitForMatch(t, pidLine("escapee ")), "harness", "escapee")
	tree, err := s.Tree()
	if err != nil {
		t.Fatal(err)
	}
	var captured pty.Proc
	for _, one := range tree {
		if one.PID == pids["escapee"] {
			captured = one
		}
	}
	if captured.Identity.Birth == "" || captured.PPID != pids["harness"] || captured.Identity.PGID == pids["harness"] {
		t.Fatalf("fixture did not establish a live escaped child: pid=%d ppid=%d pgid=%d birth=%s", captured.PID, captured.PPID, captured.Identity.PGID, captured.Identity.Birth)
	}
	t.Cleanup(func() {
		if current := pty.ReadProcessState(captured.PID); current.Birth == captured.Identity.Birth && !current.Dead {
			_ = syscall.Kill(captured.PID, syscall.SIGKILL)
		}
	})
	// Signal only this fixture's verified child, not its group or parent.
	current := pty.ReadProcessState(captured.PID)
	if current.Dead || current.Birth != captured.Identity.Birth {
		t.Fatal("escaped child changed before fixture lifecycle proof")
	}
	if pidLine("reaped ").MatchString(d.seen.String()) {
		t.Fatal("fixture reported reaping a live child")
	}
	select {
	case <-s.Exited():
		t.Fatal("fixture exited before its child ended")
	default:
	}
	if err := syscall.Kill(captured.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	seen := d.waitForMatch(t, pidLine("reaped "))
	if strings.TrimSpace(pidLine("reaped ").FindString(seen)) != fmt.Sprintf("reaped %d", captured.PID) {
		t.Fatal("fixture reaped a different child")
	}
	select {
	case <-s.Exited():
	case <-time.After(testTimeout):
		t.Fatal("fixture did not return after reaping its child")
	}
	if s.ExitCode() != 0 {
		t.Fatalf("fixture exited independently of its child wait: %d", s.ExitCode())
	}
}

// A tree still making processes while it is being ended, which is the case the
// capture alone cannot cover: each of these children is born after the read
// that would have named it, and setsid puts it beyond the process group too.
//
// What is asserted is total — every process the fixture wrote down is gone —
// and the fixture writes each one down before starting the next, so the file is
// always a superset of what is alive. A kill that captured once and signalled
// afterwards leaves the ones born in between, and they are in this file.
func TestEndingATreeThatIsStillForkingLeavesNothingBehind(t *testing.T) {
	record := filepath.Join(t.TempDir(), "spawned")
	if err := os.WriteFile(record, nil, 0o600); err != nil {
		t.Fatalf("make the spawner's record: %v", err)
	}

	s, a, err := pty.StartAttached(pty.Spec{
		Argv: []string{os.Args[0]},
		Env:  append(os.Environ(), spawnerEnv+"=1", spawnerFile+"="+record),
		Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatalf("start the harness: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	t.Cleanup(a.Detach)
	// Whatever this test leaves behind, it leaves behind on somebody's machine.
	t.Cleanup(func() {
		for _, pid := range recorded(t, record) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	named(t, watch(t, a, "harness "), "harness")

	// Wait until the storm is really a storm. Ending a tree that had not yet
	// made anything would pass on the empty case and prove nothing.
	waitFor(t, "the harness to start spawning", func() bool {
		return len(recorded(t, record)) >= 3
	})

	if err := s.End(); err != nil {
		t.Fatalf("End: %v", err)
	}

	spawned := recorded(t, record)
	if len(spawned) < 3 {
		t.Fatalf("the harness recorded %d processes; there is nothing to prove", len(spawned))
	}

	survived := []int{}
	for _, pid := range spawned {
		if alive(pid) {
			survived = append(survived, pid)
		}
	}
	if len(survived) > 0 {
		t.Errorf("%d of %d spawned processes survived: %v", len(survived), len(spawned), survived)
	}
}

// The tree, read rather than killed. This is what the app asks before it offers
// to end anything, so the shape of the answer is the whole of it: the process
// on the PTY first, everything under it after, and a command line against each
// that says which process it is.
func TestTheTreeNamesTheShellAndEverythingUnderIt(t *testing.T) {
	script := filepath.Join(t.TempDir(), "tree.sh")
	if err := os.WriteFile(script, []byte(tree), 0o700); err != nil { //nolint:gosec // a script this test is about to run
		t.Fatalf("write the script: %v", err)
	}

	s, a := startAttached(t, "sh", script)
	pids := named(t, watch(t, a, "root ", "kid ", "middle ", "grandkid "),
		"root", "kid", "middle", "grandkid")

	// What each is running, rather than "something": the fixture's two sleeps
	// and the shell between them are three different command lines, and a check
	// loose enough to accept any of them for any of them would also accept the
	// wrong pid against the wrong process. `sh` alone would not do it either —
	// the script's own path ends in `.sh`, so every process here contains it.
	running := map[string]string{
		"kid":      "sleep 300",
		"grandkid": "sleep 300",
		"middle":   "sh -c",
	}

	// The markers say the children were forked, not that they have exec'd:
	// the shell prints `$!` the instant the fork returns, and for a moment the
	// child is still a copy of the script's shell. A tree read in that moment
	// names it after the script. So read until every child answers to what it
	// was told to run — the exec is the fixture's own doing and nothing signals
	// it — but on the deadline fall through rather than stop: the assertions
	// below are the ones that say which child is named what, and a wait that
	// died first would take that diagnosis with it.
	var found []pty.Proc
	deadline := time.Now().Add(testTimeout)
	for {
		var err error
		found, err = s.Tree()
		if err != nil {
			t.Fatalf("Tree: %v", err)
		}
		if namesEveryChild(found, pids, running) || time.Now().After(deadline) {
			break
		}

		time.Sleep(10 * time.Millisecond)
	}
	if len(found) == 0 {
		t.Fatal("Tree named nothing at all")
	}

	// The root first, and it is the shell on the PTY rather than whichever
	// process the table happened to list first.
	if found[0].PID != pids["root"] {
		t.Errorf("the tree starts at %d, want the shell %d", found[0].PID, pids["root"])
	}
	if !strings.Contains(found[0].Command, script) {
		t.Errorf("the shell's command is %q, want the script %q in it", found[0].Command, script)
	}

	// Every process the fixture named is in it, wherever in the tree it sits:
	// the grandchild is two levels down and is exactly the one a list of direct
	// children would miss.
	commands := map[int]string{}
	for _, one := range found {
		commands[one.PID] = one.Command
	}
	// Each of the three, by the pid the fixture printed for it.
	for name, want := range running {
		command, listed := commands[pids[name]]
		if !listed {
			t.Errorf("the tree does not name %s (%d)", name, pids[name])
			continue
		}
		if !strings.Contains(command, want) {
			t.Errorf("%s (%d) is named %q, want %q in it", name, pids[name], command, want)
		}
	}

	// And the links are real: everything but the root descends from something
	// else in the list, which is what lets the app draw it as a tree.
	for _, one := range found[1:] {
		if _, listed := commands[one.PPID]; !listed {
			t.Errorf("%d (%q) names parent %d, which is not in the tree", one.PID, one.Command, one.PPID)
		}
	}
}

// A process that has ended has no tree. Its children went to init when it went,
// and none of them is this terminal's to speak for any more.
func TestTheTreeOfAProcessThatHasGoneIsEmpty(t *testing.T) {
	s := start(t, "sh", "-c", "exit 0")
	<-s.Exited()

	found, err := s.Tree()
	if err != nil {
		t.Fatalf("Tree on a process that had already exited: %v", err)
	}
	if len(found) != 0 {
		t.Errorf("Tree = %v, want nothing", found)
	}
}

// The read that could not happen, which is a different answer from an empty
// tree: nothing was signalled, and everything under the terminal is still
// running. `ps` is how the table is read, so a PATH without it is the real
// failure rather than a stand-in for one.
func TestAKillThatCouldNotReadTheTableSaysNothingWasSignalled(t *testing.T) {
	s, a := startAttached(t, "sh", "-c", `echo "root $$"; sleep 300 & echo "kid $!"; wait`)
	pids := named(t, watch(t, a, "root ", "kid "), "root", "kid")

	// `ps` is resolved through PATH, so a PATH with nothing on it is the real
	// failure this is about rather than a stand-in for one.
	t.Setenv("PATH", t.TempDir())

	err := s.End()
	if !errors.Is(err, pty.ErrUnsignalled) {
		t.Fatalf("End with no ps on PATH = %v, want ErrUnsignalled", err)
	}

	// The claim that error makes, checked: the tree really is untouched.
	for name, pid := range pids {
		if !alive(pid) {
			t.Errorf("%s (%d) was killed by a close that said it signalled nothing", name, pid)
		}
	}
}

func TestEndingAProcessThatHasAlreadyGoneIsNotAnError(t *testing.T) {
	s := start(t, "sh", "-c", "exit 0")
	<-s.Exited()

	if err := s.End(); err != nil {
		t.Fatalf("End on a process that had already exited: %v", err)
	}
}
