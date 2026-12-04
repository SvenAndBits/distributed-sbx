package golden

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
)

const shrinkTestCapacity = 64 << 20

func shrinkTools(t *testing.T) storage.E2FS {
	t.Helper()
	path, err := exec.LookPath("mke2fs")
	if err != nil {
		t.Fatal(err)
	}
	return storage.E2FS{Dir: filepath.Dir(path)}
}

func shrinkDisk(t *testing.T, tools storage.E2FS, b *Build) string {
	t.Helper()
	path := filepath.Join(b.Directory, "working.ext4")
	if err := tools.Create(t.Context(), path, shrinkTestCapacity, nil); err != nil {
		t.Fatal(err)
	}
	return path
}

// Real host tools cover this process boundary directly; a VM is unnecessary
// because the builder has already stopped and released the disk before this API.
func TestShrinkAndInstallPreservesFiles(t *testing.T) {
	for _, corrected := range []bool{false, true} {
		t.Run(map[bool]string{false: "clean", true: "corrected"}[corrected], func(t *testing.T) {
			s := openStore(t)
			b, err := s.BeginBuild("project")
			if err != nil {
				t.Fatal(err)
			}
			tools := shrinkTools(t)
			path := shrinkDisk(t, tools, b)
			payload := bytes.Repeat([]byte("golden disk file content\n"), 150000)
			source := filepath.Join(t.TempDir(), "payload")
			if err := os.WriteFile(source, payload, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := shrinkTool(t.Context(), tools.Dir, "debugfs", "-w", "-R", "write "+source+" /payload", path); err != nil {
				t.Fatal(err)
			}
			if corrected {
				// A wrong inode link count is repairable by preen, with exit 1.
				if err := shrinkTool(t.Context(), tools.Dir, "debugfs", "-w", "-R", "sif /payload links_count 5", path); err != nil {
					t.Fatal(err)
				}
				probe := filepath.Join(t.TempDir(), "repair.ext4")
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(probe, data, 0o600); err != nil {
					t.Fatal(err)
				}
				err = shrinkTool(t.Context(), tools.Dir, "e2fsck", "-f", "-p", "-E", "discard", probe)
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 {
					t.Fatalf("repair fixture must return exit 1: %v", err)
				}
			}
			refs, skipped := []string{"alpine:3", "redis:7"}, []string{"redis:7"}
			if err := s.ShrinkAndInstall(t.Context(), *b, path, tools, refs, skipped); err != nil {
				t.Fatal(err)
			}
			g, f, err := s.Current(b.Key)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := f.Close(); err != nil {
					t.Error(err)
				}
			}()
			if g.ID != b.ID || g.SizeBytes >= shrinkTestCapacity || g.SizeBytes <= int64(len(payload)) || !reflect.DeepEqual(g.Refs, refs) || !reflect.DeepEqual(g.Skipped, skipped) {
				t.Fatalf("installed metadata: %+v", g)
			}
			if err := shrinkTool(t.Context(), tools.Dir, "e2fsck", "-f", "-n", f.Name()); err != nil {
				t.Fatal(err)
			}
			dump := filepath.Join(t.TempDir(), "payload")
			if err := shrinkTool(t.Context(), tools.Dir, "debugfs", "-R", "dump /payload "+dump, f.Name()); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(dump)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("payload changed: %v", err)
			}
			for _, removed := range []string{path, path + ".partial"} {
				if _, err := os.Stat(removed); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unpublished disk remains: %s: %v", removed, err)
				}
			}
			builds, err := s.Recover()
			if err != nil || len(builds) != 1 || builds[0] != *b {
				t.Fatalf("runtime ownership lost: %+v: %v", builds, err)
			}
			if err := s.FinishBuild(*b); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestShrinkAndInstallRejectsInvalidOutput(t *testing.T) {
	for _, failure := range []string{"corrupt", "canceled", "outside", "stale", "partial", "tool-directory"} {
		t.Run(failure, func(t *testing.T) {
			s := openStore(t)
			previous := install(t, s, "project", "previous disk")
			b, err := s.BeginBuild("project")
			if err != nil {
				t.Fatal(err)
			}
			tools := shrinkTools(t)
			path := shrinkDisk(t, tools, b)
			ctx := t.Context()
			build := *b
			want := ""
			switch failure {
			case "corrupt":
				if err := os.WriteFile(path, []byte("not ext4"), 0o600); err != nil {
					t.Fatal(err)
				}
				want = "e2fsck"
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = "context canceled"
			case "outside":
				outside := filepath.Join(t.TempDir(), "working.ext4")
				if err := os.Rename(path, outside); err != nil {
					t.Fatal(err)
				}
				path = outside
				want = "build directory"
			case "stale":
				build.ID = newID()
				want = "identity mismatch"
			case "partial":
				if err := os.WriteFile(path+".partial", []byte("other output"), 0o600); err != nil {
					t.Fatal(err)
				}
				want = "partial already exists"
			case "tool-directory":
				tools.Dir = t.TempDir()
				want = "no such file"
			}
			err = s.ShrinkAndInstall(ctx, build, path, tools, []string{"alpine:3"}, nil)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("wanted %q, got %v", want, err)
			}
			g, f, err := s.Current(b.Key)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := f.Close(); err != nil {
					t.Error(err)
				}
			}()
			if g.ID != previous.ID {
				t.Fatalf("replaced previous disk on failure: %+v", g)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("removed failed disk before runtime cleanup: %v", err)
			}
		})
	}
}
