package stats

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// macOS has no /proc, so both halves of this file ask a program.
//
// `ps` and `lsof` are what a Mac has: the counters the Linux file reads out of
// /proc are behind a private Mach interface here, and reaching it means cgo,
// which the node's own build refuses everywhere it can. Two execs every two
// seconds is the price, and it is the price the kill path already pays for the
// same reason.
//
// What that costs in accuracy is one second. `ps` reports how long a process
// has been running — elapsed time, in whole seconds — and never when it
// started, so a start time here is the sample's own clock minus that, which
// moves by up to a second between two samples of one unmoving process. Cpu
// time is finer, in hundredths, and is not affected. It is why startSlack below
// is not zero and why [Rates] compares start times with a tolerance.

// startSlack is how far apart two readings of one process's start time may be
// and still be the same process. One second: that is the resolution `ps` gives
// elapsed time in, and a start time here is derived from it.
//
// The cost of the tolerance is the case it cannot see: a pid recycled inside
// one second by a process that started within a second of the one it replaced.
// The counter check in [Rates] catches that whenever the new process has used
// less cpu than the old one had, which is nearly always, since the old one had
// been running for as long as it had been.
const startSlack = time.Second

// Sample reads every process on this machine, plus what the machine has to run
// them with. It does not fill Snapshot.Ports; see [Ports].
func Sample(ctx context.Context) (Snapshot, error) {
	// -A is every process and a trailing = on each column suppresses the
	// heading. `args` is last because it is the one column with spaces in it.
	out, err := exec.CommandContext(ctx, "ps", "-Ao", "pid=,ppid=,cputime=,rss=,etime=,args=").Output()
	if err != nil {
		return Snapshot{}, fmt.Errorf("ps: %w", err)
	}

	memory, err := totalMemory()
	if err != nil {
		return Snapshot{}, err
	}

	// Read after `ps` has answered rather than before it was asked: the elapsed
	// times in that output are relative to when the table was read, and the
	// nearer this clock is to that moment the nearer the start times are.
	snap := Snapshot{At: time.Now(), CPUs: runtime.NumCPU(), Memory: memory, Processes: []Process{}}

	lines := bufio.NewScanner(bytes.NewReader(out))
	// A command line can be longer than a scanner's default line, and a process
	// that ran one would otherwise end the scan with an error that has nothing
	// to do with the machine's load.
	lines.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for lines.Scan() {
		one, ok := parsePS(lines.Text(), snap.At)
		if !ok {
			continue
		}
		snap.Processes = append(snap.Processes, one)
	}
	if err := lines.Err(); err != nil {
		return Snapshot{}, fmt.Errorf("read ps: %w", err)
	}

	return snap, nil
}

// parsePS reads one line of `ps -Ao pid=,ppid=,cputime=,rss=,etime=,args=`.
//
// Cut five times rather than split into fields, because the last column is a
// command line and splitting would tear it into words. The five before it are
// right-aligned to the widest value on the machine, so both the leading padding
// and the gaps are whatever ps felt like.
//
// A line this cannot read is dropped rather than failing the sample. Unlike the
// kill path, which drops a parent and loses a whole subtree with it, a report
// that is missing one row of a hundred is a report; a report that is an error
// because one row was odd is nothing at all.
func parsePS(line string, at time.Time) (Process, bool) {
	columns := make([]string, 0, 5)
	rest := strings.TrimLeft(line, " ")
	for range 5 {
		column, more, found := strings.Cut(rest, " ")
		if !found {
			return Process{}, false
		}
		columns = append(columns, column)
		rest = strings.TrimLeft(more, " ")
	}

	pid, err := strconv.Atoi(columns[0])
	if err != nil {
		return Process{}, false
	}
	ppid, err := strconv.Atoi(columns[1])
	if err != nil {
		return Process{}, false
	}
	used, ok := clock(columns[2])
	if !ok {
		return Process{}, false
	}
	// macOS reports rss in kilobytes.
	kb, err := strconv.ParseInt(columns[3], 10, 64)
	if err != nil {
		return Process{}, false
	}
	elapsed, ok := clock(columns[4])
	if !ok {
		return Process{}, false
	}

	return Process{
		PID:      pid,
		PPID:     ppid,
		CPU:      used,
		Resident: kb * 1024,
		Started:  at.Add(-elapsed),
		Command:  cut(rest),
	}, true
}

// clock reads a `ps` duration: `[[dd-]hh:]mm:ss[.ff]`, which is the shape of
// both the cputime and the etime columns.
func clock(column string) (time.Duration, bool) {
	total := time.Duration(0)

	if days, rest, found := strings.Cut(column, "-"); found {
		count, err := strconv.ParseInt(days, 10, 64)
		if err != nil {
			return 0, false
		}
		total = time.Duration(count) * 24 * time.Hour
		column = rest
	}

	parts := strings.Split(column, ":")
	if len(parts) > 3 {
		return 0, false
	}

	// Right to left: seconds, then minutes, then hours.
	scale := []time.Duration{time.Second, time.Minute, time.Hour}
	for at := range parts {
		amount, err := strconv.ParseFloat(parts[len(parts)-1-at], 64)
		if err != nil {
			return 0, false
		}
		total += time.Duration(amount * float64(scale[at]))
	}

	return total, true
}

