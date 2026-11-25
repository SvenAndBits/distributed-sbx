// Package instrument samples the host-side resource usage of a node's
// sandboxes once per second and writes it, with the preparation phases the
// node reports, to one JSON Lines file per sandbox.
//
// Each sandbox has a directory under the recorder's root, named after the
// sandbox, which encodes its topic and generation. The directory's
// samples.jsonl is the file being written; at MaxFileBytes it is rotated to a
// gzip-compressed samples-<UTC time>.jsonl.gz. Every sample record carries the
// host and the node's cgroup next to the sandbox's own process, and phase
// records sit between them, so a per-phase summary needs only the sandbox's
// files. Retention is the retention
// package's sweeper.
//
// Sampling reads /proc and /sys and is Linux-only; New refuses elsewhere.
package instrument

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Interval is how often each tracked sandbox is sampled.
const Interval = time.Second

// MaxFileBytes is the size at which samples.jsonl is rotated: the limit the
// runtime applies to its own runtime.log.
const MaxFileBytes = 10 << 20

// currentFile is the file a tracked sandbox's records are appended to.
const currentFile = "samples.jsonl"

// archiveTime names a rotated file. Nanoseconds keep two rotations within
// one second apart.
const archiveTime = "20060102T150405.000000000Z"

// ErrUnsupported is returned by New on a platform without /proc.
var ErrUnsupported = errors.New("sandbox instrumentation needs Linux /proc")

// delayAccountingSysctl is the first kernel release with the
// kernel.task_delayacct sysctl, as major and minor version.
var delayAccountingSysctl = [2]int{5, 14}

// PredatesDelayAccountingSysctl reports whether a kernel release, as
// /proc/sys/kernel/osrelease spells it ("5.10.0-21-amd64"), is older than
// Linux 5.14, whose kernels account task delays without a sysctl. An
// unparsable release reads as not older.
func PredatesDelayAccountingSysctl(release string) bool {
	majorText, rest, _ := strings.Cut(strings.TrimSpace(release), ".")
	minorText := strings.FieldsFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
	major, err := strconv.Atoi(majorText)
	if err != nil || len(minorText) == 0 {
		return false
	}
	minor, err := strconv.Atoi(minorText[0])
	if err != nil {
		return false
	}
	return major < delayAccountingSysctl[0] || (major == delayAccountingSysctl[0] && minor < delayAccountingSysctl[1])
}

// IsCurrent reports whether a file in a sandbox's directory is the one being
// written, as opposed to a rotated archive. The retention sweeper keeps a
// tracked sandbox's current file whatever its age.
func IsCurrent(name string) bool { return name == currentFile }

// Recorder samples the sandboxes it tracks.
//
// A sandbox is tracked from Begin, when a preparation of it starts with
// instrumentation on, until its preparation has ended and its runtime process
// is gone, or until Stop: a sandbox that is stopped, deleted or failed before
// it booted stops being sampled at a following tick, and a restart without
// instrumentation stops it at once.
type Recorder struct {
	root     string
	msbHome  string
	log      *slog.Logger
	now      func() time.Time
	maxBytes int64

	mu      sync.Mutex
	tracked map[string]*track
	// closed is set once Run has ended; nothing is written after it.
	closed bool
	// compressing counts rotated files still being compressed.
	compressing sync.WaitGroup
}

type track struct {
	file       *os.File
	written    int64
	preparing  bool
	phase      string
	detail     string
	phaseKnown bool
}

// New returns a recorder writing under root, which it creates. msbHome is the
// runtime's home; its disk is the one whose statistics are recorded.
func New(root, msbHome string, log *slog.Logger) (*Recorder, error) {
	if !supported {
		return nil, ErrUnsupported
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create sandbox instrumentation directory: %w", err)
	}
	return &Recorder{
		root:     root,
		msbHome:  msbHome,
		log:      log,
		now:      time.Now,
		maxBytes: MaxFileBytes,
		tracked:  map[string]*track{},
	}, nil
}

// Root is the directory holding one directory per sandbox.
func (r *Recorder) Root() string { return r.root }

// Begin starts, or continues, sampling a sandbox whose preparation is starting.
func (r *Recorder) Begin(sandbox string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	t := r.tracked[sandbox]
	if t == nil {
		t = &track{}
		r.tracked[sandbox] = t
	}
	t.preparing = true
	t.phaseKnown = false
}

// Phase records that a tracked sandbox's preparation entered a phase. A repeat
// of the last phase writes nothing; an untracked sandbox is ignored.
func (r *Recorder) Phase(sandbox, phase, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.tracked[sandbox]
	if t == nil || (t.phaseKnown && t.phase == phase && t.detail == detail) {
		return
	}
	t.phase, t.detail, t.phaseKnown = phase, detail, true
	r.write(sandbox, t, phaseRecord{T: r.now().UTC(), Kind: "phase", Sandbox: sandbox, Phase: phase, Detail: detail})
}

