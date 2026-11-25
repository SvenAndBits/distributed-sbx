package stats

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Linux is read out of /proc and spawns nothing.
//
// A sample is taken every two seconds for as long as somebody is looking at a
// topic, and `ps -A` on a busy machine is a fork, an exec, a full walk of the
// process table by another program and a page of text to parse back. Reading
// the same numbers directly is a few dozen small reads of a virtual filesystem
// with no allocation behind them, and it carries the two columns `ps` will not
// give in one line anyway: a start time that is an identity rather than an
// elapsed duration, and cpu time at the kernel's own resolution.

// userHZ is the unit /proc/<pid>/stat reports cpu times and start times in.
//
// It is not the kernel's tick rate. CONFIG_HZ varies between 100 and 1000 and
// is not readable from userspace, but the fields in /proc are converted to
// USER_HZ before they are printed, and USER_HZ is 100 on every platform this
// ships on — amd64 and arm64. It is part of the ABI precisely so that a program
// reading /proc does not have to know how the kernel was built; the one
// architecture that ever chose otherwise, alpha, is not one of these.
const userHZ = 100

// startSlack is how far apart two readings of one process's start time may be
// and still be the same process.
//
// The ticks /proc counts from boot are exact and never move. What moves is the
// boot time they are counted *from*: /proc/stat's btime is derived from the
// wall clock, so NTP stepping it or the machine resuming from suspend shifts it
// by a second, and every start time computed from it shifts with it. That is
// not a hypothetical between two samples two seconds apart — and in the guest
// each snapshot is a separate run of `distributed-node stats`, so nothing
// caches btime across a pair. Zero tolerance would make every process on the
// machine look like a different one for exactly one interval, and the whole
// report would read 0%.
//
// A second, like macOS, and for the same trade: the case a tolerance cannot
// see is a pid recycled inside it by a process that started within a second of
// the one it replaced, and [Rates] catches that whenever the new process has
// used less cpu than the old one had — which is nearly always, since the old
// one had been running for as long as it had been.
const startSlack = time.Second

// listening is the value of the state column in /proc/net/tcp for a socket in
// TCP_LISTEN. The file prints the state as two hex digits.
const listening = "0A"

// Sample reads every process on this machine, plus what the machine has to run
// them with. It does not fill Snapshot.Ports; see [Ports].
func Sample(ctx context.Context) (Snapshot, error) {
	boot, err := bootTime()
	if err != nil {
		return Snapshot{}, err
	}

	memory, err := totalMemory()
	if err != nil {
		return Snapshot{}, err
	}

	entries, err := os.ReadDir("/proc")
	if err != nil {
		return Snapshot{}, fmt.Errorf("read /proc: %w", err)
	}

	snap := Snapshot{
		At:        time.Now(),
		CPUs:      runtime.NumCPU(),
		Memory:    memory,
		Processes: make([]Process, 0, len(entries)),
	}

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return Snapshot{}, fmt.Errorf("sampling this machine's processes: %w", err)
		}

		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			// /proc holds far more than processes. Anything whose name is not
			// a number is one of those.
			continue
		}

		one, ok, err := readProcess(pid, boot)
		if err != nil {
			return Snapshot{}, err
		}
		if ok {
			snap.Processes = append(snap.Processes, one)
		}
	}

	return snap, nil
}

