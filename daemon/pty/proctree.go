package pty

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// Cleanup captures the tree while parent links still exist, stops its
// processes, and repeats discovery until stable. It then kills the root group
// and the captured escaped identities. Every signal rechecks the kernel
// lifetime token so a recycled PID is not a cleanup target. Discovery or
// ownership errors release temporary stops and abort.

// killPatience bounds step four.
//
// SIGKILL is not refusable, so what is being waited for is the kernel finishing
// with a process that is already dead: a descendant reparented to init stays in
// the table until init reaps it. That is microseconds on a machine that is idle
// and longer on one that is not, and it is the only thing here that takes any
// time at all.
const killPatience = 5 * time.Second

// killPoll is how often step four looks again. There is no notification to wait
// on: these are not this process's children, so nothing signals when they go,
// and asking is the only way to know.
const killPoll = 10 * time.Millisecond

// tableTimeout bounds reading the process table — every read a close makes,
// together rather than each. Nothing has been killed when the first one runs,
// so giving up there gives up on the whole thing rather than on half of it.
// A later read failure resumes the processes already stopped.
//
// Cleanup owns this deadline independently of the requesting HTTP call. The
// caller may stop waiting before process discovery or confirmation finishes.
const tableTimeout = 10 * time.Second

// freezeRounds bounds step two.
//
// Two is the number that does the work: one read to find the tree and stop it,
// one to prove nothing appeared while that was happening. The third is for the
// case where the second read does find somebody — it stops them too, and then
// says so. If this bound is exhausted without stability, cleanup resumes its
// temporary stops and reports an error instead of risking an unclassified child.
const freezeRounds = 3

// commandMost is the longest command line this package keeps for one process.
//
// A memory bound rather than a readable one, and the two are different jobs: a
// table read is every process on the machine, each with a command line that
// nothing bounds but ARG_MAX, and one program started with a megabyte of
// arguments should not cost a megabyte on every read. The much shorter cut that
// makes a line readable belongs to whoever reports it, and this package reports
// to nobody.
const commandMost = 4096

// Proc is one process: which it is, what it descends from, and what it is
// running. Enough to name it to somebody who has to decide whether to kill it.
type Proc struct {
	group    int // Process group from the display census; native reads verify it.
	Identity Identity
	PID      int
	PPID     int
	Command  string
}

// ErrUnsignalled reports a kill that never happened.
//
// The process table could not be read, and reading it is step one — so nothing
// was signalled and everything under the terminal is exactly as it was. The
// distinction matters to whoever is told: survivors are pids to go and deal
// with, and this is a tree that is still running normally.
var ErrUnsignalled = errors.New("pty: the process tree could not be read; nothing was signalled")

// SurvivorsError names the processes that outlived a kill.
type SurvivorsError struct {
	Survivors []Proc
}

func (e *SurvivorsError) Error() string {
	names := make([]string, 0, len(e.Survivors))
	for _, one := range e.Survivors {
		names = append(names, strconv.Itoa(one.PID))
	}

	return fmt.Sprintf(
		"pty: %d process(es) survived the kill: %s", len(e.Survivors), strings.Join(names, ", "),
	)
}

// Tree is the process on the PTY and every process descended from it, the root
// first. It reads, and signals nothing.
//
// This is what a caller asks before offering to end the work: a terminal
// holding a prompt answers with one entry, and one holding a build answers with
// the build. A process that has already exited answers with nothing at all —
// its children went to init when it did, and none of them is this terminal's to
// speak for any more.
func (p *Process) Tree() ([]Proc, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tableTimeout)
	defer cancel()

	// The lock, for the reason End takes it: pump marks the process reaped
	// before it calls Wait, so while this is held the pid cannot already have
	// been handed to somebody else and the tree cannot be a stranger's.
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.reaped {
		return nil, nil
	}

	found, err := descendants(ctx, p.cmd.Process.Pid)
	if err != nil {
		return nil, err
	}

	return found, nil
}

// End kills the process and every process descended from it, and returns
// once none of them is left — or says which ones are.
//
// Every path that stops something an operator or an agent can see goes through
// here rather than through Close. Close ends a process; this ends the work.
func (p *Process) End() error {
	return p.endWith(gone)
}

