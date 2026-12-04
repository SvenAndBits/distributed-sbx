//go:build sandboxvm

package vm

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Files is the hub's file browser aimed at one topic's VM, answered from the
// guest's filesystem through the SDK's FS surface. It implements
// node.GuestFiles.
//
// The confinement here is lexical — Clean and a component-wise prefix check —
// and does not resolve symlinks first. That is deliberate, not a gap:
// the VM is the boundary, everything reachable through these calls is guest
// content, and what /mnt/host shows is a mount the operator's config declared
// on purpose. A guest symlink pointing outside the root therefore escapes
// nothing that is not already the guest's to show; what this check enforces
// is the UI contract — a browser rooted somewhere stays under that root — not
// a security boundary.
type Files struct {
	sb *microsandbox.Sandbox

	// The guest's home directory, resolved once per value on the first
	// relative path. Relative roots exist because the node knows where a
	// topic's clone lands only relative to the guest home — the same
	// derivation the guest spawns use — and cannot spell that home itself.
	homeOnce sync.Once
	home     string
	homeErr  error
}

// NewFiles is the file browser over one running sandbox.
func NewFiles(sb *microsandbox.Sandbox) *Files {
	return &Files{sb: sb}
}

// WriteClipboardImage runs as the configured image user, just like the harness.
// The shell stages the bytes at 0600 and publishes a unique name only after
// the binary stream ended with exactly the requested bytes.
func (f *Files) WriteClipboardImage(ctx context.Context, ext string, content []byte) (string, error) {
	at := "/tmp/distributed-paste-" + strings.ToLower(rand.Text()) + ext
	const script = `
		set -eu
		umask 077
		tmp=$(mktemp /tmp/.distributed-paste-XXXXXXXX)
		trap 'rm -f -- "$tmp"' EXIT
		trap 'exit 1' HUP INT TERM
		cat > "$tmp"
		test "$(wc -c < "$tmp")" -eq "$2"
		ln -T -- "$tmp" "$1"
	`
	const sendBudget = 20 * time.Second
	ctx, cancel := context.WithTimeout(ctx, sendBudget)
	defer cancel()
	// Stop sending before the command's deadline so EOF can trigger cleanup.
	handle, err := f.sb.ExecStream(ctx, "/bin/sh", []string{"-c", script, "clipboard-image", at, strconv.Itoa(len(content))},
		microsandbox.WithExecStdinPipe(), microsandbox.WithExecTimeout(sendBudget+guestStatBudget))
	if err != nil {
		return "", fmt.Errorf("start guest clipboard write: %w", err)
	}
	defer func() { _ = handle.Close() }()
	sink := handle.TakeStdin()
	if sink == nil {
		// No input stream means we cannot send a complete clipboard upload.
		return "", errors.New("guest clipboard write did not expose binary stdin")
	}
	// The SDK base64-frames individual writes; keep individual frames small.
	const chunkSize = 32 << 10
	var sendErr error
	for chunk := range slices.Chunk(content, chunkSize) {
		if _, sendErr = sink.WriteCtx(ctx, chunk); sendErr != nil {
			break
		}
	}
	sendErr = errors.Join(sendErr, sink.Close())
	// Let an interrupted transfer reach EOF and finish the guest's cleanup.
	finish, done := context.WithTimeout(context.WithoutCancel(ctx), guestStatBudget)
	defer done()
	out, err := handle.Collect(finish)
	if err := errors.Join(sendErr, err); err != nil {
		return "", fmt.Errorf("write guest clipboard image: %w", err)
	}
	if !out.Success() {
		return "", fmt.Errorf("write guest clipboard image: exit %d: %s", out.ExitCode(), strings.TrimSpace(out.Stderr()))
	}
	return at, nil
}

// gitStatusBudget is how long the in-guest git gets to answer one listing's
// worth of status, wide because every call here crosses into a VM.
const gitStatusBudget = 10 * time.Second

