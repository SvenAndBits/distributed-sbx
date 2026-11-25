// Package stats reads what a machine is doing right now: every process on it,
// and every TCP socket a named process is listening on.
//
// It is a sampler and nothing more. One call reads once and returns; nothing
// here is stateful, nothing is cached, and nothing signals anything. Whoever
// wants a rate keeps two snapshots and calls [Rates]. A topic's VM is sampled
// by running `distributed-node stats` inside the guest, which is one Snapshot
// printed as JSON.
//
// # Why this is not daemon/pty's process table
//
// pty/proctree.go reads a process table too, and the two are deliberately
// separate. That one exists to end a tree: it wants three columns — pid, ppid,
// args — because they are what a kill needs, it runs `ps` on both platforms
// because a kill has to work identically on both, and every line of it is
// ordered around freezing a tree before signalling it. This one exists to
// describe a machine to an operator: it wants cpu time, resident memory and a
// start time as well, it reads /proc directly on Linux because a report every
// two seconds should not spawn a process to produce it, and it signals
// nothing, ever. Sharing a parser would mean one of the two carrying columns it
// does not need on a path where the other's mistakes are expensive — a kill
// path that reads more than it must, or a report that inherits a kill's
// timeouts. They are the same subject and not the same job.
package stats

import (
	"time"
	"unicode/utf8"
)

// Snapshot is one read of a machine: what was running, what was listening, and
// what the machine has to run it with.
//
// Ports is filled by [Ports] rather than by [Sample], because the two cost
// very different amounts: reading every process's counters is a handful of
// small files, while joining sockets to the processes holding them means
// walking a process's file descriptors. The caller says which pids are worth
// that.
type Snapshot struct {
	// At is when the sample was taken. Two snapshots' At values are the
	// interval [Rates] divides by, so it is read once per sample rather than
	// per process.
	At time.Time `json:"at"`

	// CPUs is how many processors the sampled machine has — the host's, or the
	// guest VM's when this is sampled inside one. It is what turns a process's
	// cpu time into a percentage of the machine.
	CPUs int `json:"cpus"`

	// Memory is the machine's total physical memory, in bytes.
	Memory int64 `json:"memory"`

	// Processes is every process on the machine, in no particular order.
	Processes []Process `json:"processes"`

	// Ports is every listening TCP socket held by a process the caller asked
	// about. Empty until [Ports] has been called and its answer put here.
	Ports []Port `json:"ports"`
}

// Process is one process, as a report rather than as a target.
type Process struct {
	PID  int `json:"pid"`
	PPID int `json:"ppid"`

	// CPU is processor time this process has used since it started, user and
	// system together. Cumulative, so it only ever grows: the interesting
	// number is the difference between two samples, which is what [Rates]
	// computes.
	CPU time.Duration `json:"cpu"`

	// Resident is resident set size in bytes. Summing it over a tree
	// overcounts, because shared pages are counted once per process holding
	// them; whoever displays a sum says "resident" rather than "used".
	Resident int64 `json:"resident"`

	// Started is when this process began. It is the second half of a process's
	// identity: pids are recycled, and a pid that means a different program in
	// the next sample must not have the previous one's cpu time subtracted
	// from it. Neither platform reports it to the second reliably — macOS
	// derives it from an elapsed time in whole seconds, and Linux counts exact
	// ticks from a boot time the wall clock can step — which is why [Rates]
	// matches it with a tolerance rather than for equality.
	Started time.Time `json:"started"`

	// Command is the process's command line, arguments included, cut to
	// commandMost bytes on a rune boundary. Arguments and not just the program
	// name, because `node` says nothing about which node this is and
	// `node .../vite --host` says everything.
	Command string `json:"command"`
}

// Port is one listening TCP socket, and the process holding it.
type Port struct {
	// Protocol is "tcp" or "tcp6" — the socket's address family, not a
	// different transport. A machine listening on both for the same port has
	// two rows, because that is two sockets.
	Protocol string `json:"protocol"`

	// Address is the address the socket is bound to as it was bound:
	// "0.0.0.0" or "::" for everything, "127.0.0.1" or "::1" for the loopback
	// only, or a specific interface's address. What is reachable from where is
	// the reader's to conclude; this reports the binding.
	Address string `json:"address"`

	Port int `json:"port"`

	// PID is the process holding the socket.
	PID int `json:"pid"`

	// Cwd is the holding process's working directory, absolute, as [Ports]
	// read it; empty when it could not be read — the process was gone, or it
	// belongs to another user.
	Cwd string `json:"cwd"`

	// Container is the container a docker-proxy listener forwards to, filled
	// by the guest's `stats` verb and nowhere else; empty for every other
	// listener.
	Container string `json:"container"`
}