// The confirmation boundary lets tests hold a real descendant unreaped without
// waiting for the production deadline.
func (p *Process) endWith(confirm func([]Proc) error) error {
	p.ending.Lock()
	defer p.ending.Unlock()

	// Root reaping releases only the root PID, not custody of descendants that
	// were already killed. Never rediscover ancestry or signal a possibly reused
	// root PID to resolve an earlier attempt's confirmation failure.
	if len(p.pending) > 0 {
		if err := confirm(p.pending); err != nil {
			return err
		}
		p.pending = nil
	}
	// The capture and the signals are under the lock, because the lock is what
	// makes the pid mean anything: pump marks the process reaped before it calls
	// Wait, so while this is held the id cannot already have been handed to
	// somebody else. It costs a pause in the broadcast for as long as the freeze
	// below takes — two runs of `ps` and two sweeps of signals in the ordinary
	// case — on a process that is about to have nothing left to broadcast.
	p.mu.Lock()
	if p.reaped {
		// It ended on its own. Its children were reparented when it went, and its
		// pid is the kernel's to give away.
		p.mu.Unlock()

		return nil
	}

	root := p.cmd.Process.Pid
	captured, err := p.freeze(root)
	if err != nil {
		p.mu.Unlock()

		return err
	}

	// The root-group sweep retains cleanup of children forked during the
	// census. Every captured descendant is targeted individually with lifetime
	// checks: its captured group may predate setsid/setpgid before STOP.
	killErr := killCapturedWith(captured, func(root Proc) error {
		return signalRootGroup(root, syscall.SIGKILL)
	}, func(one Proc) error {
		if err := signalIdentity(one, syscall.SIGKILL); err != nil {
			return err
		}
		if one.PID != root {
			p.pending = append(p.pending, one)
		}
		return nil
	})
	if killErr != nil {
		killErr = errors.Join(killErr, resumeEnding(captured))
		p.mu.Unlock()
		return killErr
	}
	p.mu.Unlock()

	// The descendants are confirmed before the PTY is waited on. They are not
	// this daemon's children, so nothing but looking will say; and looking first
	// is what stops a survivor holding the terminal open and turning the sentence
	// that would have named it into a wait with no end.
	survivors := confirm(p.pending)
	if survivors == nil {
		p.pending = nil
	}

	// The process on the PTY is this daemon's own child and stays in the table as
	// a zombie until pump reaps it, so it is waited for rather than looked for.
	// Bounded, for the reason above.
	return errors.Join(survivors, p.closeWithin(killPatience))
}

// Kill other groups before the PTY leader: leader exit sends kernel SIGHUP
// to the foreground group before the later identity checks of its members.
// Explicit signal boundaries let tests control this ordering with real processes.
func killCapturedWith(captured []Proc, group, individual func(Proc) error) error {
	if len(captured) == 0 {
		return nil
	}
	root := captured[0]
	var err error
	for _, one := range captured {
		// Only the root is delegated to the group sweep. Descendants can leave
		// their captured group before STOP, so census membership cannot prove
		// that the final group KILL will reach them.
		if one.PID == root.PID {
			continue
		}
		err = errors.Join(err, individual(one))
	}
	if err != nil {
		return err
	}
	return group(root)
}

// freeze stops the tree under root and reads it until a read finds nobody new.
//
// What comes back is everything that was stopped in any round, root included,
// rather than what the last read happened to see. That difference is the whole
// correctness of it: `stop` walks a list one signal at a time, so a process can
// exit part-way through and take its own setsid'd children out of every later
// read — while those children have already been stopped by this. Returning the
// last read would leave them frozen and alive, killed by nothing and named by
// nothing. The union is also what makes step four's confirmation mean
// something: every process this touched is checked.
//
// On errors, temporary stops are released. On success the caller kills the
// captured identities.
//
// One deadline covers every table read and stop acknowledgment, rather than
// each getting its own. A close is a request somebody is waiting on, and three
// timeouts in a row is a wait long enough that whatever is in front of the
// operator has given up first.
func (p *Process) freeze(root int) ([]Proc, error) {
	return p.freezeWith(root, descendants, waitStopped)
}

// The readers are explicit so tests can control kernel observation ordering
// without delaying real processes or depending on a fork winning a race.
func (p *Process) freezeWith(root int, census func(context.Context, int) ([]Proc, error), ack func(context.Context, Proc) error) ([]Proc, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tableTimeout)
	defer cancel()

	held := map[int]Proc{}

	for round := range freezeRounds {
		found, err := census(ctx, root)
		if err != nil {
			if len(held) == 0 {
				return nil, fmt.Errorf("%w: %w", ErrUnsignalled, err)
			}
			return nil, errors.Join(err, resumeFrozen(held, root))
		}
		found, err = private(found)
		if err != nil {
			return nil, errors.Join(err, resumeFrozen(held, root))
		}

		fresh := false
		// Stop the root by identity, not its process group. An unseen vfork
		// child may still share that group before setsid/exec: stopping it would
		// prevent its parent from completing vfork and acknowledging STOP.
		// The next census captures that child after the root can no longer fork;
		// the final checked group KILL still reaches unlisted group members.
		for _, one := range found {
			if one.Identity.Dead {
				continue
			}
			if err := signalIdentity(one, syscall.SIGSTOP); err != nil {
				return nil, errors.Join(err, resumeFrozen(held, root))
			}
			if prior, known := held[one.PID]; !known || prior.Identity.Birth != one.Identity.Birth || (one.PID == root && round == 0) {
				held[one.PID] = one
				fresh = true
			}
			// Signal acceptance is not stop delivery. Only a kernel stop barrier
			// makes the following census authoritative about in-flight forks.
			if err := ack(ctx, one); err != nil {
				return nil, errors.Join(err, resumeFrozen(held, root))
			}
		}
		if !fresh {
			break
		}
		if round == freezeRounds-1 {
			return nil, errors.Join(errors.New("process tree did not stabilize before cleanup"), resumeFrozen(held, root))
		}
	}

	return collected(held, root), nil
}