// guestStatBudget is how long the in-guest stat gets to answer one listing's
// worth of modification times — gitStatusBudget's sibling, wide for the same
// reason: every call here crosses into a VM.
const guestStatBudget = 10 * time.Second

// guestHeadBudget is how long the in-guest git gets to answer one file's
// committed content — the same 10 seconds its siblings get, and for the same
// reason: every call here crosses into a VM.
const guestHeadBudget = 10 * time.Second

// List answers one directory, sorted by name, capped at files.MaxEntries with
// the truncation said rather than hidden. Each entry carries its git status
// and whether git ignores it. A path that is not a directory is
// files.ErrNotADir, and a missing one files.ErrNotFound.
//
// ModTime comes from one shell run inside the guest, beside the git status
// run: the SDK's listing carries no time and its per-entry Stat would cost
// a guest round trip each. An entry the guest did not answer for carries the
// zero time.
func (f *Files) List(ctx context.Context, root, p string) (protocol.FileList, error) {
	dir, _, err := f.resolve(ctx, root, p)
	if err != nil {
		return protocol.FileList{}, err
	}

	fs := f.sb.FS()
	st, err := f.stat(ctx, dir, p)
	if err != nil {
		return protocol.FileList{}, err
	}
	if !st.IsDir {
		return protocol.FileList{}, fmt.Errorf("list %q: %w", p, files.ErrNotADir)
	}

	raw, err := fs.List(ctx, dir)
	if err != nil {
		return protocol.FileList{}, fmt.Errorf("list %q in the guest: %w", p, err)
	}
	slices.SortFunc(raw, func(a, b microsandbox.FsEntry) int {
		return strings.Compare(path.Base(a.Path), path.Base(b.Path))
	})

	list := protocol.FileList{Entries: []protocol.FileEntry{}}
	if len(raw) > files.MaxEntries {
		raw, list.Truncated = raw[:files.MaxEntries], true
	}

	for _, entry := range raw {
		one := protocol.FileEntry{
			Name:    path.Base(entry.Path),
			Dir:     entry.Kind == microsandbox.FsEntryKindDirectory,
			Size:    entry.Size,
			Symlink: entry.Kind == microsandbox.FsEntryKindSymlink,
		}
		if one.Symlink {
			// Dir is answered about the target so a linked directory can be
			// expanded; a broken link has no target and is not a directory.
			if target, err := fs.Stat(ctx, path.Join(dir, one.Name)); err == nil {
				one.Dir = target.IsDir
			}
		}

		list.Entries = append(list.Entries, one)
	}

	names := make([]string, len(list.Entries))
	for i, one := range list.Entries {
		names[i] = one.Name
	}
	// Two guest runs, serially, each with its own budget, rather than one:
	// they answer to different rules. git not answering is the image contract
	// broken and fails the listing; stat not answering costs the dates and
	// nothing else. One exec would hand back one exit code for both, and the
	// listing could no longer tell which half was silent.
	git, err := f.gitStatus(ctx, dir)
	if err != nil {
		return protocol.FileList{}, err
	}
	modified := f.modTimes(ctx, dir, names)
	for i := range list.Entries {
		list.Entries[i].Status, list.Entries[i].Ignored = git.Of(list.Entries[i].Name)
		list.Entries[i].ModTime = modified[list.Entries[i].Name]
	}

	return list, nil
}