// ProcRate is one process's share of the machine over an interval.
type ProcRate struct {
	PID int `json:"pid"`

	// Percent is percent of the whole machine: a process pinning one core of
	// four reads 25, and the values over a snapshot sum to the machine's load
	// rather than to something that can exceed 100 per core.
	Percent float64 `json:"percent"`
}

// commandMost is the longest command line a sample keeps for one process.
//
// A memory bound. A sample is every process on the machine, each with a command
// line nothing bounds but ARG_MAX, and one program started with a megabyte of
// arguments should not cost a megabyte on every read — nor be sent to a browser
// every two seconds. Cutting for readability is whoever displays it.
const commandMost = 4096

// Rates turns two snapshots into each process's share of the machine over the
// interval between them.
//
// Only processes present in both are reported: a process that started inside
// the interval has no earlier reading to subtract, and one that exited has
// nothing to report about the interval it did not finish. Both appear normally
// in the next pair.
//
// Identity is the pid *and* the start time, never the pid alone. Pids are
// recycled, and a snapshot two seconds later can hold a different program under
// the same number; subtracting the old program's cumulative cpu time from the
// new one's would report a number with no meaning — usually a large negative
// one, occasionally a large positive one. The start times are compared with
// startSlack of tolerance rather than for equality, because neither platform
// reports one that does not move; each file's constant says how it moves
// there.
//
// An interval of zero or less returns nothing. Snapshots out of order, or two
// reads of the same one, describe no interval to divide by.
func Rates(prev, next Snapshot) []ProcRate {
	interval := next.At.Sub(prev.At)
	if interval <= 0 || next.CPUs <= 0 {
		return nil
	}

	before := make(map[int]Process, len(prev.Processes))
	for _, one := range prev.Processes {
		before[one.PID] = one
	}

	rates := make([]ProcRate, 0, len(next.Processes))
	for _, one := range next.Processes {
		was, known := before[one.PID]
		if !known || !sameProcess(was, one) {
			continue
		}

		used := one.CPU - was.CPU
		if used < 0 {
			// A counter that went backwards is a process this could not tell
			// from its predecessor — the pid was recycled inside the tolerance
			// above. Reporting nothing for it is the honest answer; the next
			// interval has two readings of the new process and is fine.
			continue
		}

		rates = append(rates, ProcRate{
			PID:     one.PID,
			Percent: float64(used) / float64(interval) / float64(next.CPUs) * 100,
		})
	}

	return rates
}

// sameProcess says whether two readings under one pid are the same process.
func sameProcess(was, is Process) bool {
	drift := is.Started.Sub(was.Started)
	if drift < 0 {
		drift = -drift
	}

	return drift <= startSlack
}

// PIDs is every pid in a snapshot — what a caller sampling a whole machine,
// rather than one topic's tree, hands [Ports]. That caller is the guest, where
// every process in the VM is the topic's.
func PIDs(snap Snapshot) []int {
	pids := make([]int, 0, len(snap.Processes))
	for _, one := range snap.Processes {
		pids = append(pids, one.PID)
	}

	return pids
}

// dedupe drops the rows two file descriptors on one socket, or one socket read
// twice, would otherwise produce. A listening socket is identified by protocol,
// bound address and port; the pid is carried along rather than being part of
// the identity, because a socket inherited across a fork is one socket and the
// first process to be seen holding it is the one reported.
func dedupe(ports []Port) []Port {
	type key struct {
		protocol string
		address  string
		port     int
	}

	seen := make(map[key]bool, len(ports))
	kept := make([]Port, 0, len(ports))
	for _, one := range ports {
		id := key{protocol: one.Protocol, address: one.Address, port: one.Port}
		if seen[id] {
			continue
		}
		seen[id] = true
		kept = append(kept, one)
	}

	return kept
}

// cut shortens a command line to commandMost bytes, on a rune boundary.
//
// A command line is bytes the kernel kept and this package does not choose, so
// a cut by count alone leaves half a character at the end of an exported
// string.
func cut(command string) string {
	if len(command) <= commandMost {
		return command
	}

	at := commandMost
	for at > 0 && !utf8.RuneStart(command[at]) {
		at--
	}

	return command[:at]
}
