package instrument

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const supported = true

// userHZ is the unit /proc reports CPU times in: USER_HZ, 100 on every
// architecture this ships on (see daemon/stats).
const userHZ = 100

// sectorBytes is the unit /proc/diskstats counts sectors in, whatever the
// device's own sector size.
const sectorBytes = 512

// diskstatsFlushFields is the field count from which /proc/diskstats carries
// the flush counters (Linux 5.5 and later).
const diskstatsFlushFields = 20

var (
	hostCPUFields    = []string{"user", "nice", "system", "idle", "iowait", "irq", "softirq", "steal"}
	hostMemoryFields = []string{"MemTotal", "MemAvailable", "Cached", "Dirty", "Writeback", "SwapTotal", "SwapFree"}
	cgroupMemory     = []string{"anon", "file", "file_dirty", "file_writeback", "shmem", "pgmajfault"}
	pressures        = []string{"cpu", "io", "memory"}
)

// delayAccounting reports whether the kernel accounts per-task delays.
// Linux 5.14 made it the kernel.task_delayacct sysctl, off by default; before
// that there is no sysctl and accounting is on unless the kernel was booted
// with nodelayacct. A 5.14 or later kernel without the sysctl was built
// without delay accounting.
func delayAccounting() bool {
	value, err := os.ReadFile("/proc/sys/kernel/task_delayacct")
	if err == nil {
		return strings.TrimSpace(string(value)) == "1"
	}
	if !errors.Is(err, fs.ErrNotExist) {
		// A sysctl that is there but unreadable cannot vouch for accounting,
		// so no delay is recorded rather than a delay that may be zero.
		return false
	}
	return PredatesDelayAccountingSysctl(read("/proc/sys/kernel/osrelease")) &&
		!slices.Contains(strings.Fields(read("/proc/cmdline")), "nodelayacct")
}

func readHost(msbHome string) Host {
	host := Host{
		CPUTicks: map[string]uint64{},
		MemoryKB: pick(keyValues(read("/proc/meminfo")), hostMemoryFields),
		Pressure: map[string]Pressure{},
		Disk:     readDisk(msbHome),
	}
	if line, _, _ := strings.Cut(read("/proc/stat"), "\n"); strings.HasPrefix(line, "cpu ") {
		for i, field := range strings.Fields(line)[1:] {
			if i >= len(hostCPUFields) {
				break
			}
			if value, err := strconv.ParseUint(field, 10, 64); err == nil {
				host.CPUTicks[hostCPUFields[i]] = value
			}
		}
	}
	for _, resource := range pressures {
		if p := parsePressure(read("/proc/pressure/" + resource)); p != nil {
			host.Pressure[resource] = p
		}
	}
	return host
}

// readDisk returns the counters of the whole disk holding dir, or nil when
// dir is on no block device (tmpfs, overlayfs, a btrfs subvolume's anonymous
// device) or does not exist yet.
func readDisk(dir string) *Disk {
	name := diskName(dir)
	if name == "" {
		return nil
	}
	return parseDiskstats(read("/proc/diskstats"), name)
}

// diskName is the block device holding dir, resolved from a partition to its
// disk, or "".
func diskName(dir string) string {
	var st unix.Stat_t
	if err := unix.Stat(dir, &st); err != nil {
		return ""
	}
	device, err := filepath.EvalSymlinks(sysBlock(st.Dev))
	if err != nil {
		return ""
	}
	if _, err := os.Stat(filepath.Join(device, "partition")); err == nil {
		device = filepath.Dir(device)
	}
	return filepath.Base(device)
}

// sysBlock is the /sys/dev/block entry of a device number.
func sysBlock(dev uint64) string {
	return "/sys/dev/block/" + strconv.FormatUint(uint64(unix.Major(dev)), 10) + ":" +
		strconv.FormatUint(uint64(unix.Minor(dev)), 10)
}

