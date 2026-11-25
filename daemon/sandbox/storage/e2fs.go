package storage

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// E2FS uses host e2fsprogs. No mount, privilege, loop device or reflink is needed.
type E2FS struct {
	// Dir, when set, is where the e2fsprogs tools live; empty means PATH.
	// Homebrew keeps e2fsprogs keg-only, off every PATH.
	Dir string
}

// Tools are the e2fsprogs executables the backend runs.
var Tools = []string{"mke2fs", "e2fsck", "resize2fs", "dumpe2fs"}

// tool runs an e2fsprogs executable from PATH; the tests use it directly.
func tool(ctx context.Context, name string, args ...string) error {
	return E2FS{}.tool(ctx, name, args...)
}

// bin is where a tool runs from: the keg when one is set, else PATH.
func (e E2FS) bin(name string) string {
	if e.Dir != "" {
		return filepath.Join(e.Dir, name)
	}
	return name
}

func (e E2FS) tool(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, e.bin(name), args...)
	output, err := cmd.CombinedOutput()
	if err != nil { // Tool failures, including ENOSPC, must reach the operator.
		return fmt.Errorf("%s: %w: %s", name, err, output)
	}
	return nil
}

func (e E2FS) Create(ctx context.Context, path string, capacity int64, layout []string) (resultErr error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("create ext4 image: %w", err)
	}
	err = f.Truncate(capacity)
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	// mke2fs -d populates the new filesystem from a directory tree; an empty
	// staging directory formats an empty disk.
	staging, err := os.MkdirTemp(filepath.Dir(path), ".layout-")
	if err != nil {
		return fmt.Errorf("stage disk layout: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(staging); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("remove disk layout staging: %w", err))
		}
	}()
	for _, dir := range layout {
		if !filepath.IsLocal(dir) {
			return fmt.Errorf("disk layout entry %q escapes the disk", dir)
		}
		if err := os.MkdirAll(filepath.Join(staging, dir), 0o755); err != nil {
			return fmt.Errorf("stage disk layout: %w", err)
		}
	}
	if err := e.tool(ctx, "mke2fs", "-q", "-t", "ext4", "-F", "-m", "0", "-E", "lazy_itable_init=0,lazy_journal_init=0", "-d", staging, path); err != nil {
		return err
	}
	return e.tool(ctx, "e2fsck", "-f", "-n", path)
}

// needsRecovery reads the superblock header with dumpe2fs and reports whether
// the image only needs its journal replayed. An unclean stop leaves the
// needs_recovery feature set and the state not clean; e2fsck -f -n then refuses
// the image (exit 4) although nothing is corrupt. A dumpe2fs that cannot read
// the header says nothing here: the e2fsck below reports the real damage.
func (e E2FS) needsRecovery(ctx context.Context, path string) bool {
	out, err := exec.CommandContext(ctx, e.bin("dumpe2fs"), "-h", path).Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		name, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		value = strings.TrimSpace(value)
		switch name {
		case "Filesystem features":
			if slices.Contains(strings.Fields(value), "needs_recovery") {
				return true
			}
		case "Filesystem state":
			// "clean with errors" is damage, not a replayable journal.
			if strings.Contains(value, "not clean") {
				return true
			}
		}
	}
	return false
}