// modTimes answers the modification time of each of a guest directory's
// entries, by one shell run inside the VM beside the git status run —
// modTimesArgs builds it and parseModTimes reads it back, both pure and
// unit-tested.
//
// Two bounds are worth naming. The run spawns one stat per entry, so a
// listing costs up to files.MaxEntries processes inside a guest that is
// already running — in one exec, not one exec each. And the budget is the
// whole run's: a guest slow enough to spend it loses every date in the
// listing, not the tail of it.
//
// Unlike gitStatus this never fails the listing. What that defends is a
// guest image with no stat at all — the image contract promises git, not
// coreutils or BusyBox — and a guest that has stalled. Either way the listing
// arrives without dates rather than not at all.
func (f *Files) modTimes(ctx context.Context, dir string, names []string) map[string]time.Time {
	if len(names) == 0 {
		return nil
	}

	out, err := f.sb.Exec(ctx, "/bin/sh", modTimesArgs(dir, names),
		microsandbox.WithExecTimeout(guestStatBudget))
	if err != nil {
		slog.Debug("the guest stat failed, listing without modification times",
			"dir", dir, "err", err)

		return nil
	}
	if !out.Success() {
		slog.Debug("the guest stat exited non-zero, listing may lack modification times",
			"dir", dir, "exit", out.ExitCode(), "stderr", strings.TrimSpace(out.Stderr()))
	}

	return parseModTimes(out.Stdout())
}

// Open opens a guest file for reading and answers its size; the caller closes
// it. A directory or other non-regular file is files.ErrNotAFile, a missing
// path files.ErrNotFound, and a file past files.MaxTransfer is
// files.ErrTooLarge with its size named, rather than fed into a transfer that
// would be cut off mid-body.
func (f *Files) Open(ctx context.Context, root, p string) (io.ReadCloser, int64, error) {
	at, _, err := f.resolve(ctx, root, p)
	if err != nil {
		return nil, 0, err
	}

	st, err := f.stat(ctx, at, p)
	if err != nil {
		return nil, 0, err
	}
	if st.IsDir {
		return nil, 0, fmt.Errorf("read %q: %w", p, files.ErrNotAFile)
	}
	if st.Size > files.MaxTransfer {
		return nil, 0, fmt.Errorf("%q is %d bytes, %w of %d",
			p, st.Size, files.ErrTooLarge, files.MaxTransfer)
	}

	stream, err := f.sb.FS().ReadStream(ctx, at)
	if err != nil {
		return nil, 0, fmt.Errorf("open %q in the guest: %w", p, err)
	}

	return &guestReader{ctx: ctx, stream: stream}, st.Size, nil
}

// Token hashes a bounded SDK byte read with files.ContentToken's SHA-256
// validator.
// No guest checksum executable or timestamp precision is required.
func (f *Files) Token(ctx context.Context, root, p string) (string, error) {
	r, _, err := f.Open(ctx, root, p)
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close() }()

	content, err := files.ReadContent(r)
	if err != nil {
		return "", fmt.Errorf("read %q in the guest: %w", p, err)
	}
	return files.ContentToken(content), nil
}

// readlink is the text a guest symlink holds, for the refusal that names what
// it points at. One more guest exec, on the one path that is about to be
// refused anyway: the SDK has no readlink, and its Stat follows the link
// rather than describing it.
//
// The bare text, not `readlink -f`: the caller resolves one level against the
// link's own directory (files.LinkTarget) and stops there, where -f would
// walk the whole chain and answer a path the operator never wrote. What is
// wanted is the place to save instead, which is the link's own target.
func (f *Files) readlink(ctx context.Context, at string) (string, error) {
	out, err := f.sb.Shell(ctx, "readlink -- "+shellQuote(at),
		microsandbox.WithExecTimeout(guestStatBudget))
	if err != nil {
		return "", fmt.Errorf("readlink %q in the guest: %w", at, err)
	}
	if !out.Success() {
		return "", fmt.Errorf("readlink %q in the guest exited %d: %s",
			at, out.ExitCode(), strings.TrimSpace(out.Stderr()))
	}

	return strings.TrimSuffix(out.Stdout(), "\n"), nil
}

