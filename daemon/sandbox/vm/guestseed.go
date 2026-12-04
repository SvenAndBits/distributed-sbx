package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// seedGuest is what seeding a JSON document needs of a running guest. The
// production implementation is the sandbox-tagged sdkSeedGuest; the tests use
// a host directory and the host's /bin/sh.
type seedGuest interface {
	// home is the image user's home directory, asked of the guest.
	home(ctx context.Context) (string, error)
	// exists and read go through the runtime's filesystem API, which is the
	// guest's root-owned init: root can read a file whoever owns it.
	exists(ctx context.Context, path string) (bool, error)
	read(ctx context.Context, path string) ([]byte, error)
	// shell runs /bin/sh with args as the image user, with stdin on its
	// standard input, and answers its stdout, stderr and exit code.
	shell(ctx context.Context, args []string, stdin []byte) (stdout, stderr string, exit int, err error)
}

// seedGuestPath resolves a seed's `~/` against the image user's home; an
// absolute path is returned as it came. guestPath explains why the guest is
// asked and why an unresolvable home fails.
func seedGuestPath(ctx context.Context, g seedGuest, seedPath string) (string, error) {
	if !strings.HasPrefix(seedPath, "~/") {
		return seedPath, nil
	}
	home, err := g.home(ctx)
	if err != nil {
		return "", err
	}
	return path.Join(home, strings.TrimPrefix(seedPath, "~/")), nil
}

// claudeSettingsPath is Claude Code's user settings document, which holds the
// permission rules and the hooks.
const claudeSettingsPath = "~/.claude/settings.json"

// claudeConfigPath is where Claude Code keeps the answers to its first-run
// questions, in the home of whichever user the image runs as.
const claudeConfigPath = "~/.claude.json"

// seedClaudeConfig answers Claude Code's first-run questions in the guest, so
// an unattended session finds them already answered rather than sitting on a
// prompt nobody is there to press a key for. What is written, what it does to
// a declared ANTHROPIC_API_KEY, and which directory it does not cover, are all in
// mergeClaudeConfig. workDir is the prepared Source's WorkDir and apiKey its
// declared ANTHROPIC_API_KEY.
func seedClaudeConfig(ctx context.Context, g seedGuest, workDir, apiKey string, report ProgressFunc) error {
	resolved, err := seedGuestPath(ctx, g, claudeConfigPath)
	if err != nil {
		return err
	}
	return seedJSON(ctx, g, resolved, claudeConfigPath, report, func(document map[string]any) {
		mergeClaudeConfig(document, workDir, apiKey)
	})
}

// configureClaudeCode writes what any Claude Code started in the guest reads
// from the guest-wide configuration. It registers the hub MCP server in
// ~/.claude.json and its allow rule in ~/.claude/settings.json when hubMCP is
// true, and removes both when it is false (IDL 0102). It writes the agent
// instruction hooks into ~/.claude/settings.json in both cases (IDL 0113), so
// that document is created when absent. ~/.claude.json is not created only to
// remove an entry from it.
func configureClaudeCode(ctx context.Context, g seedGuest, hubMCP bool, report ProgressFunc) error {
	config, err := seedGuestPath(ctx, g, claudeConfigPath)
	if err != nil {
		return err
	}
	writeConfig := hubMCP
	if !writeConfig {
		writeConfig, err = g.exists(ctx, config)
		if err != nil {
			return fmt.Errorf("looking for %s in the guest: %w", claudeConfigPath, err)
		}
	}
	if writeConfig {
		if err := seedJSON(ctx, g, config, claudeConfigPath, report, func(document map[string]any) {
			mergeClaudeHubMCPServer(document, hubMCP)
		}); err != nil {
			return err
		}
	}
	settings, err := seedGuestPath(ctx, g, claudeSettingsPath)
	if err != nil {
		return err
	}
	return seedJSON(ctx, g, settings, claudeSettingsPath, report, func(document map[string]any) {
		mergeClaudeHubMCPAllow(document, hubMCP)
		mergeClaudeInstructionHooks(document)
	})
}

// seedJSON is the read-merge-write every seed does: whatever JSON document is
// already at resolved is handed to merge and written back at 0600, owned by the
// user the image runs as, so a base image or a harness that wrote its own file
// keeps everything the merge did not touch and the harness can still write it.
// name is what an error calls that file: the seed's own `~/` path, and for an
// OAuth seed which seed it was, since a grant may carry several.
//
// A file that is not there yet is an empty document. That is asked with exists
// rather than read from the error of the read, because the runtime answers a
// missing path with the same ErrFilesystem it answers every other filesystem
// failure with, so the two cannot be told apart there.
//
// The read has no size limit of its own: the runtime streams a large file, and
// the document is held in memory once to merge it. The write is
// guestFileWriteScript, which takes the content on standard input.
func seedJSON(
	ctx context.Context,
	g seedGuest,
	resolved, name string,
	report ProgressFunc,
	merge func(document map[string]any),
) error {
	var body []byte
	present, err := g.exists(ctx, resolved)
	if err != nil {
		return fmt.Errorf("looking for %s in the guest: %w", name, err)
	}
	if present {
		body, err = g.read(ctx, resolved)
		if err != nil {
			return fmt.Errorf("reading %s: %w", name, err)
		}
	}
	document, malformed := decodeGuestJSON(body)
	merge(document)

	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding %s", name)
	}
	encoded = append(encoded, '\n')

	aside := ""
	if malformed {
		aside = malformedSuffix(time.Now())
	}
	stdout, stderr, code, err := g.shell(ctx, guestFileWriteArgs(resolved, len(encoded), aside), encoded)
	if err != nil {
		return fmt.Errorf("writing %s: %w", name, err)
	}
	if code != 0 {
		return fmt.Errorf("writing %s failed with exit %d: %s", name, code, quote(stdout+stderr))
	}
	if malformed {
		moved := strings.TrimSpace(stdout)
		// Caller validation: the script prints the moved file's path after the
		// move; without it the notice could not name the file.
		if moved == "" {
			return fmt.Errorf("writing %s: the guest did not report where the malformed file was moved", name)
		}
		report.notice(movedAsideNotice(name, moved))
	}
	return nil
}