func (e E2FS) Inspect(ctx context.Context, path string) (result Filesystem, resultErr error) {
	if e.needsRecovery(ctx, path) {
		return Filesystem{NeedsRecovery: true}, nil
	}
	if err := e.tool(ctx, "e2fsck", "-f", "-n", path); err != nil {
		return Filesystem{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return Filesystem{}, fmt.Errorf("open ext4 image: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, f.Close()) }()
	var sb [1024]byte
	if _, err := f.ReadAt(sb[:], 1024); err != nil {
		return Filesystem{}, fmt.Errorf("read ext4 superblock: %w", err)
	}
	le := binary.LittleEndian
	if le.Uint16(sb[56:58]) != 0xef53 {
		return Filesystem{}, errors.New("not an ext4 superblock")
	}
	shift := le.Uint32(sb[24:28])
	if shift > 6 {
		return Filesystem{}, errors.New("invalid ext4 block size")
	}
	blocks := uint64(le.Uint32(sb[4:8]))
	free := uint64(le.Uint32(sb[12:16]))
	if le.Uint32(sb[96:100])&0x80 != 0 {
		blocks |= uint64(le.Uint32(sb[336:340])) << 32
		free |= uint64(le.Uint32(sb[344:348])) << 32
	}
	blockSize := uint64(1024) << shift
	// Corrupt superblocks must never wrap an accounting counter.
	if free > blocks || blocks > uint64(1<<63-1)/blockSize {
		return Filesystem{}, ErrInventory
	}
	return Filesystem{CapacityBytes: int64(blocks * blockSize), UsedBytes: int64((blocks - free) * blockSize)}, nil
}

func (e E2FS) GrowCopy(ctx context.Context, source, target string, capacity int64) error {
	fs, err := e.Inspect(ctx, source)
	if err != nil {
		return err
	}
	// Growth is not repair: resize2fs below needs a checked source filesystem.
	if fs.NeedsRecovery {
		return fmt.Errorf("%w: grow a recovered disk", ErrRecovery)
	}
	info, err := regular(source)
	if err != nil {
		return err
	}
	if capacity <= info.Size() {
		return errors.New("disk growth must increase capacity")
	}
	if err := copyImage(ctx, source, target, capacity); err != nil {
		return err
	}
	// Inspect proved the source clean, so this is not a repair: resize2fs
	// refuses an image whose superblock is not marked checked, and truncating
	// the copy to the new capacity leaves it needing exactly that check.
	if err := e.repairImage(ctx, target); err != nil {
		return err
	}
	if err := e.tool(ctx, "resize2fs", target); err != nil {
		return err
	}
	_, err = e.Inspect(ctx, target)
	return err
}

// RepairCopy lets ext4 replay its journal on the candidate before checking it.
// Read-only inspection of the original would reject replayable journals.
func (e E2FS) RepairCopy(ctx context.Context, source, target string) error {
	if _, err := readUUID(source); err != nil {
		return err
	}
	info, err := regular(source)
	if err != nil {
		return err
	}
	if err := copyImage(ctx, source, target, info.Size()); err != nil {
		return err
	}
	if err := e.repairImage(ctx, target); err != nil {
		return err
	}
	fs, err := e.Inspect(ctx, target)
	if err != nil {
		return err
	}
	// A repaired copy that still wants recovery is not a repair.
	if fs.NeedsRecovery {
		return fmt.Errorf("%w: repaired copy is still not clean", ErrRecovery)
	}
	return nil
}

func (e E2FS) repairImage(ctx context.Context, path string) error {
	output, err := exec.CommandContext(ctx, e.bin("e2fsck"), "-f", "-p", path).CombinedOutput()
	var exit *exec.ExitError
	// e2fsck's documented exit 1 means corrected errors, not a failed repair.
	// All other nonzero statuses (including uncorrectable data) remain errors.
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("repair candidate filesystem: %w: %s", err, output)
	}
	return nil
}

func copyImage(ctx context.Context, source, target string, capacity int64) (resultErr error) {
	in, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("open growth source: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, in.Close()) }()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("create growth candidate: %w", err)
	}
	// Sparsity is preserved without sharing extents with the disposable disk:
	// Linux walks the source's allocated ranges, other hosts scan for zeros.
	err = sparseCopy(ctx, out, in)
	if err == nil {
		err = out.Truncate(capacity)
	}
	if err == nil {
		err = out.Sync()
	}
	err = errors.Join(err, out.Close())
	if err != nil {
		return err
	}
	return nil
}

// zeroScanCopy copies from offset to end of source, writing only nonzero
// blocks and seeking over the rest. It reads every byte of the source.
func zeroScanCopy(ctx context.Context, out, in *os.File, offset int64) error {
	if _, err := in.Seek(offset, io.SeekStart); err != nil {
		return fmt.Errorf("seek source: %w", err)
	}
	if _, err := out.Seek(offset, io.SeekStart); err != nil {
		return fmt.Errorf("seek candidate: %w", err)
	}
	const blockSize = 4096
	buf := make([]byte, blockSize)
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("copy disk: %w", err)
		}
		n, err := io.ReadFull(in, buf)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return fmt.Errorf("read source block: %w", err)
		}
		nonzero := false
		for _, b := range buf[:n] {
			if b != 0 {
				nonzero = true
				break
			}
		}
		if nonzero {
			if _, err := out.Write(buf[:n]); err != nil {
				return fmt.Errorf("write candidate block: %w", err)
			}
		} else if _, err := out.Seek(int64(n), io.SeekCurrent); err != nil {
			return fmt.Errorf("seek candidate hole: %w", err)
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil
		}
	}
}
