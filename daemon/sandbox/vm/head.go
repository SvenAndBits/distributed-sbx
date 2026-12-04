package vm

import (
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

// The exit codes headCommand answers with, one per way there is nothing
// committed to hand back. A shell's own codes stay out of the way: 126, 127
// and anything git itself exits with mean the run went wrong rather than the
// file being untracked, and the caller says so instead of showing an empty
// diff.
const (
	// headNoDir is the file's own directory being gone by the time the run
	// starts — an agent working in the guest while somebody browses.
	headNoDir = 90

	// headNoRepo is a directory in no git repository at all.
	headNoRepo = 91

	// headNoObject is HEAD having nothing at that path: never added, added
	// but not committed, or a repository with no commits, where HEAD itself
	// resolves to nothing.
	headNoObject = 92

	// headTooLarge is the committed file being past the transfer cap. The
	// guest refuses it rather than the host: the bytes would otherwise cross
	// the VM boundary, a third larger for the encoding, only to be thrown
	// away on this side.
	headTooLarge = 93

	// headShowFailed is git having had the object a moment ago and not being
	// able to print it now.
	headShowFailed = 94

	// shellNotFound is a POSIX shell's own code for a command it could not
	// find: here, an image with no git or no base64 in it.
	shellNotFound = 127
)

// headCommand is the shell run that answers one guest file's content as it is
// committed at HEAD: the blob's size, a NUL, then the content in base64.
//
// One run rather than four, because each one crosses into a VM. The path git
// is asked about is built inside the guest — `--show-prefix` is where the
// file's directory sits inside its work tree — so the host never has to know
// how the guest spells the checkout's top.
//
// base64 because the SDK's exec hands back stdout as a string and a committed
// file is bytes: a PNG through that channel would arrive mangled. The size is
// printed and checked against max before any of it is encoded, so the third
// the encoding adds is bounded rather than merely tolerated. The name is
// single-quoted, because the shell is otherwise a parser between us and the
// filenames.
//
// No pipeline anywhere in it, and that is the point of the temporary file. A
// pipeline's status is its last command's, so `git show | base64` answers 0
// when git failed and the caller sees an empty commit rather than a fault;
// `set -o pipefail` would fix it in bash and BusyBox ash and not in dash, and
// the image contract names neither. So git writes a file and its own status
// is read, base64 reads that file and is the run's last command — its status
// is the run's — and the file is swept by an EXIT trap, which leaves the exit
// status alone where a trailing `rm` would have become it. What base64 leaves
// wrapped at 76 columns is unwrapped by parseHead rather than by a `tr` that
// would have been one more command's status to lose.
func headCommand(dir, name string, max int64) string {
	object := `"HEAD:$prefix"` + shellQuote(name)

	return strings.Join([]string{
		"cd " + shellQuote(dir) + " 2>/dev/null || exit " + strconv.Itoa(headNoDir),
		"prefix=$(git rev-parse --show-prefix 2>/dev/null) || exit " + strconv.Itoa(headNoRepo),
		"size=$(git cat-file -s " + object + " 2>/dev/null) || exit " + strconv.Itoa(headNoObject),
		`printf '%s\0' "$size"`,
		`if [ "$size" -gt ` + strconv.FormatInt(max, 10) + " ]; then exit " +
			strconv.Itoa(headTooLarge) + "; fi",
		`tmp=${TMPDIR:-/tmp}/.distributed-head.$$`,
		`trap 'rm -f "$tmp"' EXIT`,
		"git show " + object + ` > "$tmp" 2>/dev/null || exit ` + strconv.Itoa(headShowFailed),
		`base64 < "$tmp"`,
	}, "\n")
}

// parseHead reads headCommand's output: the size git reported for the blob,
// and the content it printed after it.
//
// The size is the caller's cap check and nothing else — `git show` applies the
// repository's own filters, so what came back is what a checkout of that
// commit would hold and its length is the length that is served.
func parseHead(out string) (size int64, content []byte, err error) {
	sizeText, encoded, found := strings.Cut(out, "\x00")
	if !found {
		return 0, nil, fmt.Errorf("the guest answered %q, want a size and a NUL first", out)
	}

	size, err = strconv.ParseInt(strings.TrimSpace(sizeText), 10, 64)
	if err != nil {
		return 0, nil, fmt.Errorf("the guest reported the size as %q: %w", sizeText, err)
	}

	// Every byte of whitespace out, not just the ends: base64 wraps its
	// output at 76 columns, and the guest is deliberately not asked to
	// unwrap it — that would be one more command whose status the run would
	// have to carry.
	content, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(encoded), ""))
	if err != nil {
		return 0, nil, fmt.Errorf("decoding the guest's content: %w", err)
	}

	return size, content, nil
}

// headAnswer turns one head run into the committed bytes, or into the error
// its exit code stands for.
//
// Pure, and apart from Files.Head, because this table is the whole contract
// between the shell script above and the API's status codes: every code the
// script can exit with maps to a sentinel daemon/files already names, and a
// unit test can walk all of them without a VM to run them in.
func headAnswer(code int, p, stdout, stderr string) ([]byte, error) {
	switch code {
	case 0:
		// Fall through to the parse below.
	case headNoDir:
		// The directory went away between the listing and this read: an agent
		// is working in the guest while somebody browses it.
		return nil, fmt.Errorf("the directory holding %q is gone: %w", p, files.ErrNotFound)
	case headNoRepo:
		return nil, fmt.Errorf("%q is not in a git repository: %w", p, files.ErrNotFound)
	case headNoObject:
		return nil, fmt.Errorf("%q is not tracked at HEAD: %w", p, files.ErrNotFound)
	case headTooLarge:
		size, _, err := parseHead(stdout)
		if err != nil {
			return nil, fmt.Errorf("read %q at HEAD in the guest: %w", p, err)
		}

		return nil, fmt.Errorf("%q is %d bytes at HEAD, %w of %d",
			p, size, files.ErrTooLarge, files.MaxTransfer)
	case headShowFailed:
		return nil, fmt.Errorf("reading %q at HEAD in the guest: git had the object and "+
			"could not print it: %s", p, strings.TrimSpace(stderr))
	case shellNotFound:
		// The shell could not find git or base64 at all: the operator's image
		// failing the contract (SBX-06 promises git), answered as the 4xx
		// that is rather than as a fault of this daemon.
		return nil, fmt.Errorf("%w: reading %q at HEAD needs git and base64 in the image: %s",
			files.ErrImage, p, strings.TrimSpace(stderr))
	default:
		return nil, fmt.Errorf("reading %q at HEAD in the guest exited %d: %s",
			p, code, strings.TrimSpace(stderr))
	}

	_, content, err := parseHead(stdout)
	if err != nil {
		return nil, fmt.Errorf("read %q at HEAD in the guest: %w", p, err)
	}

	return content, nil
}
