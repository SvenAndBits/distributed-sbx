// Package files reads and writes the filesystem for the hub's file browser,
// with every operation confined to a root the caller names.
//
// The confinement is not a security boundary. The credential these operations
// sit behind also opens a login shell on the machine, so there is nothing here
// to defend from an attacker who holds it. It exists because a UI whose whole
// job is clicking must not be able to delete /etc by accident: `..`, absolute
// escapes and symlinks resolving outside the root are refused, checked after
// resolution rather than by looking at the spelling.
package files

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
)

const (
	// MaxEntries caps a listing. One directory per request is the contract —
	// a recursive walk meets node_modules and never comes back — and past
	// this many entries the answer says it is truncated instead of growing.
	MaxEntries = 1000

	// MaxTransfer caps whole-file reads and uploads, in bytes. Offset reads
	// serve bounded chunks and are not subject to this whole-file limit.
	MaxTransfer = 32 << 20
)

var (
	// ErrEscapes is a path the confinement refuses: outside the root, or
	// resolving outside it through a symlink.
	ErrEscapes = errors.New("escapes the root")

	// ErrNotAbsolute is a root or a path given relative. There is no working
	// directory these operations could sensibly be relative to.
	ErrNotAbsolute = errors.New("root and path must be absolute")

	// ErrNotADir is a listing, or a write into, something that is not a
	// directory.
	ErrNotADir = errors.New("not a directory")

	// ErrNotAFile is a read of something with no bytes to serve — a
	// directory, a socket, a device.
	ErrNotAFile = errors.New("not a regular file")

	// ErrExists is a write onto a file that is already there, without leave
	// to overwrite it.
	ErrExists = errors.New("already exists")

	// ErrNotEmpty is a non-recursive delete of a directory with contents.
	ErrNotEmpty = errors.New("directory is not empty")

	// ErrTooLarge is a transfer past MaxTransfer, in either direction.
	ErrTooLarge = errors.New("over the transfer cap")

	// ErrStale is a write whose caller named the version it meant to replace
	// and named one that is no longer there: the file changed under it, or is
	// gone. It defends the operator's own edit against the agent writing into
	// the same checkout all day — the hub reads a file, the agent rewrites it
	// a second later, and the save that would have thrown that away is
	// refused instead.
	ErrStale = errors.New("changed since it was read")

	// ErrImage is a guest image that cannot answer what an operation needs.
	// Git operations need a usable guest git and userland. It is the
	// operator's image and choice — the image contract (SBX-06) is what
	// it fails — so the API answers a 4xx naming it rather than a 500
	// about this daemon.
	ErrImage = errors.New("the guest image cannot answer this")

	// ErrNotFound is a path with nothing at it. The package's own sentinel
	// rather than a bare fs.ErrNotExist, so the API can answer 404 for these
	// operations alone — an ENOENT from anywhere else on the node, a
	// fork/exec of a binary that is gone, say, is that route's fault to
	// explain and not a stale path of the caller's.
	ErrNotFound = errors.New("does not exist")
)

// ContentToken names a file's bytes. Callers treat it as opaque; the prefix
// keeps old timestamp tokens from matching.
func ContentToken(content []byte) string {
	return fmt.Sprintf("sha256-%x", sha256.Sum256(content))
}

// ReadContent captures the bytes a response will serve before its ETag is
// sent. The bound applies to bytes read, including growth since Open's stat.
func ReadContent(r io.Reader) ([]byte, error) {
	content, err := io.ReadAll(io.LimitReader(r, MaxTransfer+1))
	if err != nil {
		return nil, fmt.Errorf("read content: %w", err)
	}
	// A file on disk can grow after the initial size check.
	if len(content) > MaxTransfer {
		return nil, fmt.Errorf("%w of %d bytes", ErrTooLarge, MaxTransfer)
	}
	return content, nil
}

// StaleFile is the answer the guest file backend gives to a precondition that
// no longer holds.
// Current is the token the file carries now, empty when nothing is there at
// all; the API answers it as a field rather than leaving the hub to read a
// token out of a sentence.
type StaleFile struct {
	Path    string
	Current string
}

func (e *StaleFile) Error() string {
	if e.Current == "" {
		return fmt.Sprintf("write %q: nothing is there now: %s", e.Path, ErrStale)
	}

	return fmt.Sprintf("write %q: it is now %q: %s", e.Path, e.Current, ErrStale)
}

// Unwrap makes every StaleFile an ErrStale, so a caller that only wants the
// status asks errors.Is and one that wants the token asks errors.As.
func (e *StaleFile) Unwrap() error { return ErrStale }

// Stale builds the refusal the guest file backend answers.
func Stale(path, current string) error {
	return &StaleFile{Path: path, Current: current}
}

// Symlink is the answer the guest file backend gives to a save whose path is
// a symlink. A write replaces the name, not what it points at, so a save that
// carried a precondition would compare the token of the target and then
// replace the link with the operator's bytes — the file they were editing
// left untouched and the link gone. The refusal names the target, because the
// hub's next move is to offer that path instead — so target is the caller's
// to make absolute, with LinkTarget, before it gets here: a link's own text
// is usually relative to the directory it sits in and means nothing to a
// browser rooted somewhere else.
//
// Only a save is refused. An upload onto a link is the deliberate act of
// replacing that name and behaves as it always has.
func Symlink(path, target string) error {
	return fmt.Errorf("write %q: it is a symlink to %q: %w", path, target, ErrNotAFile)
}

// LinkTarget is what a link's text points at, as an absolute path: a relative
// one is resolved against the directory the link sits in, which is what the
// kernel does with it. One level only — no chain is followed — because the
// answer is for a person deciding where to save, not for a resolver.
//
// linkPath is the link's own absolute path; text is what it holds. Both are
// slash separated: the guest is always Linux.
func LinkTarget(linkPath, text string) string {
	if strings.HasPrefix(text, "/") {
		return text
	}

	return path.Join(path.Dir(linkPath), text)
}

// RangeInfo describes the open file. Token is unquoted
// and empty when stat cannot provide a reliable modification time.
type RangeInfo struct {
	Inode   uint64
	Size    int64
	ModTime time.Time
	Token   string
}

// RangeToken identifies a stat snapshot without reading the file. Its namespace
// is distinct from ContentToken: it is not a validator for editing whole reads.
func RangeToken(inode uint64, size int64, modTime time.Time) string {
	// A guest with no modification time cannot pin successive reads to a version.
	if modTime.IsZero() {
		return ""
	}
	return fmt.Sprintf("stat-%x-%x-%x", inode, size, modTime.UnixNano())
}
