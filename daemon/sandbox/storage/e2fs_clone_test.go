package storage

import (
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func sourceDigest(t *testing.T, src *os.File) [sha256.Size]byte {
	t.Helper()
	info, err := src.Stat()
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(src, 0, info.Size())); err != nil {
		t.Fatal(err)
	}
	return [sha256.Size]byte(h.Sum(nil))
}

func cloneSource(t *testing.T) (*os.File, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.ext4")
	if err := (E2FS{}).Create(t.Context(), path, testCapacity, Layout(Working)); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, "golden.json", `{"id":"template"}`)
	src, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := src.Close(); err != nil {
			t.Error(err)
		}
	})
	return src, path
}

func TestCloneExt4(t *testing.T) {
	for _, mode := range []string{"native", "automatic", "automatic-unlinked", "copy", "copy-unlinked", "native-unlinked"} {
		t.Run(mode, func(t *testing.T) {
			src, source := cloneSource(t)
			before := sourceDigest(t, src)
			uuid, err := readUUID(source)
			if err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(t.TempDir(), "clone.ext4")
			if mode == "native" || mode == "native-unlinked" {
				probe := filepath.Join(t.TempDir(), "probe.ext4")
				out, err := cloneFile(src, probe)
				if out != nil {
					if closeErr := out.Close(); closeErr != nil {
						t.Fatal(closeErr)
					}
				}
				if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EXDEV) {
					// Native proof callers require the clone path, never a skipped capability check.
					if os.Getenv("DISTRIBUTED_REQUIRE_NATIVE_CLONE") == "1" {
						t.Fatalf("native filesystem cloning is required: %v", err)
					}
					t.Skipf("temp filesystem cannot clone: %v", err)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode == "copy-unlinked" || mode == "native-unlinked" || mode == "automatic-unlinked" {
				if err := os.Remove(source); err != nil {
					t.Fatal(err)
				}
			}
			const capacity = 2 * testCapacity
			if mode == "copy" || mode == "copy-unlinked" {
				// Force the cross-filesystem result; all copying, ext4 repair and
				// resizing still run against real files and host e2fsprogs.
				err = (E2FS{}).clone(t.Context(), src, dst, capacity, func(*os.File, string) (*os.File, error) {
					return nil, unix.EXDEV
				})
			} else {
				err = (E2FS{}).Clone(t.Context(), src, dst, capacity)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := sourceDigest(t, src); got != before {
				t.Fatal("clone modified source bytes")
			}
			fs, err := (E2FS{}).Inspect(t.Context(), dst)
			if err != nil || fs.NeedsRecovery || fs.CapacityBytes != capacity {
				t.Fatalf("clone filesystem = %+v, error = %v", fs, err)
			}
			info, err := os.Stat(dst)
			if err != nil || info.Size() != capacity {
				t.Fatalf("clone file = %v, error = %v", info, err)
			}
			if got, err := readUUID(dst); err != nil || got != uuid {
				t.Fatalf("clone UUID = %q, want %q, error = %v", got, uuid, err)
			}
			if got := readFile(t, dst, "golden.json"); got != `{"id":"template"}` {
				t.Fatalf("clone lost template content: %q", got)
			}
		})
	}
}

func TestCloneRefusesExistingAndUndersizedDestinations(t *testing.T) {
	src, source := cloneSource(t)
	before := sourceDigest(t, src)
	if err := (E2FS{}).Clone(t.Context(), src, source, 2*testCapacity); !errors.Is(err, os.ErrExist) {
		t.Fatalf("clone over source: %v", err)
	}
	dst := filepath.Join(t.TempDir(), "small.ext4")
	if err := (E2FS{}).Clone(t.Context(), src, dst, testCapacity/2); err == nil {
		t.Fatal("undersized clone accepted")
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("undersized clone created destination: %v", err)
	}
	if got := sourceDigest(t, src); got != before {
		t.Fatal("refused clone modified source")
	}
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cloneErr := (E2FS{}).Clone(t.Context(), dir, dst, 2*testCapacity)
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if cloneErr == nil {
		t.Fatal("directory template accepted")
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory clone created destination: %v", err)
	}
}

func TestCloneFailureRetainsCandidateForCallerCleanup(t *testing.T) {
	src, source := cloneSource(t)
	// An invalid superblock cannot be repaired; only the candidate may be touched.
	f, err := os.OpenFile(source, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteAt([]byte{0, 0}, 1024+56)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		t.Fatal(err)
	}
	before := sourceDigest(t, src)
	dst := filepath.Join(t.TempDir(), "failed.ext4")
	if err := (E2FS{}).Clone(t.Context(), src, dst, 2*testCapacity); err == nil {
		t.Fatal("corrupt template accepted")
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("failed candidate must remain owned by caller: %v", err)
	}
	if got := sourceDigest(t, src); got != before {
		t.Fatal("failed clone modified source")
	}
}

func TestCloneFallbackWithExclusivelyCreatedCandidate(t *testing.T) {
	src, _ := cloneSource(t)
	before := sourceDigest(t, src)
	for _, failure := range []error{unix.ENOTSUP, unix.EOPNOTSUPP, unix.EXDEV, unix.EIO} {
		t.Run(failure.Error(), func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "candidate.ext4")
			err := (E2FS{}).clone(t.Context(), src, dst, 2*testCapacity, func(_ *os.File, path string) (*os.File, error) {
				out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
				if err != nil {
					return nil, err
				}
				return out, failure
			})
			if errors.Is(failure, unix.EIO) {
				if !errors.Is(err, failure) {
					t.Fatalf("clone failure hidden: %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if got := readFile(t, dst, "golden.json"); got != `{"id":"template"}` {
					t.Fatalf("fallback lost template content: %q", got)
				}
			}
			if got := sourceDigest(t, src); got != before {
				t.Fatal("clone modified source")
			}
		})
	}
}
