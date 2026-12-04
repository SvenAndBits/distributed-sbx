package vm

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

const (
	createExists = 20
	createNotDir = 21
)

// createCommand uses a hard link for exclusive file creation. The SDK's Write
// truncates and its Mkdir creates parents, so neither can claim a final name.
// This command also runs against a real shell in the untagged tests.
func createCommand(at string, dir bool) string {
	q := shellQuote(at)
	operation := "tmp=$(mktemp " + shellQuote(path.Join(path.Dir(at), ".create-XXXXXX")) +
		") || exit 1; trap 'rm -f -- \"$tmp\"' EXIT; chmod 644 \"$tmp\" && ln -T -- \"$tmp\" " + q
	if dir {
		operation = "mkdir -- " + q
	}
	return "parent=" + shellQuote(path.Dir(at)) + `; while [ "$parent" != / ]; do ` +
		`if [ -e "$parent" ] && [ ! -d "$parent" ]; then exit ` + strconv.Itoa(createNotDir) + `; fi; ` +
		`parent=${parent%/*}; [ -n "$parent" ] || parent=/; done; ` +
		"mkdir -p -- " + shellQuote(path.Dir(at)) + " || exit 1; " +
		// A broken symlink is occupied too. The link/mkdir below claims the
		// final name atomically even when it appears after this early check.
		"if [ -e " + q + " ] || [ -L " + q + " ]; then exit " + strconv.Itoa(createExists) + "; fi; " +
		"{ " + operation + "; } || { if [ -e " + q + " ] || [ -L " + q + " ]; then exit " +
		strconv.Itoa(createExists) + "; else exit 1; fi; }"
}

func createResult(at string, code int, stderr string) error {
	switch code {
	case 0:
		return nil
	case createExists:
		return fmt.Errorf("%q: %w", at, files.ErrExists)
	case createNotDir:
		return fmt.Errorf("create parent for %q: %w: %s", at, files.ErrNotADir, strings.TrimSpace(stderr))
	default:
		return fmt.Errorf("create %q in the guest exited %d: %s", at, code, strings.TrimSpace(stderr))
	}
}