// collected is the stopped tree as a list, the root first and the rest by pid.
//
// Ordered for the reader rather than for the kill, which does not care: an
// error naming survivors, and a test naming what it found, both read better in
// an order that does not change between runs.
func collected(held map[int]Proc, root int) []Proc {
	found := make([]Proc, 0, len(held))
	for _, one := range held {
		if one.PID != root {
			found = append(found, one)
		}
	}
	sort.Slice(found, func(a, b int) bool { return found[a].PID < found[b].PID })

	if one, known := held[root]; known {
		return append([]Proc{one}, found...)
	}

	return append([]Proc{{PID: root}}, found...)
}

// resume releases temporary stops on an aborted cleanup.
func resume(procs []Proc) error {
	var err error
	for _, one := range procs {
		// collected may supply a missing root; it was never stopped.
		if one.Identity.Birth == "" {
			continue
		}
		now := readProcessState(one.PID)
		if now.Dead || (now.Birth != "" && now.Birth != one.Identity.Birth) {
			continue
		}
		// A process may exec between capture and STOP. Releasing its temporary
		// stop requires the same lifetime, not unchanged executable arguments.
		if now.Birth == "" {
			err = errors.Join(err, &OwnershipError{one.PID, now.Err})
			continue
		}
		if failure := syscall.Kill(one.PID, syscall.SIGCONT); failure != nil && !errors.Is(failure, syscall.ESRCH) {
			err = errors.Join(err, fmt.Errorf("resume process %d: %w", one.PID, failure))
		}
	}
	return err
}

// closeWithin is Close with an end to it.
//
// Close waits for the read loop to see the terminal close and reap the child,
// which is another process's file descriptor deciding when that happens.
// Everywhere else that is fine; here it is the last step of a request that has
// already done the part that matters, and a request that never answers is worse
// than one that says what it could not finish.
func (p *Process) closeWithin(patience time.Duration) error {
	p.cancel()

	timeout := time.NewTimer(patience)
	defer timeout.Stop()

	select {
	case <-p.exited:
		return nil
	case <-timeout.C:
		return fmt.Errorf(
			"pty: the process on the terminal was not reaped within %s", patience,
		)
	}
}

// descendants is pid and every process below it, the root first.
func descendants(ctx context.Context, pid int) ([]Proc, error) {
	children, table, err := parentage(ctx)
	if err != nil {
		return nil, err
	}

	return captureDescendants(pid, children, table, readProcessState)
}

// Bind ps's display ancestry to native parent/lifetime records before it can
// authorize any signal. A fresh identity cannot legitimize a stale ps PID.
func captureDescendants(pid int, children map[int][]int, table map[int]Proc, state func(int) Identity) ([]Proc, error) {
	root, known := table[pid]
	if !known {
		// Gone between the caller deciding to ask and this reading the table.
		// Reported as itself with nothing under it: whatever it had was
		// reparented to init when it went, and none of that is nameable from
		// here.
		root = Proc{PID: pid}
	}

	found := []Proc{root}
	for at := 0; at < len(found); at++ {
		one := &found[at]
		id := state(one.PID)
		if id.Dead {
			continue
		}
		if id.Err != nil {
			return nil, &OwnershipError{one.PID, id.Err}
		}
		if one.PPID != id.PPID {
			return nil, &OwnershipError{one.PID, errors.New("native parent changed during ancestry capture")}
		}
		one.Identity = id
		for _, child := range children[found[at].PID] {
			found = append(found, table[child])
		}

		// A process table is not a tree if anything in it lies, and this one is
		// read from a program's output. A cycle would spin here forever, so the
		// walk is bounded by how many processes there were.
		if len(found) > len(table)+1 {
			return nil, errors.New("the process table describes a cycle")
		}
	}
	// Parent records were read separately. Verify each captured lifetime is
	// still the one that established the chain, not a recycled intermediate PID.
	for _, one := range found {
		if one.Identity.Birth == "" {
			continue
		}
		current := state(one.PID)
		if current.Dead {
			continue
		}
		if current.Err != nil || current.Birth != one.Identity.Birth {
			return nil, &OwnershipError{one.PID, errors.Join(errors.New("process lifetime changed during ancestry capture"), current.Err)}
		}
	}

	return found, nil
}

