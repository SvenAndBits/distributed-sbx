package sharedir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Where the bundles are looked for, and what is said when they are nowhere.
//
// The two layouts are the two shapes a package has, and each is laid out here
// as the package really lays it out: the tarball and the guest layer put the
// share tree beside the binary, the .deb puts the binary in `/usr/bin` and the
// tree in `/usr/share`. Both are walked from a directory a binary would be in,
// because a test binary sits in neither and proves neither.
func TestTheShareDirectoryIsFoundBesideTheBinaryOrAboveIt(t *testing.T) {
	t.Parallel()

	for what, layout := range map[string]struct {
		binIn string
		share string
	}{
		// distributed-node and share/distributed/ in one directory, which is
		// what `tar xzf` onto a PATH leaves and what `make build` writes.
		"a tarball": {binIn: "usr/local/bin", share: "usr/local/bin/share/distributed"},
		// /usr/bin/distributed-node and /usr/share/distributed, which is the
		// .deb.
		"a .deb": {binIn: "usr/bin", share: "usr/share/distributed"},
		// /opt/distributed/bin/distributed-node and the plugins beside it under
		// the layer's own share tree.
		"the guest layer": {binIn: "opt/distributed/bin", share: "opt/distributed/share/distributed"},
	} {
		root := t.TempDir()
		bin := filepath.Join(root, layout.binIn)
		share := filepath.Join(root, layout.share)
		for _, dir := range []string{bin, share} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatalf("%s: lay out %s: %v", what, dir, err)
			}
		}

		found, err := dirFrom(bin)
		if err != nil {
			t.Errorf("%s: dirFrom(%s) = %v, want the share tree", what, bin, err)
			continue
		}
		// Compared as resolved paths: the second candidate is reached through a
		// `..`, and what matters is the directory it lands in.
		gotResolved, wantResolved := resolve(t, found), resolve(t, share)
		if gotResolved != wantResolved {
			t.Errorf("%s: dirFrom(%s) = %s, want %s", what, bin, gotResolved, wantResolved)
		}
	}

	// And a machine with neither is told both places that were looked at,
	// rather than left with a node that quietly wires no opencode.
	empty := t.TempDir()
	_, err := dirFrom(empty)
	if err == nil {
		t.Fatal("a directory with no share tree above or beside it found one")
	}
	for _, place := range []string{
		filepath.Join(empty, "share", "distributed"),
		filepath.Join(empty, "..", "share", "distributed"),
	} {
		if !strings.Contains(err.Error(), place) {
			t.Errorf("error = %v, want it to name %s", err, place)
		}
	}
}

// resolve is a path with its symlinks followed and its `..` removed, so two
// spellings of one directory compare equal — a temporary directory on a Mac is
// reached through /var, which is a link to /private/var.
func resolve(t *testing.T, path string) string {
	t.Helper()

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}

	return resolved
}

// An explicit share directory wins, and one that is named but not there is an
// error rather than a reason to go looking elsewhere: somebody who names a
// directory means that directory.
func TestANamedShareDirectoryWins(t *testing.T) {
	root := t.TempDir()
	named := filepath.Join(root, "named")
	if err := os.MkdirAll(named, 0o755); err != nil {
		t.Fatalf("make a share directory: %v", err)
	}

	t.Setenv(Env, named)
	if found, err := Dir(); err != nil || found != named {
		t.Errorf("Dir() = %q, %v, want the directory %s names", found, err, Env)
	}

	t.Setenv(Env, filepath.Join(root, "gone"))
	if _, err := Dir(); err == nil {
		t.Error("a share directory that is not there was accepted")
	}
}
