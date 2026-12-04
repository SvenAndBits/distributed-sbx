//go:build sandboxvm

package smoke

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// trickyNames is one file per way a shell could take a name apart: the guest's
// own shell is where the listing's quoting is really tested.
func trickyNames() []string {
	return []string{
		"plain.txt", "spaced name.txt", "single'quote.txt", "dollar$sign.txt",
		"back`tick.txt", "new\nline.txt", "star*glob.txt",
	}
}

// stepFiles is the hub's file browser aimed at the topic: it lists, reads,
// writes, deletes, moves and creates the guest's files, greys what the
// guest's git ignores and marks what it says changed, reads committed bytes
// out of the guest's object store, holds a save to the content it was read at,
// refuses to save onto a symlink, and stays under the root it was given.
func stepFiles(t *testing.T, s *smoke) {
	backend := vm.NewFiles(s.sandbox(t))
	t.Run("missing-details", func(t *testing.T) { stepMissingFileDetails(t, s) })
	t.Run("ranges", func(t *testing.T) { stepFileRanges(t, s) })

	t.Run("list read write delete", func(t *testing.T) {
		const root = "/work/repo"
		// Committed first, so "modified" can be told from "untracked". The
		// identity rides on the command line: the image carries no user config.
		const identity = "git -c user.name=Test -c user.email=test@example.invalid "
		seed := []string{
			"set -e", "mkdir -p " + root + "/sub", "cd " + root, "git init -q .",
			`printf '*.log\n' > .gitignore`, `printf 'hello guest\n' > a.txt`, `printf 'noise\n' > build.log`,
			`printf 'inner\n' > sub/inner.txt`, `printf 'tracked\n' > tracked.txt`,
		}
		for _, name := range trickyNames() {
			seed = append(seed, "printf 'seeded\\n' > "+shellQuote(name))
		}
		seed = append(seed, identity+"add .", identity+"commit -qm init",
			`printf 'changed\n' >> tracked.txt`, `printf 'fresh\n' > fresh.txt`, `printf 'deep\n' > sub/new.txt`)
		s.must(t, strings.Join(seed, "\n"))

		list, err := backend.List(s.ctx, root, root)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		want := map[string]struct {
			ignored bool
			status  protocol.FileStatus
		}{
			"build.log": {ignored: true}, "sub": {status: protocol.FileUntracked}, "a.txt": {},
			"tracked.txt": {status: protocol.FileModified}, "fresh.txt": {status: protocol.FileUntracked}, ".gitignore": {},
		}
		dated := map[string]bool{}
		for _, entry := range list.Entries {
			if w, listed := want[entry.Name]; listed {
				if entry.Ignored != w.ignored || entry.Status != w.status {
					t.Errorf("%s is ignored=%v status=%q, want ignored=%v status=%q", entry.Name, entry.Ignored, entry.Status, w.ignored, w.status)
				}
				delete(want, entry.Name)
			}
			// Modification times from the guest's own stat, from this run.
			if age := time.Since(entry.ModTime); !entry.ModTime.IsZero() && age >= 0 && age <= time.Hour {
				dated[entry.Name] = true
			}
		}
		for name := range want {
			t.Errorf("%q is not in the guest listing %s", name, entryNames(list))
		}
		for _, name := range trickyNames() {
			if !dated[name] {
				t.Errorf("%q has no dated entry in the guest listing %s", name, entryNames(list))
			}
		}

		reader, size, err := backend.Open(s.ctx, root, root+"/a.txt")
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		raw, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil || string(raw) != "hello guest\n" || size != int64(len(raw)) {
			t.Fatalf("read %q (size %d, %v), want %q", raw, size, err, "hello guest\n")
		}

		const written = "written from the host\n"
		if _, err := backend.Write(s.ctx, root, root+"/b.txt", strings.NewReader(written), false, ""); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if got := s.must(t, "cat "+root+"/b.txt"); got != written {
			t.Fatalf("the guest reads back %q, want %q", got, written)
		}
		if _, err := backend.Write(s.ctx, root, root+"/b.txt", strings.NewReader("x"), false, ""); !errors.Is(err, files.ErrExists) {
			t.Fatalf("Write over an existing file = %v, want ErrExists", err)
		}

		if err := backend.Delete(s.ctx, root, root+"/build.log", false); err != nil {
			t.Fatalf("Delete build.log: %v", err)
		}
		if err := backend.Delete(s.ctx, root, root+"/sub", false); !errors.Is(err, files.ErrNotEmpty) {
			t.Fatalf("Delete sub without recursive = %v, want ErrNotEmpty", err)
		}
		if err := backend.Delete(s.ctx, root, root+"/sub", true); err != nil {
			t.Fatalf("Delete sub recursively: %v", err)
		}
		if _, exit := s.sh(t, "test -e "+root+"/sub || test -e "+root+"/build.log"); exit == 0 {
			t.Fatal("a deleted entry is still in the guest")
		}

		if _, err := backend.List(s.ctx, root, "/etc"); !errors.Is(err, files.ErrEscapes) {
			t.Fatalf("List /etc under %s = %v, want ErrEscapes", root, err)
		}
		// A relative root is the guest's home, as the node derives one before
		// the harness has reported where it is: the clone is there.
		rel, err := backend.List(s.ctx, cloneWorkDir, cloneWorkDir)
		if err != nil {
			t.Fatalf("List of a home-relative root: %v", err)
		}
		if got := entryNames(rel); !strings.Contains(got, "README.md") {
			t.Fatalf("the home-relative listing %s does not hold the clone", got)
		}
	})

	t.Run("head", func(t *testing.T) {
		const root = "/work/head"
		s.must(t, strings.Join([]string{
			"set -e", "mkdir -p " + root + "/sub", "cd " + root, "git init -q .",
			"git config user.email guest@example.com", "git config user.name 'A Guest'",
			`printf 'as committed\n' > tracked.txt`, `printf 'inner, as committed\n' > sub/inner.txt`,
			"git add -A", "git commit -q -m 'the commit under test'",
			`printf 'as edited in the guest\n' > tracked.txt`, `printf 'never added\n' > fresh.txt`,
		}, "\n"))
		if got := s.must(t, "cat "+root+"/tracked.txt"); got != "as edited in the guest\n" {
			t.Fatalf("the working copy reads %q", got)
		}
		for _, c := range []struct{ root, at, want string }{
			{root, root + "/tracked.txt", "as committed\n"},
			{root, root + "/sub/inner.txt", "inner, as committed\n"},
			{root + "/sub", root + "/sub/inner.txt", "inner, as committed\n"},
		} {
			reader, size, err := backend.Head(s.ctx, c.root, c.at)
			if err != nil {
				t.Fatalf("Head %s under %s: %v", c.at, c.root, err)
			}
			content, err := io.ReadAll(reader)
			_ = reader.Close()
			if err != nil || string(content) != c.want || size != int64(len(content)) {
				t.Errorf("Head %s under %s = %q (size %d, %v), want %q", c.at, c.root, content, size, err, c.want)
			}
		}
		for _, c := range []struct {
			root, at string
			want     error
		}{
			{root, root + "/fresh.txt", files.ErrNotFound},
			{"/tmp", "/tmp/nowhere.txt", files.ErrNotFound},
			{root, "/etc/hostname", files.ErrEscapes},
			{root, root + "/sub", files.ErrNotAFile},
			{root, root + "/nothing-here.txt", files.ErrNotFound},
		} {
			if _, _, err := backend.Head(s.ctx, c.root, c.at); !errors.Is(err, c.want) {
				t.Errorf("Head %s under %s = %v, want %v", c.at, c.root, err, c.want)
			}
		}
	})

	t.Run("move and create", func(t *testing.T) {
		const root = "/work/move"
		s.must(t, "set -e; mkdir -p "+root+"/sub "+root+"/empty "+root+"/full; printf 'the contents\\n' > "+root+"/a.txt; "+
			"printf 'occupied\\n' > "+root+"/taken.txt; printf 'inner\\n' > "+root+"/full/inner.txt; "+
			"ln -s "+root+"/gone "+root+"/dangling; ln -s "+root+"/gone "+root+"/dangling-two")

		if err := backend.Move(s.ctx, root, root+"/a.txt", root+"/sub/renamed.txt", false); err != nil {
			t.Fatalf("Move: %v", err)
		}
		if got := s.must(t, "cat "+root+"/sub/renamed.txt"); got != "the contents\n" {
			t.Fatalf("the moved file reads %q", got)
		}
		if _, exit := s.sh(t, "test -e "+root+"/a.txt"); exit == 0 {
			t.Error("the old name is still there")
		}
		if err := backend.Move(s.ctx, root, root+"/sub/renamed.txt", root+"/taken.txt", false); !errors.Is(err, files.ErrExists) {
			t.Fatalf("Move onto an existing file = %v, want ErrExists", err)
		}
		if err := backend.Move(s.ctx, root, root+"/sub/renamed.txt", root+"/taken.txt", true); err != nil {
			t.Fatalf("Move with overwrite: %v", err)
		}
		if got := s.must(t, "cat "+root+"/taken.txt"); got != "the contents\n" {
			t.Fatalf("the overwrite left %q", got)
		}
		if err := backend.Move(s.ctx, root, root+"/taken.txt", "/etc/taken.txt", true); !errors.Is(err, files.ErrEscapes) {
			t.Errorf("Move out of %s = %v, want ErrEscapes", root, err)
		}
		// Overwrite replaces a file and only a file.
		for _, dest := range []string{"/empty", "/full"} {
			for _, overwrite := range []bool{false, true} {
				if err := backend.Move(s.ctx, root, root+"/taken.txt", root+dest, overwrite); !errors.Is(err, files.ErrExists) {
					t.Errorf("Move onto %s (overwrite=%v) = %v, want ErrExists", dest, overwrite, err)
				}
			}
		}
		if err := backend.Move(s.ctx, root, root+"/empty", root+"/taken.txt", true); !errors.Is(err, files.ErrNotADir) {
			t.Errorf("Move a directory onto a file = %v, want ErrNotADir", err)
		}
		// A dangling symlink is something at the path.
		if err := backend.Move(s.ctx, root, root+"/taken.txt", root+"/dangling", false); !errors.Is(err, files.ErrExists) {
			t.Errorf("Move onto a dangling symlink = %v, want ErrExists", err)
		}
		if err := backend.Create(s.ctx, root, root+"/dangling", true); !errors.Is(err, files.ErrExists) {
			t.Errorf("Mkdir over a dangling symlink = %v, want ErrExists", err)
		}
		if err := backend.Delete(s.ctx, root, root+"/dangling", false); err != nil {
			t.Fatalf("Delete a dangling symlink: %v", err)
		}
		if _, err := backend.Write(s.ctx, root, root+"/dangling-two", strings.NewReader("replaced\n"), true, ""); err != nil {
			t.Fatalf("Write onto a dangling symlink with overwrite: %v", err)
		}
		if _, exit := s.sh(t, "test -L "+root+"/dangling || test -L "+root+"/dangling-two"); exit == 0 {
			t.Error("a symlink the backend removed or replaced is still a symlink")
		}

		if err := backend.Create(s.ctx, root, root+"/missing/deep", true); err != nil {
			t.Fatalf("creating missing parents: %v", err)
		}
		if err := backend.Create(s.ctx, root, root+"/missing/deep", true); !errors.Is(err, files.ErrExists) {
			t.Errorf("Mkdir over an existing directory = %v, want ErrExists", err)
		}
		if err := backend.Create(s.ctx, root, root+"/notes/new/file.md", false); err != nil {
			t.Fatal(err)
		}
		if got := s.must(t, "cat "+root+"/notes/new/file.md"); got != "" {
			t.Fatalf("a new file holds %q", got)
		}
	})

	// The save precondition: the token a read answers is the content's, a
	// write in the guest moves it, a save naming the old one is refused and
	// leaves the guest's bytes, and the current one saves.
	t.Run("save precondition", func(t *testing.T) {
		const root = "/work/token"
		const at = root + "/notes.md"
		s.must(t, "set -e; mkdir -p "+root+"; printf aaaa > "+at+"; touch -t 202311142213.20 "+at)
		first, err := backend.Token(s.ctx, root, at)
		if err != nil || first != files.ContentToken([]byte("aaaa")) {
			t.Fatalf("the first token = %q: %v", first, err)
		}
		// The agent rewrites it with the same size and time: only the content
		// says it changed.
		before := s.must(t, "stat -c '%s %Y' "+at)
		s.must(t, "printf bbbb > "+at+"; touch -t 202311142213.20 "+at)
		if after := s.must(t, "stat -c '%s %Y' "+at); after != before {
			t.Fatalf("the fixture changed metadata: %q -> %q", before, after)
		}
		current, err := backend.Token(s.ctx, root, at)
		if err != nil || current != files.ContentToken([]byte("bbbb")) {
			t.Fatalf("the rewritten token = %q: %v", current, err)
		}
		var refusal *files.StaleFile
		if _, err := backend.Write(s.ctx, root, at, strings.NewReader("cccc"), false, first); !errors.As(err, &refusal) || refusal.Current != current {
			t.Fatalf("a stale save = %v, want a refusal naming %q", err, current)
		}
		if got := s.must(t, "cat "+at); got != "bbbb" {
			t.Fatalf("the refused save left %q", got)
		}
		written, err := backend.Write(s.ctx, root, at, strings.NewReader("aaaa"), false, current)
		if err != nil || written != first {
			t.Fatalf("the A-B-A write token = %q, want %q: %v", written, first, err)
		}
		if _, err := backend.Write(s.ctx, root, root+"/never.md", strings.NewReader("x"), false, first); !errors.Is(err, files.ErrStale) {
			t.Fatalf("a save onto a missing file = %v, want ErrStale", err)
		}
		s.must(t, fmt.Sprintf("truncate -s %d %s", files.MaxTransfer+1, at))
		if _, err := backend.Token(s.ctx, root, at); !errors.Is(err, files.ErrTooLarge) {
			t.Fatalf("the token of an oversized file: %v", err)
		}
	})

	// A save onto a symlink is refused with its target named; without a
	// precondition it is an upload, which replaces the link.
	t.Run("save onto a symlink", func(t *testing.T) {
		const root = "/work/symlink"
		s.must(t, "set -e; mkdir -p "+root+"; printf 'the target\\n' > "+root+"/target.txt; ln -s "+root+"/target.txt "+root+"/link.txt")
		etag, err := backend.Token(s.ctx, root, root+"/link.txt")
		if err != nil {
			t.Fatal(err)
		}
		_, refusal := backend.Write(s.ctx, root, root+"/link.txt", strings.NewReader("the operator's edit\n"), false, etag)
		if !errors.Is(refusal, files.ErrNotAFile) || !strings.Contains(refusal.Error(), root+"/target.txt") {
			t.Fatalf("a save onto a symlink = %v, want ErrNotAFile naming its target", refusal)
		}
		if got := s.must(t, "cat "+root+"/target.txt; readlink "+root+"/link.txt"); !strings.Contains(got, "the target") || !strings.Contains(got, root+"/target.txt") {
			t.Fatalf("the target or the link changed: %q", got)
		}
		if _, err := backend.Write(s.ctx, root, root+"/link.txt", strings.NewReader("uploaded\n"), true, ""); err != nil {
			t.Fatalf("an upload onto the symlink: %v", err)
		}
		if _, exit := s.sh(t, "test -L "+root+"/link.txt"); exit == 0 {
			t.Fatal("the upload left a symlink")
		}
	})
}

// entryNames flattens a listing for a readable failure.
func entryNames(list protocol.FileList) string {
	names := make([]string, len(list.Entries))
	for i, entry := range list.Entries {
		names[i] = entry.Name
	}
	return "[" + strings.Join(names, " ") + "]"
}

// shellQuote is one word to a POSIX shell.
func shellQuote(word string) string {
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}