// Head answers a guest file's content as it is committed at HEAD, and its
// size; the caller closes it. One shell run inside the VM answers it
// (headCommand builds it and parseHead reads it back, both pure and
// unit-tested).
//
// The path is confined to root like every other operation here, and then read
// out of the work tree the guest says it is in rather than out of root: a
// browser rooted in a subdirectory of the clone still asks git about the
// whole repository, because that is where the committed bytes are.
//
// Every way there is nothing committed to answer with is files.ErrNotFound
// with a sentence naming which. A directory in no repository is one of those
// rather than the error ignoredNames makes of it: the guest is browsable past
// its clone, and /tmp is not a repository.
func (f *Files) Head(ctx context.Context, root, p string) (io.ReadCloser, int64, error) {
	at, _, err := f.resolve(ctx, root, p)
	if err != nil {
		return nil, 0, err
	}

	// The same stat Open makes, and for the same reason: a directory has no
	// bytes to serve on either face, and a symlink is asked about through its
	// target so that both faces of a tab describe one file. It is also the
	// 404 for a path that is not there at all, which the shell below would
	// otherwise report as a repository having nothing committed under a name
	// nothing is at.
	st, err := f.stat(ctx, at, p)
	if err != nil {
		return nil, 0, err
	}
	if st.IsDir {
		return nil, 0, fmt.Errorf("read %q at HEAD: %w", p, files.ErrNotAFile)
	}

	out, err := f.sb.Shell(ctx, headCommand(path.Dir(at), path.Base(at), files.MaxTransfer),
		microsandbox.WithExecTimeout(guestHeadBudget))
	if err != nil {
		return nil, 0, fmt.Errorf("read %q at HEAD in the guest: %w", p, err)
	}

	content, err := headAnswer(out.ExitCode(), p, out.Stdout(), out.Stderr())
	if err != nil {
		return nil, 0, err
	}

	return io.NopCloser(bytes.NewReader(content)), int64(len(content)), nil
}

// Write lands body at path in the guest whole or not at all: the bytes go to
// a temporary name beside the destination and are renamed into place.
// Without overwrite, a file already there is files.ErrExists, and the parent
// has to exist already. A body past files.MaxTransfer is files.ErrTooLarge.
//
// etag, when it is not empty, is the version the caller means to replace; it
// stands in for overwrite rather than adding to it — a request carrying both
// gets the precondition — and anything else at the path — another token, or
// nothing — is files.ErrStale through files.Stale, naming what is there now.
// A path that is a symlink is refused outright when etag is not empty,
// files.Symlink's rule, and behaves as it always has without one.
//
// Between the check and the rename there is a window, wide because every step
// crosses into a VM. It is still the seconds around a save rather than the
// minutes between the read and it, which is what the token is for.
//
// The returned validator hashes the uploaded bytes while streaming them to
// the guest. It never names a competing writer's bytes at the destination.
func (f *Files) Write(
	ctx context.Context, root, p string, body io.Reader, overwrite bool, etag string,
) (string, error) {
	at, _, err := f.resolve(ctx, root, p)
	if err != nil {
		return "", err
	}

	fs := f.sb.FS()
	// The parent has to exist already: an upload lands
	// on a folder the UI is showing, and inventing missing directories would
	// turn a typo into a tree. Asked first so entryIfExists below has a parent
	// to read.
	switch parent, err := f.statIfExists(ctx, path.Dir(at)); {
	case err != nil:
		return "", fmt.Errorf("write %q: %w", p, err)
	case parent == nil:
		return "", fmt.Errorf("write %q: parent directory %w", p, files.ErrNotFound)
	case !parent.IsDir:
		return "", fmt.Errorf("write %q: %w", p, files.ErrNotADir)
	}

	switch entry, err := f.entryIfExists(ctx, at); {
	case err != nil:
		return "", fmt.Errorf("write %q: %w", p, err)
	case entry != nil && entry.Kind == microsandbox.FsEntryKindDirectory:
		return "", fmt.Errorf("write %q: %w", p, files.ErrNotAFile)
	case entry != nil && etag != "" && entry.Kind == microsandbox.FsEntryKindSymlink:
		text, err := f.readlink(ctx, at)
		if err != nil {
			return "", err
		}

		return "", files.Symlink(p, files.LinkTarget(at, text))
	case entry != nil && etag == "" && !overwrite:
		return "", fmt.Errorf("%q: %w", p, files.ErrExists)
	}

	if etag != "" {
		// A path with nothing at it is a stale precondition and not a 404:
		// the caller named a version of a file that is gone, which is the
		// same answer as naming the wrong one.
		current, err := f.Token(ctx, root, p)
		switch {
		case errors.Is(err, files.ErrNotFound):
			return "", files.Stale(p, "")
		case err != nil:
			return "", err
		case current != etag:
			return "", files.Stale(p, current)
		}
	}

	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return "", fmt.Errorf("write %q: %w", p, err)
	}
	tmp := path.Join(path.Dir(at), ".upload-"+hex.EncodeToString(suffix))

	stream, err := fs.WriteStream(ctx, tmp)
	if err != nil {
		return "", fmt.Errorf("write %q in the guest: %w", p, err)
	}

	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(stream, hash), io.LimitReader(body, files.MaxTransfer+1))
	if closeErr := stream.Close(ctx); err == nil {
		err = closeErr
	}
	if err == nil && n > files.MaxTransfer {
		err = fmt.Errorf("%q: %w of %d bytes", p, files.ErrTooLarge, files.MaxTransfer)
	}
	if err != nil {
		// Best effort: the failure to report
		// is the write's, not the cleanup's.
		_ = fs.Remove(ctx, tmp)

		return "", fmt.Errorf("write %q: %w", p, err)
	}

	if err := fs.Rename(ctx, tmp, at); err != nil {
		_ = fs.Remove(ctx, tmp)

		return "", fmt.Errorf("write %q in the guest: %w", p, err)
	}

	return fmt.Sprintf("sha256-%x", hash.Sum(nil)), nil
}

