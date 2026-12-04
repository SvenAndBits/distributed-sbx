package files_test

import (
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The porcelain v2 records below are `git --no-optional-locks status
// --porcelain=v2 -z --ignored=matching --untracked-files=normal -- .` output,
// recorded off real repositories and NUL joined here — one record per line,
// exactly as git framed them.
func recorded(records ...string) string {
	return strings.Join(records, "\x00") + "\x00"
}

// One directory's worth of every record kind at the top of a work tree: a
// file staged as new, one added with intent, a modified one, an untracked
// file inside a tracked subdirectory, an untracked file beside it, an
// untracked directory git collapsed, an ignored file and an ignored directory
// git collapsed.
func TestParseGitStatusReadsEveryRecordKind(t *testing.T) {
	out := recorded(
		"1 A. N... 000000 100644 100644 0000000000000000000000000000000000000000 3e757656cf36eca53338e520d134963a44f793f8 added.go",
		"1 .A N... 000000 000000 100644 0000000000000000000000000000000000000000 0000000000000000000000000000000000000000 intent.go",
		"1 .M N... 100644 100644 100644 b68fde2a051d9af2fe3ff4c96c0898e5a3212e4d b68fde2a051d9af2fe3ff4c96c0898e5a3212e4d kept.go",
		"? sub/changed.txt",
		"? untracked.txt",
		"? vendor/",
		"! build.log",
		"! dist/",
	)

	git := files.ParseGitStatus("", out)

	assertOf(t, git, "added.go", protocol.FileAdded, false)
	// `git add -N` puts the A in the other column, and means the same thing
	// to somebody looking at a file tree.
	assertOf(t, git, "intent.go", protocol.FileAdded, false)
	assertOf(t, git, "kept.go", protocol.FileModified, false)
	// The untracked file two components down rolls onto its directory.
	assertOf(t, git, "sub", protocol.FileUntracked, false)
	assertOf(t, git, "untracked.txt", protocol.FileUntracked, false)
	// A collapsed untracked directory keeps its name past the trailing slash.
	assertOf(t, git, "vendor", protocol.FileUntracked, false)
	assertOf(t, git, "build.log", "", true)
	// And so does a collapsed ignored one.
	assertOf(t, git, "dist", "", true)
	// Anything git said nothing about is clean.
	assertOf(t, git, ".gitignore", "", false)
}

// A rename is two NUL-terminated paths in one record's place: the new path,
// then the old one. Both are consumed, or the framing slips and the old path
// is read as a record of its own.
func TestParseGitStatusConsumesBothHalvesOfARename(t *testing.T) {
	out := recorded(
		"2 R. N... 100644 100644 100644 78981922613b2afb6025042ff6bd878ac1994e85 78981922613b2afb6025042ff6bd878ac1994e85 R100 new.txt",
		"old.txt",
		"1 .M N... 100644 100644 100644 b68025345d5301abad4d9ec9166f455243a0d746 b68025345d5301abad4d9ec9166f455243a0d746 sub/with space 'q'.txt",
		"u UU N... 100644 100644 100644 100644 5626abf0f72e58d7a153368ba57db4c673c0e171 2bdf67abb163a4ffb2d7f3f0880c9fe5068ce782 f719efd430d52bcfc8566a43b2eb655688d38871 conf.txt",
	)

	git := files.ParseGitStatus("", out)

	assertOf(t, git, "new.txt", protocol.FileModified, false)
	// The record behind the rename is its old path, not a path of its own:
	// reading it as one would leave a stray untracked or modified row.
	assertOf(t, git, "old.txt", "", false)
	assertOf(t, git, "sub", protocol.FileModified, false)
	assertOf(t, git, "conf.txt", protocol.FileConflicted, false)
}

// git spells its paths from the top of the work tree whichever directory it
// ran in, so a listing below the top strips its own prefix — and a name with
// a space in it survives that, the record being one NUL-framed field.
func TestParseGitStatusStripsTheDirectoryPrefix(t *testing.T) {
	out := recorded(
		"1 .M N... 100644 100644 100644 b68025345d5301abad4d9ec9166f455243a0d746 b68025345d5301abad4d9ec9166f455243a0d746 sub/with space 'q'.txt",
		"? sub/deeper/note.txt",
	)

	git := files.ParseGitStatus("sub/", out)

	assertOf(t, git, "with space 'q'.txt", protocol.FileModified, false)
	assertOf(t, git, "deeper", protocol.FileUntracked, false)
	// The prefixed spelling is not an entry of this directory.
	assertOf(t, git, "sub", "", false)
}

// Listing inside a directory git ignores: the one record is the directory
// itself, and everything the listing carries inherits it.
func TestParseGitStatusReadsAWhollyIgnoredDirectory(t *testing.T) {
	git := files.ParseGitStatus("dist/", recorded("! dist/"))

	assertOf(t, git, "bundle.js", "", true)
	assertOf(t, git, "assets", "", true)
}

// Listing inside a directory git has never seen: --untracked-files=normal
// collapses it, so the one record that comes back is the directory itself and
// every row in the listing is untracked — however deep the listing is, since
// git spells the collapsed record with the listed directory's own prefix.
func TestParseGitStatusReadsAWhollyUntrackedDirectory(t *testing.T) {
	assertOf(t, files.ParseGitStatus("vendor/", recorded("? vendor/")),
		"anything.txt", protocol.FileUntracked, false)
	assertOf(t, files.ParseGitStatus("vendor/deep/", recorded("? vendor/deep/")),
		"deeper", protocol.FileUntracked, false)
}

// A directory holding several changes carries the strongest of them, and
// conflicted is the strongest there is.
func TestParseGitStatusRollsUpTheStrongestStatus(t *testing.T) {
	out := recorded(
		"? sub/new.txt",
		"1 .M N... 100644 100644 100644 b68fde2a051d9af2fe3ff4c96c0898e5a3212e4d b68fde2a051d9af2fe3ff4c96c0898e5a3212e4d sub/kept.go",
		"u UU N... 100644 100644 100644 100644 5626abf0f72e58d7a153368ba57db4c673c0e171 2bdf67abb163a4ffb2d7f3f0880c9fe5068ce782 f719efd430d52bcfc8566a43b2eb655688d38871 sub/conf.txt",
	)

	assertOf(t, files.ParseGitStatus("", out), "sub", protocol.FileConflicted, false)

	// And without the conflict, the change outranks the untracked file.
	assertOf(t, files.ParseGitStatus("", recorded(
		"? sub/new.txt",
		"1 .M N... 100644 100644 100644 b68fde2a051d9af2fe3ff4c96c0898e5a3212e4d b68fde2a051d9af2fe3ff4c96c0898e5a3212e4d sub/kept.go",
	)), "sub", protocol.FileModified, false)
}

// Nothing to say is an answer: the empty output a clean directory gets back
// decorates nothing, and neither does the zero value the failure paths use.
func TestParseGitStatusOfNothingDecoratesNothing(t *testing.T) {
	assertOf(t, files.ParseGitStatus("", ""), "kept.go", "", false)
	assertOf(t, files.GitStatus{}, "kept.go", "", false)
}

// assertOf checks one entry's answer out of a parsed status.
func assertOf(t *testing.T, git files.GitStatus, name string,
	status protocol.FileStatus, ignored bool,
) {
	t.Helper()

	gotStatus, gotIgnored := git.Of(name)
	if gotStatus != status || gotIgnored != ignored {
		t.Errorf("Of(%q) = %q, ignored %v; want %q, ignored %v",
			name, gotStatus, gotIgnored, status, ignored)
	}
}