// parentage is every process on the machine, as parent → its children and as
// pid → what that process is.
//
// Read with ps rather than from /proc, because /proc is Linux's and this daemon
// runs on macOS too. ps is POSIX, it is on every machine this daemon runs on,
// and its PID, parent, group and display-command columns are portable.
//
// The deadline comes from the caller and is shared by every read of one close.
// It is never a request's context: ending a tree half-way is worse than not
// starting, and a browser that navigated away is not a reason to leave an agent
// running.
func parentage(ctx context.Context) (map[int][]int, map[int]Proc, error) {
	// -A is every process, and the trailing = on each column suppresses the
	// heading. `args` rather than `comm`, because the whole point of carrying it
	// is telling an operator which process this is: `node` does not, and
	// `node .../vite --host` does. It comes last because it is the one column
	// with spaces in it.
	out, err := exec.CommandContext(ctx, "ps", "-Ao", "pid=,ppid=,pgid=,args=").Output()
	if err != nil {
		return nil, nil, fmt.Errorf("ps: %w", err)
	}

	table := map[int]Proc{}
	children := map[int][]int{}
	lines := bufio.NewScanner(bytes.NewReader(out))
	// A command line can be longer than a scanner's default line, and a process
	// that ran one would otherwise end the scan with an error that has nothing
	// to do with the tree.
	lines.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for lines.Scan() {
		one, ok := column(lines.Text())
		if !ok {
			continue
		}

		table[one.PID] = one
		children[one.PPID] = append(children[one.PPID], one.PID)
	}
	if err := lines.Err(); err != nil {
		return nil, nil, fmt.Errorf("read ps: %w", err)
	}

	return children, table, nil
}

// column reads one line of `ps -Ao pid=,ppid=,pgid=,args=`.
//
// Cut the numeric columns rather than split into fields, because the final
// column is a command line and splitting would tear it into words. The PID columns are
// right-aligned to the widest value on the machine, so both the leading padding
// and the gaps are whatever ps felt like.
func column(line string) (Proc, bool) {
	pid, rest, ok := strings.Cut(strings.TrimLeft(line, " "), " ")
	if !ok {
		return Proc{}, false
	}
	// The command line is allowed to be missing, where the two numbers are not.
	// Dropping the line would take the process out of the parent map as well as
	// out of the table, and a parent nothing lists is a whole subtree that stops
	// being reachable — a much worse answer than a process with nothing to say
	// for itself, which is what the app draws it as.
	ppid, rest, _ := strings.Cut(strings.TrimLeft(rest, " "), " ")
	group, command, _ := strings.Cut(strings.TrimLeft(rest, " "), " ")

	id, err := strconv.Atoi(pid)
	if err != nil {
		return Proc{}, false
	}
	parent, err := strconv.Atoi(ppid)
	if err != nil {
		return Proc{}, false
	}
	pgid, err := strconv.Atoi(group)
	if err != nil {
		return Proc{}, false
	}

	command = strings.TrimLeft(command, " ")
	if len(command) > commandMost {
		// On a rune boundary. A command line is bytes the kernel kept and this
		// package does not choose, so a cut by count alone leaves half a
		// character at the end of an exported string.
		cut := commandMost
		for cut > 0 && !utf8.RuneStart(command[cut]) {
			cut--
		}
		command = command[:cut]
	}

	return Proc{PID: id, PPID: parent, group: pgid, Command: command}, true
}

// gone waits until none of these processes is in the table any more, and says
// which ones were if it runs out of patience.
func gone(procs []Proc) error {
	return goneWithin(procs, killPatience)
}

func goneWithin(procs []Proc, patience time.Duration) error {
	deadline := time.Now().Add(patience)
	for {
		left := alive(procs)
		if len(left) == 0 {
			return nil
		}

		if time.Now().After(deadline) {
			sort.Slice(left, func(a, b int) bool { return left[a].PID < left[b].PID })

			return &SurvivorsError{Survivors: left}
		}

		time.Sleep(killPoll)
	}
}

// alive is which of these processes the kernel still has.
//
// Signal zero performs the permission checks and delivers nothing, so it is the
// question "is there a process with this id" and no more. Captured lifetime
// tokens exclude replacements before signal zero is used to check presence.
func alive(procs []Proc) []Proc {
	left := []Proc{}
	for _, one := range procs {
		if one.Identity.Birth != "" {
			now := readProcessState(one.PID)
			if (now.Dead && now.Birth == "") || (now.Birth != "" && now.Birth != one.Identity.Birth) {
				continue
			}
		}
		if err := syscall.Kill(one.PID, 0); err == nil {
			left = append(left, one)
		}
	}

	return left
}