// totalMemory is this machine's physical memory, in bytes.
//
// `hw.memsize` is a 64-bit number and syscall.Sysctl hands back its bytes as a
// string, little-endian, with one trailing NUL removed — which is exactly the
// high-order byte of any machine with less than 72 exabytes of memory. Decoding
// whatever bytes come back as a little-endian number rather than insisting on
// eight is what makes that trim harmless: the bytes it can take are the zero
// ones at the top.
func totalMemory() (int64, error) {
	raw, err := syscall.Sysctl("hw.memsize")
	if err != nil {
		return 0, fmt.Errorf("sysctl hw.memsize: %w", err)
	}

	padded := make([]byte, 8)
	if len(raw) > len(padded) {
		return 0, fmt.Errorf("sysctl hw.memsize returned %d bytes; expected an 8-byte integer", len(raw))
	}
	copy(padded, raw)

	return int64(binary.LittleEndian.Uint64(padded)), nil //nolint:gosec // a machine's memory does not overflow int64
}

// Ports is every listening TCP socket held by one of these processes.
//
// -a intersects the requested pids with listening TCP sockets. Selecting pids
// lets lsof skip descriptor inspection for unrelated processes.
//
// -n and -P stop it resolving addresses and port numbers to names, which is
// both faster and what the caller wants: a report says 127.0.0.1:8080, not
// localhost:http-alt.
func Ports(ctx context.Context, pids []int) ([]Port, error) {
	// Preserve the caller's empty query: omitting -p would inspect the machine.
	if len(pids) == 0 {
		return []Port{}, nil
	}
	list := make([]string, 0, len(pids))
	for _, pid := range pids {
		list = append(list, strconv.Itoa(pid))
	}
	// -F asks for machine-readable output, one field per line, each behind its
	// letter: p is a process's pid, f begins a file, t is the file's type —
	// IPv4 or IPv6, which is the only thing that separates tcp from tcp6 — and
	// n is the address it is bound to.
	out, err := lsofOutput(ctx, exec.CommandContext(ctx, "lsof", "-a", "-p", strings.Join(list, ","), "-nP", "-iTCP", "-sTCP:LISTEN", "-F", "pfnt"))
	if err != nil {
		return nil, err
	}

	wanted := make(map[int]bool, len(pids))
	for _, pid := range pids {
		wanted[pid] = true
	}

	found := []Port{}
	pid := 0
	family := ""

	lines := bufio.NewScanner(bytes.NewReader(out))
	for lines.Scan() {
		line := lines.Text()
		if len(line) == 0 {
			continue
		}

		switch field, value := line[0], line[1:]; field {
		case 'p':
			// A new process. Everything after this belongs to it.
			pid, err = strconv.Atoi(value)
			if err != nil {
				return nil, fmt.Errorf("lsof named a process %q, which is not a pid", value)
			}
		case 'f':
			// A new file. Its type has not been read yet.
			family = ""
		case 't':
			family = value
		case 'n':
			protocol, address, port, ok := socketName(family, value)
			if !ok || !wanted[pid] {
				continue
			}
			found = append(found, Port{Protocol: protocol, Address: address, Port: port, PID: pid})
		}
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("read lsof: %w", err)
	}

	// Sorted by pid, so that two processes sharing an inherited socket always
	// yield the same row for dedupe to keep. lsof's own order is the order it
	// walked the kernel's tables in.
	slices.SortStableFunc(found, func(a, b Port) int { return a.PID - b.PID })

	return withCwds(dedupe(found), func(pids []int) (map[int]string, error) {
		return lsofCwdsOf(ctx, pids)
	})
}

// lsofCwdsOf asks lsof for these processes' working directories, in one run.
//
// lsof exits 1 when any listed pid has gone while still printing the rest.
// lsofOutput accepts that completed query, but not cancellation or failure.
func lsofCwdsOf(ctx context.Context, pids []int) (map[int]string, error) {
	// Preserve the caller's empty query rather than passing an empty -p selector.
	if len(pids) == 0 {
		return map[int]string{}, nil
	}
	list := make([]string, 0, len(pids))
	for _, pid := range pids {
		list = append(list, strconv.Itoa(pid))
	}
	out, err := lsofOutput(ctx, exec.CommandContext(ctx, "lsof", "-a", "-d", "cwd", "-Fpn", "-p", strings.Join(list, ",")))
	if err != nil {
		return nil, err
	}

	return lsofCwds(out)
}

// socketName reads one lsof name field for a listening socket: `<address>:<port>`,
// with an IPv6 address in brackets and `*` for "every address".
func socketName(family, name string) (protocol, address string, port int, ok bool) {
	at := strings.LastIndexByte(name, ':')
	if at < 0 {
		return "", "", 0, false
	}

	number, err := strconv.Atoi(name[at+1:])
	if err != nil {
		return "", "", 0, false
	}

	host := strings.TrimSuffix(strings.TrimPrefix(name[:at], "["), "]")

	switch family {
	case "IPv4":
		if host == "*" {
			host = "0.0.0.0"
		}

		return "tcp", host, number, true
	case "IPv6":
		if host == "*" {
			host = "::"
		}

		return "tcp6", host, number, true
	default:
		// Neither family: a socket lsof described without a type, which is not
		// a TCP socket this was asked about.
		return "", "", 0, false
	}
}