// Delete removes a guest file, an empty directory, or — with recursive — a
// tree. A directory with contents is files.ErrNotEmpty without recursive, and
// a missing path files.ErrNotFound.
//
// A symlink is removed as itself and never followed: the
// path is read out of its parent's listing, so a link is a link — one whose
// target is gone is still there to delete, and one pointing at a directory
// takes the link rather than the directory.
func (f *Files) Delete(ctx context.Context, root, p string, recursive bool) error {
	at, rootAt, err := f.resolve(ctx, root, p)
	if err != nil {
		return err
	}
	if at == rootAt {
		// Deleting the very directory the browser is rooted in is a misclick
		// by construction — the UI never shows the root as a row.
		return fmt.Errorf("delete %q: the root itself %w", p, files.ErrEscapes)
	}

	fs := f.sb.FS()
	entry, err := f.lstat(ctx, at, p)
	if err != nil {
		return err
	}

	if entry.Kind != microsandbox.FsEntryKindDirectory {
		if err := fs.Remove(ctx, at); err != nil {
			return fmt.Errorf("delete %q in the guest: %w", p, err)
		}

		return nil
	}

	if !recursive {
		entries, err := fs.List(ctx, at)
		if err != nil {
			return fmt.Errorf("delete %q in the guest: %w", p, err)
		}
		if len(entries) > 0 {
			return fmt.Errorf("delete %q: %w", p, files.ErrNotEmpty)
		}
	}

	if err := fs.RemoveDir(ctx, at); err != nil {
		return fmt.Errorf("delete %q in the guest: %w", p, err)
	}

	return nil
}

