package vm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// checkout builds a host checkout with a file, a symlink to that file, a
// directory of files, and a symlink pointing at a file outside the checkout —
// the four shapes host.expose has to have an answer for.
func checkout(t *testing.T) (dir string, outside string) {
	t.Helper()

	base := t.TempDir()
	dir = filepath.Join(base, "checkout")
	outsideDir := filepath.Join(base, "elsewhere")
	for _, d := range []string{dir, outsideDir, filepath.Join(dir, "scripts"), filepath.Join(dir, "empty")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("making %s: %v", d, err)
		}
	}

	write := func(p, content string) {
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("writing %s: %v", p, err)
		}
	}
	write(filepath.Join(dir, "compose.override.yaml"), "services: {}\n")
	write(filepath.Join(dir, "scripts", "setup.sh"), "echo setup\n")
	outside = filepath.Join(outsideDir, "id_rsa")
	write(outside, "a key the VM must never see\n")

	if err := os.Symlink("compose.override.yaml", filepath.Join(dir, "compose.link.yaml")); err != nil {
		t.Fatalf("making the inside symlink: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape.key")); err != nil {
		t.Fatalf("making the escaping symlink: %v", err)
	}
	return dir, outside
}

func TestExposedPathsMountsWhatTheAllowlistNames(t *testing.T) {
	dir, _ := checkout(t)

	paths, err := exposedPaths(dir, []string{"compose.override.yaml", "compose.link.yaml"})
	if err != nil {
		t.Fatalf("resolving the allowlist: %v", err)
	}
	if len(paths) != 2 {
		t.Fatalf("resolved %d entries, want 2: %v", len(paths), paths)
	}

	if paths[0].Guest != HostMount+"/compose.override.yaml" || paths[1].Guest != HostMount+"/compose.link.yaml" {
		t.Errorf("mounted at %q and %q, want the paths the allowlist named under %s",
			paths[0].Guest, paths[1].Guest, HostMount)
	}
	// The symlink is resolved: what is mounted is the file, not a link the
	// guest would have nothing to follow to.
	real, err := filepath.EvalSymlinks(filepath.Join(dir, "compose.override.yaml"))
	if err != nil {
		t.Fatalf("resolving the fixture: %v", err)
	}
	for i, p := range paths {
		if p.Host != real {
			t.Errorf("entry %d mounts %s, want the resolved %s", i, p.Host, real)
		}
	}
}

func TestExposedPathsRefusesWhatEscapesTheCheckout(t *testing.T) {
	dir, outside := checkout(t)

	paths, err := exposedPaths(dir, []string{"escape.key"})
	if err == nil {
		t.Fatalf("an escaping symlink resolved, giving %v", paths)
	}
	if !errors.Is(err, ErrEscapesCheckout) {
		t.Errorf("error is %v, want it to be ErrEscapesCheckout", err)
	}
	if got := err.Error(); !strings.Contains(got, "host.expose[0]") || !strings.Contains(got, outside) {
		t.Errorf("error %q does not name the entry and the path it reached", got)
	}
}

// A directory whose contents include an escape is refused as a whole. The whole
// directory is what gets mounted, so a link inside it is refused before any VM
// is booted rather than left for the guest to find.
func TestExposedPathsRefusesAnEscapeInsideAnExposedDirectory(t *testing.T) {
	dir, outside := checkout(t)
	if err := os.Symlink(outside, filepath.Join(dir, "scripts", "key")); err != nil {
		t.Fatalf("making the escaping symlink: %v", err)
	}

	if _, err := exposedPaths(dir, []string{"scripts"}); !errors.Is(err, ErrEscapesCheckout) {
		t.Errorf("resolving gave %v, want ErrEscapesCheckout", err)
	}
}

// An exposed directory is one mount, not one per file in it: the guest sees the
// directory itself.
func TestExposedPathsMountsAnExposedDirectoryWhole(t *testing.T) {
	dir, _ := checkout(t)

	paths, err := exposedPaths(dir, []string{"scripts"})
	if err != nil {
		t.Fatalf("resolving the allowlist: %v", err)
	}
	if len(paths) != 1 || paths[0].Guest != HostMount+"/scripts" {
		t.Fatalf("resolved %v, want the one directory the allowlist named", paths)
	}
	if paths[0].Host != filepath.Join(dir, "scripts") {
		t.Errorf("mounts %s, want the directory itself", paths[0].Host)
	}
}

