package vm

import (
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// ResolveShellScript is the POSIX script a terminal open runs in the guest to
// resolve the hub's shell list where the shell will run: the candidates are
// its positional parameters, quoted, and the output is `<index> <path>` of the
// first that is executable. A custom path is absolute and checked as a file;
// anything else is a name looked up on the guest's PATH.
func ResolveShellScript(candidates []protocol.ShellCommand) string {
	var quoted []string
	for _, candidate := range candidates {
		quoted = append(quoted, shellQuote(candidate.Executable))
	}
	return `# The login PATH, which is what /etc/profile sets: an exec's own PATH may be
# the runtime's minimal one, and a shell the image installed for login shells
# has to be found where a login shell would find it.
if [ -f /etc/profile ]; then . /etc/profile >/dev/null 2>&1; fi
if [ -z "$PATH" ]; then PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin; fi
export PATH
set -- ` + strings.Join(quoted, " ") + `
i=0
for c in "$@"; do
  case "$c" in
    /*) if [ -f "$c" ] && [ -x "$c" ]; then printf '%s %s\n' "$i" "$c"; exit 0; fi ;;
    *) p=$(command -v -- "$c" 2>/dev/null) && case "$p" in /*) printf '%s %s\n' "$i" "$p"; exit 0 ;; esac ;;
  esac
  i=$((i + 1))
done
echo "none of the configured shells is on the guest's PATH" >&2
exit 1
`
}