// Move renames or relocates a guest path, both ends confined to root. The
// SDK's Rename replaces silently, exactly as os.Rename does, so the
// destination is checked here first and without overwrite an occupied one is
// files.ErrExists.
//
// overwrite replaces a file and only a file: a directory already at to is
// files.ErrExists whatever overwrite says, empty or not, and a directory moved
// onto an existing file is files.ErrNotADir rather than the raw errno the
// SDK's rename would surface.
//
// The root itself does not move, and nothing moves into its own descendant.
func (f *Files) Move(ctx context.Context, root, p, to string, overwrite bool) error {
	at, rootAt, err := f.resolve(ctx, root, p)
	if err != nil {
		return err
	}
	dest, _, err := f.resolve(ctx, root, to)
	if err != nil {
		return err
	}

	if at == rootAt {
		return fmt.Errorf("move %q: the root itself %w", p, files.ErrEscapes)
	}
	if dest == rootAt {
		return fmt.Errorf("move onto %q: the root itself %w", to, files.ErrExists)
	}
	if dest != at && strings.HasPrefix(dest, strings.TrimSuffix(at, "/")+"/") {
		return fmt.Errorf("move %q into %q, its own descendant: %w", p, to, files.ErrEscapes)
	}

	source, err := f.lstat(ctx, at, p)
	if err != nil {
		return err
	}

	// The destination's parent has to exist already: a move lands on a
	// folder the UI is showing, and inventing missing directories would turn
	// a typo into a tree. The resolver is lexical and has to ask, and asks
	// first so entryIfExists below has a parent to read.
	switch parent, err := f.statIfExists(ctx, path.Dir(dest)); {
	case err != nil:
		return fmt.Errorf("move onto %q: %w", to, err)
	case parent == nil:
		return fmt.Errorf("move onto %q: parent directory %w", to, files.ErrNotFound)
	case !parent.IsDir:
		return fmt.Errorf("move onto %q: %w", to, files.ErrNotADir)
	}

	switch entry, err := f.entryIfExists(ctx, dest); {
	case err != nil:
		return fmt.Errorf("move onto %q: %w", to, err)
	case entry != nil && entry.Kind == microsandbox.FsEntryKindDirectory:
		return fmt.Errorf("%q is a directory: %w", to, files.ErrExists)
	case entry != nil && !overwrite:
		return fmt.Errorf("%q: %w", to, files.ErrExists)
	case entry != nil && source.Kind == microsandbox.FsEntryKindDirectory:
		// A directory onto an existing file: the one replacement the checks
		// above let through, and the kind mismatch rename(2) answers with
		// ENOTDIR rather than doing.
		return fmt.Errorf("move %q onto %q: %w", p, to, files.ErrNotADir)
	}

	if err := f.sb.FS().Rename(ctx, at, dest); err != nil {
		return fmt.Errorf("move %q in the guest: %w", p, err)
	}

	return nil
}

// Create claims a new guest file or directory, creating missing parents. A
// path already there is files.ErrExists, and files.CreationRelative refuses
// the root itself and any traversal. The VM is its filesystem boundary;
// resolve applies the same lexical root confinement as the other guest calls.
func (f *Files) Create(ctx context.Context, root, p string, dir bool) error {
	// Validate before resolve cleans away traversal components from the caller.
	if _, err := files.CreationRelative("/"+strings.TrimPrefix(root, "/"), "/"+strings.TrimPrefix(p, "/")); err != nil {
		return err
	}
	at, rootAt, err := f.resolve(ctx, root, p)
	if err != nil {
		return err
	}
	if _, err := f.stat(ctx, rootAt, root); err != nil {
		return err
	}
	out, err := f.sb.Shell(ctx, createCommand(at, dir), microsandbox.WithExecTimeout(guestStatBudget))
	if err != nil {
		return fmt.Errorf("create %q in the guest: %w", p, err)
	}
	return createResult(p, out.ExitCode(), out.Stderr())
}