// readProcess reads one process's entry, or says there is nothing to report for
// it.
//
// Two ordinary reasons for that, and both are answered with no row rather than
// with an error.
//
// The process is gone: it was running when /proc was listed and had exited by
// the time it was asked about, which is exactly what a snapshot of a moving
// machine means, and on a machine running builds it happens on most samples.
// The kernel says so in two different ways — ENOENT when the directory has
// already been reaped, and ESRCH when the task is on its way out while the file
// is open — so both are checked. Only the first is os.ErrNotExist.
//
// Or the process is not this node's to see: a /proc mounted with hidepid=2
// hides another user's processes from the daemon's user, and refuses the read
// with EACCES. That is a process this node cannot describe rather than a
// failure to read the machine, and refusing the whole sample because one
// process on the box is somebody else's would leave an operator with no report
// at all on any shared machine — the same argument socketInodes makes about
// descriptors.
func readProcess(pid int, boot time.Time) (Process, bool, error) {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) ||
			errors.Is(err, os.ErrPermission) {
			return Process{}, false, nil
		}

		return Process{}, false, fmt.Errorf("read /proc/%d/stat: %w", pid, err)
	}

	one, ok := parseStat(string(raw), boot)
	if !ok {
		// A line this cannot read is dropped rather than failing the sample, for
		// the reason the macOS parser gives: a report that is missing one row of
		// a hundred is a report, and a report that is an error because one row
		// was odd is nothing at all.
		return Process{}, false, nil
	}

	one.Command = commandLine(pid, one.Command)

	return one, true, nil
}

// parseStat reads one /proc/<pid>/stat line, and says so when it cannot.
//
// The second field is the executable's name in parentheses and the kernel does
// not escape it: a program called `foo (bar) baz` prints exactly that, so the
// only safe split is at the *last* closing parenthesis, with the fixed columns
// counted from there. That is the whole reason this is not a Fields call.
func parseStat(line string, boot time.Time) (Process, bool) {
	open := strings.IndexByte(line, '(')
	shut := strings.LastIndexByte(line, ')')
	if open < 0 || shut < open {
		return Process{}, false
	}

	pid, err := strconv.Atoi(strings.TrimSpace(line[:open]))
	if err != nil {
		return Process{}, false
	}

	// Field 3 (state) onwards, so field n of the file is at index n-3.
	rest := strings.Fields(line[shut+1:])
	const (
		ppidAt      = 1
		utimeAt     = 11
		stimeAt     = 12
		starttimeAt = 19
		rssAt       = 21
	)
	if len(rest) <= rssAt {
		return Process{}, false
	}

	var numbers [5]int64
	for at, column := range [5]int{ppidAt, utimeAt, stimeAt, starttimeAt, rssAt} {
		numbers[at], err = strconv.ParseInt(rest[column], 10, 64)
		if err != nil {
			return Process{}, false
		}
	}
	ppid, utime, stime, starttime, rss := numbers[0], numbers[1], numbers[2], numbers[3], numbers[4]

	return Process{
		PID:      pid,
		PPID:     int(ppid),
		CPU:      ticks(utime + stime),
		Resident: rss * int64(os.Getpagesize()),
		Started:  boot.Add(ticks(starttime)),
		Command:  line[open+1 : shut],
	}, true
}

// ticks converts a count in USER_HZ to a duration.
func ticks(count int64) time.Duration {
	return time.Duration(count) * time.Second / userHZ
}

// commandLine is /proc/<pid>/cmdline, NUL-separated, or the fallback the caller
// already has.
//
// The fallback is the name out of `stat`, in the two cases where a command line
// is legitimately empty: a kernel thread, which never had one, and a process
// that exited between the two reads. Both are better named by `[kworker/3:1]`
// than by an empty cell.
func commandLine(pid int, fallback string) string {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil || len(raw) == 0 {
		return "[" + fallback + "]"
	}

	// The kernel terminates the last argument too, so the trim comes before the
	// split or every command line ends in an empty argument.
	args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")

	return cut(strings.Join(args, " "))
}

// bootTime is when this machine started, which is what /proc/<pid>/stat's start
// times are counted from.
func bootTime() (time.Time, error) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, fmt.Errorf("read /proc/stat: %w", err)
	}

	for line := range strings.SplitSeq(string(raw), "\n") {
		seconds, found := strings.CutPrefix(line, "btime ")
		if !found {
			continue
		}

		at, err := strconv.ParseInt(strings.TrimSpace(seconds), 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("/proc/stat's btime is not a number: %q", seconds)
		}

		return time.Unix(at, 0), nil
	}

	return time.Time{}, errors.New("cannot determine boot time: /proc/stat has no btime line")
}

