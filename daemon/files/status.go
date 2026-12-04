package files

import (
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// GitStatusArgs is the one git invocation a listing makes; the guest file
// backend runs it through a shell inside the VM.
//
// Why each piece is there:
//
//   - `--no-optional-locks` so browsing never takes `index.lock`; a listing
//     must not make an agent's `git add` fail two directories away.
//   - `--porcelain=v2 -z` for the stable record format, NUL framed, so a name
//     with a space or a newline in it is one field.
//   - `--ignored=matching` to hear about ignored entries while an ignored
//     directory stays one record rather than every file under `node_modules`.
//   - `--untracked-files=normal`, which collapses an untracked directory into
//     one record — `? vendor/`. Nothing is lost at any depth: the folder row
//     takes its status from that record, and a listing inside the folder gets
//     the same record back with its own prefix, which ParseGitStatus reads as
//     the answer for the whole listing. `all` would name every file under it
//     instead, which for a 40,000-file untracked tree is a megabyte of paths
//     per listing — and on a sandboxed topic that megabyte crosses the guest
//     exec channel.
//   - `-- .` to hold the whole run to the directory being listed. The paths
//     git answers with are still relative to the top of the work tree, which
//     is what the prefix handed to ParseGitStatus strips.
func GitStatusArgs() []string {
	return []string{
		"--no-optional-locks", "status", "--porcelain=v2", "-z",
		"--ignored=matching", "--untracked-files=normal", "--", ".",
	}
}

// GitStatus is what git said about one directory: a status and an ignore flag
// per entry name, plus what it said about the directory itself when it
// collapsed the whole thing into one record.
//
// The zero value is the answer for a directory in no repository, and the
// answer whenever git could not be asked: every entry clean and unignored.
type GitStatus struct {
	// whole is the record git gave for the listed directory itself, which is
	// how both collapsing modes report one: `! dist/` from --ignored=matching
	// for an ignored directory, and `? vendor/` from --untracked-files=normal
	// for an untracked one. Everything in the listing inherits it.
	whole entryStatus

	entries map[string]entryStatus
}

// entryStatus is one row's worth: what git says changed, and whether git
// ignores it. The two are separate because they answer different questions —
// an ignored entry has no status, and a modified one is not ignored.
type entryStatus struct {
	status  protocol.FileStatus
	ignored bool
}

// Of answers one entry of the listed directory by name.
func (g GitStatus) Of(name string) (protocol.FileStatus, bool) {
	one := g.entries[name]
	if one.status == "" {
		one.status = g.whole.status
	}

	return one.status, one.ignored || g.whole.ignored
}

// statusRank orders the statuses for the roll-up onto a directory row: a
// directory whose subtree holds a conflict says conflicted, whatever else is
// in there. Below that, a real change outranks a file git has never seen.
var statusRank = map[protocol.FileStatus]int{
	"":                      0,
	protocol.FileUntracked:  1,
	protocol.FileAdded:      2,
	protocol.FileModified:   3,
	protocol.FileConflicted: 4,
}

// ParseGitStatus reads porcelain v2 output into per-entry answers for one
// directory. prefix is that directory's path relative to the top of the work
// tree, with a trailing slash, or empty for the top itself — git's paths are
// always spelled from the top, whichever directory the command ran in.
//
// Records are NUL framed. Five kinds appear:
//
//	1 <XY> …8 fields… <path>            an ordinary change
//	2 <XY> …9 fields… <path>\0<orig>    a rename or copy: two paths, both consumed
//	u <XY> …10 fields… <path>           an unmerged path
//	? <path>                            untracked
//	! <path>                            ignored
//
// A path deeper than the listed directory rolls its status up onto the entry
// its first component names, strongest status winning, so a change buried in
// a subtree shows on the folder. Ignoring never rolls up: a directory holding
// an ignored file is not itself ignored, so only a record naming the entry
// exactly — with or without the trailing slash a collapsed directory carries
// — sets that flag.
//
// A record whose path is the listed directory itself is git collapsing the
// whole thing: `! dist/` when it is ignored, `? vendor/` when it is
// untracked. That one record is the answer for every row in the listing.
func ParseGitStatus(prefix, out string) GitStatus {
	g := GitStatus{entries: map[string]entryStatus{}}

	records := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	for i := 0; i < len(records); i++ {
		record := records[i]
		if len(record) < 2 {
			continue
		}

		var path string
		var status protocol.FileStatus
		var ignored bool

		switch record[:2] {
		case "1 ":
			path, status = lastField(record, 8), ordinaryStatus(field(record, 1))
		case "2 ":
			// The rename's new path, then its old one in the record behind
			// it; consuming both is what keeps the framing aligned. The old
			// path is not a row — it is gone from the directory — and the new
			// one reads as modified, which is what a rename is to someone
			// looking at a file tree.
			path, status = lastField(record, 9), protocol.FileModified
			i++
		case "u ":
			path, status = lastField(record, 10), protocol.FileConflicted
		case "? ":
			path, status = record[2:], protocol.FileUntracked
		case "! ":
			path, ignored = record[2:], true
		default:
			continue
		}

		rel, ok := strings.CutPrefix(path, prefix)
		if !ok {
			continue
		}
		if rel == "" {
			// git collapsed the listed directory itself into one record.
			g.whole = strongest(g.whole, entryStatus{status: status, ignored: ignored})

			continue
		}

		name, deeper, hasSlash := strings.Cut(rel, "/")
		exact := !hasSlash || deeper == ""
		g.entries[name] = strongest(g.entries[name], entryStatus{
			status:  status,
			ignored: ignored && exact,
		})
	}

	return g
}

// strongest folds one record into what is already known about an entry: the
// higher-ranked status wins, and ignored is sticky.
func strongest(have, one entryStatus) entryStatus {
	if statusRank[one.status] > statusRank[have.status] {
		have.status = one.status
	}
	have.ignored = have.ignored || one.ignored

	return have
}

// ordinaryStatus maps a `1 ` record's XY — the index column and the work tree
// column — onto what the browser shows. A file added to the index and not
// otherwise touched is added; everything else git bothered to report is a
// change, staged or not, and the two are deliberately collapsed: the browser
// observes git, it does not stage.
func ordinaryStatus(xy string) protocol.FileStatus {
	// An `A` in either column: staged as new in the index, or `git add -N`'s
	// intent to add, which git spells `.A` — a file that is about to be part
	// of the repository and has never been in a commit, whichever column
	// says so.
	if len(xy) == 2 && (xy[0] == 'A' || xy[1] == 'A') {
		return protocol.FileAdded
	}

	return protocol.FileModified
}

// field is one space-separated field of a record, counting from zero.
func field(record string, n int) string {
	parts := strings.SplitN(record, " ", n+2)
	if len(parts) <= n {
		return ""
	}

	return parts[n]
}

// lastField is everything after the first n spaces of a record — the path,
// which is last and may hold spaces of its own.
func lastField(record string, n int) string {
	parts := strings.SplitN(record, " ", n+1)
	if len(parts) <= n {
		return ""
	}

	return parts[n]
}