// gitStatus answers what git says about a guest directory's entries — their
// status and whether git ignores them — by one run of files.GitStatusArgs
// inside the VM. Git not answering is an error rather than an undecorated
// listing. The image
// contract (SBX-06) requires git — the clone that filled this VM used it — so
// a guest without one is a broken guest, not a styling choice.
//
// Outside a git work tree there is nothing to say, which is an answer: git
// exits 128 and the listing carries no decoration.
//
// The command runs in dir and asks for the prefix first, because porcelain
// paths are spelled from the top of the work tree whichever directory git ran
// in, and the node cannot walk the guest's filesystem to find it. Both come back on one stdout, NUL framed: the prefix, then the
// records. The SDK's blocking exec has no stdin, so a shell runs it, with dir
// single-quoted because the shell is otherwise a parser between us and the
// filenames.
func (f *Files) gitStatus(ctx context.Context, dir string) (files.GitStatus, error) {
	// Every argument single-quoted, like the directory: the shell is a parser
	// between us and git, and quoting means files.GitStatusArgs can hold a
	// glob, a space or a `$` one day without this call silently changing what
	// it runs.
	args := files.GitStatusArgs()
	for i, arg := range args {
		args[i] = shellQuote(arg)
	}
	command := "cd " + shellQuote(dir) + ` && printf '%s\0' "$(git rev-parse --show-prefix)" && git ` +
		strings.Join(args, " ")
	out, err := f.sb.Shell(ctx, command, microsandbox.WithExecTimeout(gitStatusBudget))
	if err != nil {
		return files.GitStatus{}, fmt.Errorf("git status in the guest: %w", err)
	}

	switch out.ExitCode() {
	case 0:
		// Fall through to the parse below.
	case 128:
		// git's own fatal exit, which here means the directory is in no
		// repository.
		return files.GitStatus{}, nil
	default:
		// 127 is the shell failing to find git at all — the image contract
		// broken — and anything else is git failing about something real.
		return files.GitStatus{}, fmt.Errorf("git status in the guest exited %d: %s",
			out.ExitCode(), strings.TrimSpace(out.Stderr()))
	}

	prefix, records, found := strings.Cut(out.Stdout(), "\x00")
	if !found {
		return files.GitStatus{}, fmt.Errorf("git status in the guest answered %q, with no prefix in it",
			out.Stdout())
	}

	return files.ParseGitStatus(prefix, records), nil
}

// resolve confines p to root and answers the guest paths to operate on: the
// path and the root, both absolute and cleaned. Relative inputs are resolved
// against the guest home first — see the Files doc for why they exist. The
// check is lexical by design; the type's doc says why that is enough here.
func (f *Files) resolve(ctx context.Context, root, p string) (at, rootAt string, err error) {
	root, err = f.absolute(ctx, root)
	if err != nil {
		return "", "", err
	}
	p, err = f.absolute(ctx, p)
	if err != nil {
		return "", "", err
	}

	// TrimSuffix so a root of "/" confines to "/…" rather than to "//…".
	if p != root && !strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/") {
		return "", "", fmt.Errorf("%q: %w %q", p, files.ErrEscapes, root)
	}

	return p, root, nil
}

// absolute cleans one path and roots a relative one in the guest's home.
func (f *Files) absolute(ctx context.Context, p string) (string, error) {
	p = path.Clean(p)
	if path.IsAbs(p) {
		return p, nil
	}

	home, err := f.guestHome(ctx)
	if err != nil {
		return "", err
	}

	return path.Join(home, p), nil
}

// guestHome is the guest's home directory, asked of the guest itself once per
// Files value: the node cannot know how the image spells it.
func (f *Files) guestHome(ctx context.Context) (string, error) {
	f.homeOnce.Do(func() {
		out, err := f.sb.Shell(ctx, `printf %s "$HOME"`,
			microsandbox.WithExecTimeout(gitStatusBudget))
		if err != nil {
			f.homeErr = fmt.Errorf("resolve the guest home: %w", err)
			return
		}
		home := strings.TrimSpace(out.Stdout())
		if !out.Success() || !path.IsAbs(home) {
			f.homeErr = fmt.Errorf("resolve the guest home: exit %d, got %q",
				out.ExitCode(), home)
			return
		}
		f.home = home
	})

	return f.home, f.homeErr
}

