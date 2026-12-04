package vm

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sharedir"
)

// Leave room below Linux MAX_ARG_STRLEN for the shell script around each chunk.
const guestChunkBytes = 64 << 10

// OpenCodeLoginDirectory is the guest's OpenCode login plugin package in the
// share directory, built by `make plugins` from daemon/sandbox/opencodelogin.
const OpenCodeLoginDirectory = "opencode-login"

// OpenCodeLoginFile is one member of the guest's OpenCode login plugin package.
type OpenCodeLoginFile struct {
	Name    string
	Content []byte
}

// OpenCodeLoginFiles reads the guest's login plugin package: the brokered
// Anthropic login and nothing else (IDL 0103), with the notices of the
// third-party code bundled into it (IDL 0115).
func OpenCodeLoginFiles() ([]OpenCodeLoginFile, error) {
	share, err := sharedir.Dir()
	if err != nil {
		return nil, fmt.Errorf("locate the OpenCode login plugin: %w", err)
	}
	files := make([]OpenCodeLoginFile, 0, 3)
	for _, name := range []string{"index.js", "package.json", "THIRD_PARTY_NOTICES.txt"} {
		content, err := os.ReadFile(filepath.Join(share, OpenCodeLoginDirectory, name))
		if err != nil {
			return nil, fmt.Errorf("read OpenCode login plugin %s: %w", name, err)
		}
		files = append(files, OpenCodeLoginFile{Name: name, Content: content})
	}
	return files, nil
}

type guestHarnessInstall struct {
	Steps   []string
	Cleanup string
}

// Stage the login plugin package privately before publishing it. configDir is
// what `opencode-seed --config-dir` reports: the guest's opencode, located with
// the guest exec environment.
func guestHarnessInstallScripts(configDir string) (guestHarnessInstall, error) {
	files, err := OpenCodeLoginFiles()
	if err != nil {
		return guestHarnessInstall{}, fmt.Errorf("read guest OpenCode package: %w", err)
	}
	stage := ".distributed-" + rand.Text()
	preamble := fmt.Sprintf(`set -eu
config=%s
# Caller validation: never resolve native configuration relative to the exec cwd.
[ "${config#/}" != "$config" ] || exit 1
dir="$config"
tmp="$dir/%s"
target="$dir/%s"
# Disk integrity: reject symlinked ancestors before any mkdir or file write.
check="$dir"
while [ "$check" != / ]; do
  [ ! -L "$check" ] || { printf 'OpenCode package ancestor is a symlink\n' >&2; exit 1; }
  check=$(dirname "$check")
done
`, shellQuote(configDir), stage, OpenCodeGuestPackageDirectory)
	install := guestHarnessInstall{Cleanup: preamble + fmt.Sprintf(`
# Disk integrity: a failed exclusive mkdir did not establish staging ownership.
if [ -d "$tmp" ] && [ ! -L "$tmp" ] && [ -f "$tmp/.distributed-stage" ] && [ ! -L "$tmp/.distributed-stage" ] && [ "$(cat "$tmp/.distributed-stage")" = '%s' ]; then
  rm -rf "$tmp"
fi
`, stage)}
	install.Steps = append(install.Steps, preamble+`mkdir -p "$dir"
umask 077
mkdir "$tmp"
set -C
`+fmt.Sprintf("printf %%s '%s' > \"$tmp/.distributed-stage\"\n", stage))
	for _, file := range files {
		install.Steps = append(install.Steps, preamble+fmt.Sprintf(`set -C
: > "$tmp/%s"
`, file.Name))
		for encoded := base64.StdEncoding.EncodeToString(file.Content); encoded != ""; {
			n := min(len(encoded), guestChunkBytes)
			chunk := encoded[:n]
			encoded = encoded[n:]
			install.Steps = append(install.Steps, preamble+fmt.Sprintf(`# Disk integrity: never append through a replaced staging path.
[ -d "$tmp" ] && [ ! -L "$tmp" ] && [ -f "$tmp/%s" ] && [ ! -L "$tmp/%s" ]
printf %%s '%s' | base64 -d >> "$tmp/%s"
`, file.Name, file.Name, chunk, file.Name))
		}
		install.Steps = append(install.Steps, preamble+fmt.Sprintf(`[ "$(wc -c < "$tmp/%s")" -eq %d ]
`, file.Name, len(file.Content)))
	}
	install.Steps = append(install.Steps, preamble+`# Preserve only distributed-sbx's generated routing marker, never credentials.
[ -d "$tmp" ] && [ ! -L "$tmp" ]
if [ -d "$target" ] && [ ! -L "$target" ]; then
  # Disk integrity: a package directory containing user data is not ours to remove.
  for entry in "$target"/* "$target"/.[!.]* "$target"/..?*; do
    [ -e "$entry" ] || [ -L "$entry" ] || continue
    case "$(basename "$entry")" in
      index.js|package.json|THIRD_PARTY_NOTICES.txt|oauth-routing.json) [ ! -d "$entry" ] || exit 1 ;;
      *) printf 'OpenCode package contains an unowned file\n' >&2; exit 1 ;;
    esac
  done
  if [ -f "$target/oauth-routing.json" ] && [ ! -L "$target/oauth-routing.json" ]; then
    cp "$target/oauth-routing.json" "$tmp/oauth-routing.json"
  fi
fi
# Move the old entry itself: symlink targets are never written or removed.
old="$tmp.old"
# Disk integrity: mv must not treat a preexisting backup path as a destination directory.
[ ! -e "$old" ] && [ ! -L "$old" ]
rm "$tmp/.distributed-stage"
if [ -e "$target" ] || [ -L "$target" ]; then mv "$target" "$old"; fi
if ! mv "$tmp" "$target"; then
  if [ -e "$old" ] || [ -L "$old" ]; then mv "$old" "$target"; fi
  rm -rf "$tmp"
  exit 1
fi
rm -rf "$old"
`)
	return install, nil
}