// parseDiskstats returns the named device's /proc/diskstats counters, or nil.
func parseDiskstats(text, name string) *Disk {
	for line := range strings.SplitSeq(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 14 || f[2] != name {
			continue
		}
		// A counter that does not parse makes the line unreadable, recorded
		// as no disk rather than as zeros.
		bad := false
		n := func(i int) uint64 {
			value, err := strconv.ParseUint(f[i], 10, 64)
			bad = bad || err != nil
			return value
		}
		disk := &Disk{
			Device: name,
			Reads:  n(3), ReadBytes: n(5) * sectorBytes,
			Writes: n(7), WriteBytes: n(9) * sectorBytes,
			InFlight: n(11), IOMs: n(12), WeightedMs: n(13),
		}
		if len(f) >= diskstatsFlushFields {
			flushes, flushMs := n(18), n(19)
			disk.Flushes, disk.FlushMs = &flushes, &flushMs
		}
		if bad {
			return nil
		}
		return disk
	}
	return nil
}

// readCgroup reads this process's cgroup v2 counters, or nil on a host
// without the unified hierarchy.
func readCgroup() *Cgroup {
	var path string
	for line := range strings.SplitSeq(read("/proc/self/cgroup"), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			path = rest
		}
	}
	if path == "" {
		return nil
	}
	dir := filepath.Join("/sys/fs/cgroup", path)
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	cgroup := &Cgroup{
		Path:     path,
		CPU:      keyValues(read(filepath.Join(dir, "cpu.stat"))),
		Memory:   pick(keyValues(read(filepath.Join(dir, "memory.stat"))), cgroupMemory),
		Pressure: map[string]Pressure{},
	}
	if value, err := strconv.ParseUint(strings.TrimSpace(read(filepath.Join(dir, "memory.current"))), 10, 64); err == nil {
		cgroup.MemoryCurrent = &value
	}
	for _, resource := range pressures {
		if p := parsePressure(read(filepath.Join(dir, resource+".pressure"))); p != nil {
			cgroup.Pressure[resource] = p
		}
	}
	return cgroup
}

// findMachines returns the `msb machine` process of each named sandbox that
// has one.
func findMachines(names map[string]bool, delay bool) (map[string]*Machine, error) {
	found := map[string]*Machine{}
	pids, err := machinePIDs(names)
	if err != nil {
		return nil, err
	}
	for name, pid := range pids {
		dir := filepath.Join("/proc", strconv.Itoa(pid))
		machine := &Machine{PID: pid, Threads: readThreads(dir, delay)}
		if _, fields, ok := parseStat(read(filepath.Join(dir, "stat"))); ok {
			seconds := float64(fields.utime+fields.stime) / userHZ
			machine.CPUSeconds = &seconds
		}
		if rss, ok := keyValues(read(filepath.Join(dir, "status")))["VmRSS"]; ok {
			machine.RSSKB = &rss
		}
		if io := keyValues(read(filepath.Join(dir, "io"))); len(io) > 0 {
			machine.IO = io
		}
		found[name] = machine
	}
	return found, nil
}

// MachinePID finds the exact named msb machine without reading its counters.
// A missing machine returns an error: callers must not relocate another VM.
func MachinePID(name string) (int, error) {
	pids, err := machinePIDs(map[string]bool{name: true})
	if err != nil {
		return 0, err
	}
	pid, ok := pids[name]
	if !ok { // A detached VM can exit between boot and process discovery.
		return 0, fmt.Errorf("msb machine %q not found in /proc", name)
	}
	return pid, nil
}