// stat is the guest stat for the operations that require the path to exist:
// files.ErrNotFound when it does not, so the API answers 404 for a stale path.
func (f *Files) stat(ctx context.Context, at, p string) (*microsandbox.FsStat, error) {
	st, err := f.statIfExists(ctx, at)
	if err != nil {
		return nil, fmt.Errorf("stat %q in the guest: %w", p, err)
	}
	if st == nil {
		return nil, fmt.Errorf("%q: %w", p, files.ErrNotFound)
	}

	return st, nil
}

// entryIfExists is the guest's os.Lstat: the entry its own parent directory
// lists under this name, nil when the name is not there. The parent has to
// exist — every caller checks that first, so that a missing one is reported
// as the missing parent it is rather than as an empty destination. It answers the
// question the three operations that replace something ask — is anything
// already at this path — where statIfExists answers what is at the end of it.
//
// The difference is symlinks, and it is not academic. The SDK's Stat, and so
// its Exists, follow them: the guest agent stats with follow_symlink true, a
// tokio::fs::metadata, so a link whose target is gone reads as nothing there
// at all. A move or an upload onto that name would then replace the link
// without the caller's leave, where an lstat sees it and answers ErrExists.
// The agent's directory listing uses symlink_metadata instead and does not
// follow, so the name is looked up there.
func (f *Files) entryIfExists(ctx context.Context, at string) (*microsandbox.FsEntry, error) {
	entries, err := f.sb.FS().List(ctx, path.Dir(at))
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		if path.Base(entry.Path) == path.Base(at) {
			return &entry, nil
		}
	}

	return nil, nil
}

// lstat is entryIfExists for the operations that require the path to exist:
// files.ErrNotFound when it does not, so the API answers 404 for a stale path.
// The parent is asked first because
// entryIfExists reads it.
func (f *Files) lstat(ctx context.Context, at, p string) (*microsandbox.FsEntry, error) {
	switch parent, err := f.statIfExists(ctx, path.Dir(at)); {
	case err != nil:
		return nil, fmt.Errorf("stat %q in the guest: %w", p, err)
	case parent == nil:
		return nil, fmt.Errorf("%q: %w", p, files.ErrNotFound)
	}

	entry, err := f.entryIfExists(ctx, at)
	if err != nil {
		return nil, fmt.Errorf("stat %q in the guest: %w", p, err)
	}
	if entry == nil {
		return nil, fmt.Errorf("%q: %w", p, files.ErrNotFound)
	}

	return entry, nil
}

// statIfExists answers a guest path's metadata, nil when nothing is there.
// Existence is asked separately because the SDK's Stat does not distinguish
// "not there" from any other filesystem failure.
func (f *Files) statIfExists(ctx context.Context, at string) (*microsandbox.FsStat, error) {
	fs := f.sb.FS()
	exists, err := fs.Exists(ctx, at)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}

	st, err := fs.Stat(ctx, at)
	if err != nil {
		return nil, err
	}

	return st, nil
}

// guestReader adapts the SDK's chunked read stream to the io.ReadCloser the
// file routes serve from.
type guestReader struct {
	ctx    context.Context
	stream *microsandbox.FsReadStream
	buf    []byte
	done   bool
}

func (r *guestReader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		if r.done {
			return 0, io.EOF
		}
		chunk, err := r.stream.Recv(r.ctx)
		if err != nil {
			return 0, err
		}
		if chunk == nil {
			r.done = true
			return 0, io.EOF
		}
		r.buf = chunk
	}

	n := copy(p, r.buf)
	r.buf = r.buf[n:]

	return n, nil
}

func (r *guestReader) Close() error {
	return r.stream.Close()
}