// End records that a tracked sandbox's preparation ended with outcome. The
// sandbox stays tracked while its process runs.
func (r *Recorder) End(sandbox, outcome string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.tracked[sandbox]
	if t == nil {
		return
	}
	t.preparing = false
	r.write(sandbox, t, endRecord{T: r.now().UTC(), Kind: "end", Sandbox: sandbox, Outcome: outcome})
}

// Stop ends sampling of a sandbox and closes its file.
func (r *Recorder) Stop(sandbox string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t := r.tracked[sandbox]; t != nil {
		r.closeTrack(sandbox, t)
		delete(r.tracked, sandbox)
	}
}

// Active names the tracked sandboxes, for the retention sweeper.
func (r *Recorder) Active() map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := make(map[string]bool, len(r.tracked))
	for name := range r.tracked {
		names[name] = true
	}
	return names
}

// Run samples every Interval until ctx ends, then closes every file.
func (r *Recorder) Run(ctx context.Context) {
	ticker := time.NewTicker(Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			r.close()
			r.compressing.Wait()
			return
		case <-ticker.C:
			r.Sample()
		}
	}
}

// Sample writes one sample record for every tracked sandbox and stops
// tracking those whose preparation ended and whose process is gone.
func (r *Recorder) Sample() {
	// Which sandboxes to read, and whether each was preparing before the
	// read: one whose preparation ends during the read may have booted after
	// the scan, so it is only dropped by a later read that finds no process.
	r.mu.Lock()
	names := make(map[string]bool, len(r.tracked))
	preparing := make(map[string]bool, len(r.tracked))
	for name, t := range r.tracked {
		names[name] = true
		preparing[name] = t.preparing
	}
	r.mu.Unlock()
	if len(names) == 0 {
		return
	}

	// Read outside the lock: a scan of /proc must not hold up phase markers.
	at := r.now().UTC()
	delay := delayAccounting()
	host := readHost(r.msbHome)
	cgroup := readCgroup()
	machines, scanErr := findMachines(names, delay)
	if scanErr != nil {
		// Without the process table no sandbox is known to have exited: every
		// sample says msb null this tick, and nothing stops being tracked.
		r.log.Warn("sampling sandboxes", "error", scanErr)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for name := range names {
		// Begun again, stopped or ended since the read: the record is still
		// this sandbox's reading, or nothing if it is no longer tracked.
		t := r.tracked[name]
		if t == nil {
			continue
		}
		machine := machines[name]
		r.write(name, t, sampleRecord{
			T: at, Kind: "sample", Sandbox: name, DelayAccounting: delay,
			Host: host, Cgroup: cgroup, Machine: machine,
		})
		if scanErr == nil && machine == nil && !t.preparing && !preparing[name] {
			r.closeTrack(name, t)
			delete(r.tracked, name)
		}
	}
}

func (r *Recorder) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	for name, t := range r.tracked {
		r.closeTrack(name, t)
	}
	clear(r.tracked)
}

func (r *Recorder) closeTrack(name string, t *track) {
	if t.file == nil {
		return
	}
	if err := t.file.Close(); err != nil {
		r.log.Warn("closing sandbox instrumentation", "sandbox", name, "error", err)
	}
	t.file = nil
}

// write appends one record. A failure is logged: the recorder has no caller
// to return it to, and sampling continues with the next record.
func (r *Recorder) write(sandbox string, t *track, record any) {
	line, err := json.Marshal(record)
	if err != nil {
		r.log.Warn("encoding a sandbox instrumentation record", "sandbox", sandbox, "error", err)
		return
	}
	line = append(line, '\n')
	if err := r.append(sandbox, t, line); err != nil {
		r.log.Warn("writing sandbox instrumentation", "sandbox", sandbox, "error", err)
	}
}

func (r *Recorder) append(sandbox string, t *track, line []byte) error {
	dir := filepath.Join(r.root, sandbox)
	// An empty file is not rotated, so a single line over the limit is still
	// written rather than rotating an empty file forever.
	if t.file != nil && t.written > 0 && t.written+int64(len(line)) > r.maxBytes {
		if err := r.rotate(dir, t); err != nil {
			return err
		}
	}
	if t.file == nil {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
		file, err := os.OpenFile(filepath.Join(dir, currentFile), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return fmt.Errorf("open %s: %w", currentFile, err)
		}
		info, err := file.Stat()
		if err != nil {
			_ = file.Close()
			return fmt.Errorf("inspect %s: %w", currentFile, err)
		}
		t.file, t.written = file, info.Size()
	}
	n, err := t.file.Write(line)
	t.written += int64(n)
	if err != nil {
		return fmt.Errorf("append to %s: %w", currentFile, err)
	}
	return nil
}