func TestExposedPathsRefusesAPathThatIsNotThere(t *testing.T) {
	dir, _ := checkout(t)

	if _, err := exposedPaths(dir, []string{"nowhere.yaml"}); err == nil {
		t.Fatal("a path that does not exist resolved")
	} else if !strings.Contains(err.Error(), "nowhere.yaml") {
		t.Errorf("error %q does not name the missing path", err)
	}
}

func TestExposedPathsExposesNothingByDefault(t *testing.T) {
	dir, _ := checkout(t)

	paths, err := exposedPaths(dir, nil)
	if err != nil {
		t.Fatalf("resolving an empty allowlist: %v", err)
	}
	if len(paths) != 0 {
		t.Errorf("an empty allowlist resolved to %v", paths)
	}
}

// A symlink to a directory inside the checkout is an ordinary repository shape.
// It is mounted as the tree it points at rather than refused for not being a
// regular file.
func TestExposedPathsFollowsASymlinkedDirectoryInsideTheCheckout(t *testing.T) {
	dir, _ := checkout(t)
	if err := os.Symlink("scripts", filepath.Join(dir, "bin")); err != nil {
		t.Fatalf("making the directory symlink: %v", err)
	}

	paths, err := exposedPaths(dir, []string{"bin"})
	if err != nil {
		t.Fatalf("resolving the allowlist: %v", err)
	}
	if len(paths) != 1 || paths[0].Guest != HostMount+"/bin" {
		t.Fatalf("resolved %v, want the link mounted where the allowlist named it", paths)
	}
	if paths[0].Host != filepath.Join(dir, "scripts") {
		t.Errorf("mounts %s, want the directory the link points at", paths[0].Host)
	}
}

// Each entry is its own mount, so a path inside another exposed path would ask
// for a mount point inside an already read-only tree. It is refused, naming both.
func TestExposedPathsRefusesAPathInsideAnotherExposedPath(t *testing.T) {
	dir, _ := checkout(t)

	_, err := exposedPaths(dir, []string{"scripts", "scripts/setup.sh"})
	if err == nil {
		t.Fatal("an entry inside another exposed entry resolved")
	}
	if !strings.Contains(err.Error(), "scripts/setup.sh") || !strings.Contains(err.Error(), "scripts") {
		t.Errorf("error %q does not name the nested entry and the one that holds it", err)
	}
}

// The same path twice is the same clash: the second mount lands where the first
// already is.
func TestExposedPathsRefusesTheSamePathTwice(t *testing.T) {
	dir, _ := checkout(t)

	_, err := exposedPaths(dir, []string{"compose.override.yaml", "compose.override.yaml"})
	if err == nil {
		t.Fatal("the same path named twice resolved")
	}
	if !strings.Contains(err.Error(), "host.expose[1]") || !strings.Contains(err.Error(), "host.expose[0]") {
		t.Errorf("error %q does not name both entries", err)
	}
}

// A path is not "inside" another because their names share a prefix — `scripts`
// does not contain `scripts-more`. The check is on path boundaries, not string
// prefixes.
func TestExposedPathsAllowsSiblingsThatShareANamePrefix(t *testing.T) {
	dir, _ := checkout(t)
	if err := os.MkdirAll(filepath.Join(dir, "scripts-more"), 0o755); err != nil {
		t.Fatalf("making the sibling: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts-more", "x.sh"), []byte("x\n"), 0o644); err != nil {
		t.Fatalf("writing the sibling's file: %v", err)
	}

	paths, err := exposedPaths(dir, []string{"scripts", "scripts-more"})
	if err != nil {
		t.Fatalf("two siblings sharing a name prefix were refused: %v", err)
	}
	if len(paths) != 2 {
		t.Errorf("resolved %v, want both siblings", paths)
	}
}

// The cost of following those links is that one pointing back at a parent would
// be walked for ever. It is refused instead.
func TestExposedPathsRefusesASymlinkLoop(t *testing.T) {
	dir, _ := checkout(t)
	if err := os.Symlink(filepath.Join(dir, "scripts"), filepath.Join(dir, "scripts", "again")); err != nil {
		t.Fatalf("making the loop: %v", err)
	}

	if _, err := exposedPaths(dir, []string{"scripts"}); err == nil {
		t.Fatal("a directory that links to itself resolved")
	} else if !strings.Contains(err.Error(), "loop") {
		t.Errorf("the error %q does not say it is a loop", err)
	}
}