// decodeGuestJSON reads an existing guest document. malformed is true for a
// non-empty file that is not a JSON object; its content is then not merged
// into, and the caller moves the file aside and writes a fresh document.
// Failing the seed instead left a topic that no Restart could recover short of
// Destroy & recreate; moving the file keeps every byte of it for the user.
//
// Disk integrity: an empty or whitespace-only file is what an unclean VM stop
// leaves behind a write that never completed. It holds nothing to keep, so it
// is read as absent and the seed writes a fresh document over it.
func decodeGuestJSON(body []byte) (document map[string]any, malformed bool) {
	if len(bytes.TrimSpace(body)) == 0 {
		return map[string]any{}, false
	}
	if err := json.Unmarshal(body, &document); err != nil || document == nil {
		// A JSON null decodes to a nil map without error; it is not an object.
		return map[string]any{}, true
	}
	return document, false
}

// malformedSuffix names the sibling a malformed guest document is moved to.
// UTC to the second: one preparation moves a given file at most once.
func malformedSuffix(now time.Time) string {
	return ".malformed-" + now.UTC().Format("20060102T150405Z")
}

// guestSeedNoticeSource is the notice source for seeded guest documents.
const guestSeedNoticeSource = "guest-seed"

// movedAsideNotice tells the operator which malformed document was moved and
// where it is now. The node adds the topic.
func movedAsideNotice(name, moved string) protocol.Notice {
	return protocol.Notice{
		Source: guestSeedNoticeSource,
		Key:    "malformed:" + name,
		Title:  "Malformed " + name + " moved aside",
		Detail: fmt.Sprintf("%s in the sandbox was not valid JSON. It was moved to %s and a new %s was written.", name, moved, name),
	}
}

// guestFileWriteScript replaces one guest file with what arrives on standard
// input, as the image user, atomically.
//
// The content is never on the command line or in the environment: Linux caps
// one argument or environment string at 128 KiB, and a guest document such as
// ~/.claude.json grows past that with use. The arguments are $1 the target
// path, $2 the content's byte count, and $3 a suffix: non-empty when the
// current file is malformed and is moved to "$target$3" first.
//
// Written by the image user rather than through the runtime's filesystem API:
// the API is served by the guest's root-owned init, and a root-owned file in an
// unprivileged user's home is one the harness that owns the home cannot update.
// mktemp creates the temporary file 0600 and owned by the image user and its
// primary group, which is the mode and owner the document gets.
//
// Atomic: the content lands in a temporary file beside the target and is
// renamed over it only when its size matches $2, so a stop during the write
// leaves the previous document, never an empty or truncated one.
const guestFileWriteScript = `set -eu
target=$1
bytes=$2
aside=$3
# Disk integrity: a symbolic link, such as one into a dotfiles checkout, keeps
# pointing where it did; the file it points to is the one replaced.
if [ -L "$target" ]; then
  target=$(readlink -f -- "$target") || { echo "cannot resolve the symbolic link $1" >&2; exit 1; }
fi
# Disk integrity: mv would move the temporary file into a directory and report
# success; the target must be a file.
if [ -d "$target" ]; then
  echo "$1 is a directory" >&2
  exit 1
fi
dir=$(dirname -- "$target")
umask 077
mkdir -p -- "$dir"
# Disk integrity: a VM killed mid-write leaves its temporary file behind. The
# seeds of one VM run one after another, so none is in use now.
rm -f -- "$dir"/.distributed-seed.*
tmp=$(mktemp "$dir/.distributed-seed.XXXXXX")
trap '[ -z "$tmp" ] || rm -f -- "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
cat >"$tmp"
# Disk integrity: an incomplete transfer never replaces the document.
if [ "$(wc -c <"$tmp" | tr -d ' ')" != "$bytes" ]; then
  echo "$1 arrived incomplete; expected $bytes bytes" >&2
  exit 1
fi
if [ -n "$aside" ]; then
  moved=$target$aside
  # Disk integrity: an earlier moved-aside file is never overwritten.
  if [ -e "$moved" ] || [ -L "$moved" ]; then
    echo "$moved already exists" >&2
    exit 1
  fi
  mv -- "$target" "$moved"
fi
mv -f -- "$tmp" "$target"
tmp=
if [ -n "$aside" ]; then printf '%s\n' "$moved"; fi
`

// guestFileWriteArgs is the /bin/sh argument list that runs
// guestFileWriteScript for target. Its size does not depend on the content.
func guestFileWriteArgs(target string, size int, aside string) []string {
	return []string{"-c", guestFileWriteScript, "guest-file-write", target, strconv.Itoa(size), aside}
}