// rotate moves the current file aside, compressed, and leaves the next append
// to open a fresh one.
func (r *Recorder) rotate(dir string, t *track) error {
	if err := t.file.Close(); err != nil {
		return fmt.Errorf("close %s for rotation: %w", currentFile, err)
	}
	t.file, t.written = nil, 0
	archive := filepath.Join(dir, "samples-"+r.now().UTC().Format(archiveTime)+".jsonl")
	if err := os.Rename(filepath.Join(dir, currentFile), archive); err != nil {
		return fmt.Errorf("rotate %s: %w", currentFile, err)
	}
	// Compressed outside the recorder's lock, so a phase marker is not held
	// up behind it.
	r.compressing.Add(1)
	go func() {
		defer r.compressing.Done()
		if err := compress(archive); err != nil {
			r.log.Warn("compressing rotated sandbox instrumentation", "file", archive, "error", err)
		}
	}()
	return nil
}

// compress replaces path with path.gz. The .gz appears only once complete; an
// uncompressed archive left by a failure is still swept by age.
func compress(path string) error {
	source, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = source.Close() }()

	partial := path + ".gz.partial"
	target, err := os.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", partial, err)
	}
	zipped := gzip.NewWriter(target)
	_, copyErr := io.Copy(zipped, source)
	closeErr := errors.Join(zipped.Close(), target.Close())
	if err := errors.Join(copyErr, closeErr); err != nil {
		_ = os.Remove(partial)
		return fmt.Errorf("compress %s: %w", path, err)
	}
	if err := os.Rename(partial, path+".gz"); err != nil {
		return fmt.Errorf("publish %s.gz: %w", path, err)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove compressed %s: %w", path, err)
	}
	return nil
}

// The three kinds of record a sandbox's file holds, told apart by Kind.

type sampleRecord struct {
	T       time.Time `json:"t"`
	Kind    string    `json:"kind"`
	Sandbox string    `json:"sandbox"`
	// DelayAccounting is whether the kernel accounted task delays at the time
	// of the sample. Without it the kernel records no block I/O delay, and
	// blkioSeconds is absent from every thread group rather than zero.
	DelayAccounting bool     `json:"delayacct"`
	Host            Host     `json:"host"`
	Cgroup          *Cgroup  `json:"cgroup"`
	Machine         *Machine `json:"msb"`
}

type phaseRecord struct {
	T       time.Time `json:"t"`
	Kind    string    `json:"kind"`
	Sandbox string    `json:"sandbox"`
	Phase   string    `json:"phase"`
	Detail  string    `json:"detail"`
}

type endRecord struct {
	T       time.Time `json:"t"`
	Kind    string    `json:"kind"`
	Sandbox string    `json:"sandbox"`
	Outcome string    `json:"outcome"`
}

// Host is the machine's counters. CPU is in USER_HZ ticks, memory in kB, as
// the kernel reports them; a counter the kernel did not report is an absent
// key, and a disk that could not be found is null.
type Host struct {
	CPUTicks map[string]uint64   `json:"cpuTicks"`
	Disk     *Disk               `json:"disk"`
	MemoryKB map[string]uint64   `json:"memoryKb"`
	Pressure map[string]Pressure `json:"pressure"`
}

// Disk is the /proc/diskstats line of the disk holding the runtime's home.
// Flushes and FlushMs are null on a kernel that does not report them.
type Disk struct {
	Device     string  `json:"device"`
	Reads      uint64  `json:"reads"`
	ReadBytes  uint64  `json:"readBytes"`
	Writes     uint64  `json:"writes"`
	WriteBytes uint64  `json:"writeBytes"`
	InFlight   uint64  `json:"inFlight"`
	IOMs       uint64  `json:"ioMs"`
	WeightedMs uint64  `json:"weightedMs"`
	Flushes    *uint64 `json:"flushes"`
	FlushMs    *uint64 `json:"flushMs"`
}

// Pressure is one resource's PSI lines: "some" and "full", each with avg10,
// avg60, avg300 and the cumulative stall total in microseconds.
type Pressure map[string]map[string]float64

// Cgroup is the node service's cgroup v2 counters.
type Cgroup struct {
	Path          string              `json:"path"`
	CPU           map[string]uint64   `json:"cpu"`
	MemoryCurrent *uint64             `json:"memoryCurrent"`
	Memory        map[string]uint64   `json:"memory"`
	Pressure      map[string]Pressure `json:"pressure"`
}

// Machine is one sandbox's `msb machine` process. A counter that could not be
// read is null.
type Machine struct {
	PID int `json:"pid"`
	// CPUSeconds is the whole process's CPU time, exited threads included.
	CPUSeconds *float64               `json:"cpuSeconds"`
	RSSKB      *uint64                `json:"rssKb"`
	IO         map[string]uint64      `json:"io"`
	Threads    map[string]ThreadGroup `json:"threads"`
}

// ThreadGroup sums the process's live threads of one name (fc_vcpu 0, block
// worker, tokio-rt-worker, …). A thread that exits takes its time with it, so
// a group's sums can fall between samples.
type ThreadGroup struct {
	Count      int     `json:"count"`
	CPUSeconds float64 `json:"cpuSeconds"`
	// BlkioSeconds is absent when delay accounting is off.
	BlkioSeconds *float64 `json:"blkioSeconds,omitempty"`
}