// machinePIDs shares command-line discovery between relocation and sampling.
func machinePIDs(names map[string]bool) (map[string]int, error) {
	found := map[string]int{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("list /proc: %w", err)
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join("/proc", entry.Name())
		cmdline, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil {
			// The process exited after the listing.
			continue
		}
		name := machineName(strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00"))
		if !names[name] {
			continue
		}
		found[name] = pid
	}
	return found, nil
}

// readThreads sums a process's threads by name.
func readThreads(dir string, delay bool) map[string]ThreadGroup {
	groups := map[string]ThreadGroup{}
	tasks, err := os.ReadDir(filepath.Join(dir, "task"))
	if err != nil {
		return groups
	}
	for _, task := range tasks {
		comm, fields, ok := parseStat(read(filepath.Join(dir, "task", task.Name(), "stat")))
		if !ok {
			continue
		}
		group := groups[comm]
		group.Count++
		group.CPUSeconds += float64(fields.utime+fields.stime) / userHZ
		if delay {
			blkio := float64(fields.blkio) / userHZ
			if group.BlkioSeconds != nil {
				blkio += *group.BlkioSeconds
			}
			group.BlkioSeconds = &blkio
		}
		groups[comm] = group
	}
	return groups
}

type statFields struct{ utime, stime, blkio uint64 }

// parseStat reads a /proc/<pid>/task/<tid>/stat line: the name between the
// first "(" and the last ")", then utime, stime and delayacct_blkio_ticks
// (fields 14, 15 and 42, counting from one).
func parseStat(stat string) (string, statFields, bool) {
	open, end := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if open < 0 || end < open || end+2 > len(stat) {
		return "", statFields{}, false
	}
	f := strings.Fields(stat[end+2:])
	// f[0] is field 3, so field k is f[k-3].
	const utime, stime, blkio = 14 - 3, 15 - 3, 42 - 3
	if len(f) <= blkio {
		return "", statFields{}, false
	}
	// A field that does not parse makes the line unreadable rather than zero.
	bad := false
	n := func(i int) uint64 {
		value, err := strconv.ParseUint(f[i], 10, 64)
		bad = bad || err != nil
		return value
	}
	fields := statFields{utime: n(utime), stime: n(stime), blkio: n(blkio)}
	return stat[open+1 : end], fields, !bad
}

// parsePressure parses a PSI file, or returns nil for a missing one.
func parsePressure(text string) Pressure {
	if text == "" {
		return nil
	}
	p := Pressure{}
	for line := range strings.SplitSeq(strings.TrimSpace(text), "\n") {
		kind, rest, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		values := map[string]float64{}
		for field := range strings.FieldsSeq(rest) {
			key, raw, ok := strings.Cut(field, "=")
			if !ok {
				continue
			}
			if value, err := strconv.ParseFloat(raw, 64); err == nil {
				values[key] = value
			}
		}
		p[kind] = values
	}
	return p
}

// keyValues parses "name value" and "name: value [kB]" lines into integers,
// skipping lines whose value is not one.
func keyValues(text string) map[string]uint64 {
	out := map[string]uint64{}
	scanner := bufio.NewScanner(bytes.NewBufferString(text))
	for scanner.Scan() {
		f := strings.Fields(scanner.Text())
		if len(f) < 2 {
			continue
		}
		if value, err := strconv.ParseUint(f[1], 10, 64); err == nil {
			out[strings.TrimSuffix(f[0], ":")] = value
		}
	}
	return out
}

func pick(values map[string]uint64, keys []string) map[string]uint64 {
	out := map[string]uint64{}
	for _, key := range keys {
		if value, ok := values[key]; ok {
			out[key] = value
		}
	}
	return out
}

// read returns a file's contents, or "" for a file that is absent or
// unreadable: every counter here is optional, and its absence is recorded as
// an absent key or a null rather than a zero.
func read(path string) string {
	content, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(content)
}

// machineName is the sandbox an `msb machine` command line runs, or "".
func machineName(argv []string) string {
	if len(argv) < 2 || filepath.Base(argv[0]) != "msb" {
		return ""
	}
	machine := false
	for i, arg := range argv[1:] {
		switch {
		case arg == "machine":
			machine = true
		case machine && arg == "--name" && i+2 < len(argv):
			return argv[i+2]
		case machine && strings.HasPrefix(arg, "--name="):
			return strings.TrimPrefix(arg, "--name=")
		}
	}
	return ""
}