// totalMemory is MemTotal out of /proc/meminfo, in bytes.
func totalMemory() (int64, error) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, fmt.Errorf("read /proc/meminfo: %w", err)
	}

	for line := range strings.SplitSeq(string(raw), "\n") {
		value, found := strings.CutPrefix(line, "MemTotal:")
		if !found {
			continue
		}

		// "MemTotal:       16316152 kB" — the unit is always kB, and has been
		// for the whole life of this file.
		amount := strings.Fields(value)
		if len(amount) == 0 {
			return 0, fmt.Errorf("/proc/meminfo's MemTotal has no value: %q", line)
		}

		kb, err := strconv.ParseInt(amount[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("/proc/meminfo's MemTotal is not a number: %q", amount[0])
		}

		return kb * 1024, nil
	}

	return 0, errors.New("/proc/meminfo has no MemTotal line")
}

// Ports is every listening TCP socket held by one of these processes.
//
// Two reads joined on an inode: /proc/net/tcp and /proc/net/tcp6 say which
// sockets are listening and on what, and name each by inode but by no pid; a
// process's /proc/<pid>/fd entries are symlinks reading `socket:[<inode>]`,
// which is the only thing on the machine connecting the two. Only the pids
// asked about are walked, because walking a process's descriptors is the
// expensive half and a caller reporting one topic's tree has no use for the
// rest of the machine.
//
// The sockets are read first and the descriptors second, so a socket that
// appeared in between is missed rather than half-described; it is in the next
// sample two seconds later.
func Ports(ctx context.Context, pids []int) ([]Port, error) {
	sockets := map[uint64]Port{}
	for _, file := range []struct{ path, protocol string }{
		{path: "/proc/net/tcp", protocol: "tcp"},
		{path: "/proc/net/tcp6", protocol: "tcp6"},
	} {
		if err := readListening(file.path, file.protocol, sockets); err != nil {
			return nil, err
		}
	}

	found := []Port{}
	// Sorted, so that two processes sharing an inherited socket always yield
	// the same pid in the row dedupe keeps. An answer that changes between two
	// samples of an unchanged machine reads as movement that did not happen.
	for _, pid := range slices.Sorted(slices.Values(pids)) {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("reading this machine's listening sockets: %w", err)
		}

		inodes, err := socketInodes(pid)
		if err != nil {
			return nil, err
		}

		for _, inode := range inodes {
			if socket, ok := sockets[inode]; ok {
				socket.PID = pid
				found = append(found, socket)
			}
		}
	}

	return withCwds(dedupe(found), procCwds)
}

// procCwds reads each process's working directory out of /proc/<pid>/cwd.
//
// A process that has gone, or that belongs to another user, has no answer,
// for the reason socketInodes gives: that is a directory this node cannot
// see rather than a failure to read the machine.
func procCwds(pids []int) (map[int]string, error) {
	cwds := make(map[int]string, len(pids))
	for _, pid := range pids {
		at := filepath.Join("/proc", strconv.Itoa(pid), "cwd")
		cwd, err := os.Readlink(at)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
				continue
			}

			return nil, fmt.Errorf("read %s: %w", at, err)
		}
		// A directory removed under the process reads with this suffix; it
		// is no longer a path anything can be found at.
		if strings.HasSuffix(cwd, " (deleted)") {
			continue
		}
		cwds[pid] = cwd
	}

	return cwds, nil
}

// socketInodes is the inode of every socket this process holds open.
//
// A process that has gone, or that belongs to another user, contributes
// nothing: the node does not run as root, and another user's descriptors are
// not readable by it. That is a socket this node cannot see rather than a
// failure to read the machine, and the alternative — refusing the whole sample
// because one process on the box is somebody else's — would leave an operator
// with no report at all on any shared machine.
func socketInodes(pid int) ([]uint64, error) {
	dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")

	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return nil, nil
		}

		return nil, fmt.Errorf("read %s: %w", dir, err)
	}

	inodes := make([]uint64, 0, len(entries))
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(dir, entry.Name()))
		if err != nil {
			// The descriptor was closed while this was reading. A snapshot of a
			// moving machine again; it is not there to describe.
			continue
		}

		digits, found := strings.CutPrefix(target, "socket:[")
		if !found {
			continue
		}
		inode, err := strconv.ParseUint(strings.TrimSuffix(digits, "]"), 10, 64)
		if err != nil {
			continue
		}

		inodes = append(inodes, inode)
	}

	return inodes, nil
}

// readListening adds every LISTEN socket in one of the /proc/net/tcp files to
// the map, by inode.
func readListening(path, protocol string, into map[uint64]Port) error {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && protocol == "tcp6" {
			// /proc/net/tcp6 is absent on a kernel built without IPv6. There
			// are no IPv6 sockets on such a machine to leave out.
			return nil
		}

		return fmt.Errorf("read %s: %w", path, err)
	}
	defer file.Close() //nolint:errcheck // nothing was written and there is nothing to flush

	lines := bufio.NewScanner(file)
	for lines.Scan() {
		// sl local_address rem_address st tx_queue:rx_queue tr:when retrnsmt
		// uid timeout inode …
		columns := strings.Fields(lines.Text())
		const inodeColumn = 9
		if len(columns) > 0 && columns[0] == "sl" {
			continue
		}
		// A malformed kernel row must not hide a competing listener from callers.
		if len(columns) <= inodeColumn {
			return fmt.Errorf("%s: incomplete socket row: %q", path, lines.Text())
		}
		if columns[3] != listening {
			// Every socket that is not listening.
			continue
		}

		address, port, err := hexAddress(columns[1])
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}

		inode, err := strconv.ParseUint(columns[inodeColumn], 10, 64)
		if err != nil || inode == 0 {
			return fmt.Errorf("%s: a socket's inode is not a number: %q", path, columns[inodeColumn])
		}

		into[inode] = Port{Protocol: protocol, Address: address, Port: port}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	return nil
}

// hexAddress reads one local_address column: the address and the port in hex,
// separated by a colon.
//
// The address is the kernel's in-memory form printed word by word — eight hex
// digits for IPv4, thirty-two for IPv6 — so each four-byte word is byte-
// reversed with respect to the address it spells. The reversal below is
// unconditional, which is correct on a little-endian machine and on no other:
// amd64 and arm64 are the platforms this node ships on. The port is not
// reversed; it is printed as a number.
func hexAddress(column string) (string, int, error) {
	host, service, found := strings.Cut(column, ":")
	if !found {
		return "", 0, fmt.Errorf("a socket's address has no port: %q", column)
	}

	port, err := strconv.ParseUint(service, 16, 16)
	if err != nil {
		return "", 0, fmt.Errorf("a socket's port is not hexadecimal: %q", service)
	}

	if len(host)%8 != 0 || len(host) == 0 {
		return "", 0, fmt.Errorf("a socket's address is not a whole number of words: %q", host)
	}

	raw := make([]byte, 0, len(host)/2)
	for at := 0; at < len(host); at += 8 {
		word, err := strconv.ParseUint(host[at:at+8], 16, 32)
		if err != nil {
			return "", 0, fmt.Errorf("a socket's address is not hexadecimal: %q", host)
		}
		raw = append(raw, byte(word), byte(word>>8), byte(word>>16), byte(word>>24))
	}

	addr, ok := netip.AddrFromSlice(raw)
	if !ok {
		return "", 0, fmt.Errorf("socket address is %d bytes; expected 4 (IPv4) or 16 (IPv6): %q", len(raw), host)
	}

	return addr.String(), int(port), nil
}
