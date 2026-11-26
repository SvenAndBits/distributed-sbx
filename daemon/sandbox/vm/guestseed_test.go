package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// hostSeedGuest is seedGuest over a host directory standing in for the guest
// home: the runtime's filesystem API becomes the host's, and the guest shell is
// the host's real /bin/sh running the real write script. Every shell run's
// arguments are recorded; the interface carries no environment, so the
// arguments are everything the command line holds.
type hostSeedGuest struct {
	dir   string
	execs [][]string
}

func (g *hostSeedGuest) home(context.Context) (string, error) { return g.dir, nil }

func (g *hostSeedGuest) exists(_ context.Context, path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (g *hostSeedGuest) read(_ context.Context, path string) ([]byte, error) {
	return os.ReadFile(path)
}

func (g *hostSeedGuest) shell(ctx context.Context, args []string, stdin []byte) (string, string, int, error) {
	g.execs = append(g.execs, args)
	cmd := exec.CommandContext(ctx, "/bin/sh", args...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return stdout.String(), stderr.String(), exit.ExitCode(), nil
	}
	return stdout.String(), stderr.String(), 0, err
}

// commandLineLimit is what one guest exec's arguments may total: half of
// Linux's 128 KiB cap on a single argument, with room to spare.
const commandLineLimit = 64 << 10

func (g *hostSeedGuest) requireSmallCommandLines(t *testing.T) {
	t.Helper()
	if len(g.execs) == 0 {
		t.Fatal("no guest shell ran")
	}
	for _, args := range g.execs {
		total := 0
		for _, arg := range args {
			total += len(arg) + 1
		}
		if total >= commandLineLimit {
			t.Errorf("a guest exec carried %d bytes of arguments, want under %d", total, commandLineLimit)
		}
	}
}

type recordedNotices struct{ progress []Progress }

func (r *recordedNotices) report(p Progress) { r.progress = append(r.progress, p) }

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("%s is not JSON after seeding: %v", path, err)
	}
	return document
}

// largeClaudeConfig is a ~/.claude.json of at least size bytes in the shape
// Claude Code grows it: one entry per project it has been used in.
func largeClaudeConfig(t *testing.T, size int) ([]byte, int) {
	t.Helper()
	projects := map[string]any{}
	history := strings.Repeat("x", 1000)
	for i := 0; ; i++ {
		projects[fmt.Sprintf("/home/user/project-%d", i)] = map[string]any{"history": history}
		if i%64 != 0 {
			continue
		}
		body, err := json.Marshal(map[string]any{"userKey": "kept", "projects": projects})
		if err != nil {
			t.Fatal(err)
		}
		if len(body) >= size {
			return body, len(projects)
		}
	}
}

// A ~/.claude.json grown by use round-trips through a preparation's seeds and
// a restart's: the user's keys and projects stay, the node's keys are merged,
// and no guest exec's command line grows with the file. A restart used to fail
// with "Argument list too long" once the file passed 128 KiB.
func TestLargeClaudeConfigRoundTripsThroughPreparationAndRestart(t *testing.T) {
	for _, size := range []int{1 << 20, 8 << 20} {
		t.Run(fmt.Sprintf("%d MiB", size>>20), func(t *testing.T) {
			guest := &hostSeedGuest{dir: t.TempDir()}
			config := filepath.Join(guest.dir, ".claude.json")
			body, projects := largeClaudeConfig(t, size)
			if err := os.WriteFile(config, body, 0o600); err != nil {
				t.Fatal(err)
			}
			const workDir = "/home/user/topic"

			// Preparation, then restart.
			if err := seedClaudeConfig(t.Context(), guest, workDir, "", nil); err != nil {
				t.Fatalf("preparation seed: %v", err)
			}
			if err := configureClaudeHubMCP(t.Context(), guest, true, nil); err != nil {
				t.Fatalf("preparation MCP: %v", err)
			}
			if err := configureClaudeHubMCP(t.Context(), guest, true, nil); err != nil {
				t.Fatalf("restart MCP: %v", err)
			}

			document := readJSON(t, config)
			if document["userKey"] != "kept" {
				t.Errorf("userKey is %v, want kept", document["userKey"])
			}
			if document["hasCompletedOnboarding"] != true {
				t.Errorf("hasCompletedOnboarding is %v, want true", document["hasCompletedOnboarding"])
			}
			seeded, _ := document["projects"].(map[string]any)
			if len(seeded) != projects+1 || seeded[workDir] == nil {
				t.Errorf("projects holds %d entries, want the %d the user had plus %s", len(seeded), projects, workDir)
			}
			servers, _ := document["mcpServers"].(map[string]any)
			if servers[hubMCPServer] == nil {
				t.Errorf("mcpServers lacks %s: %v", hubMCPServer, servers)
			}
			info, err := os.Stat(config)
			if err != nil {
				t.Fatal(err)
			}
			if info.Size() <= int64(size) {
				t.Errorf("the written file is %d bytes, want more than the %d it started with", info.Size(), size)
			}
			if mode := info.Mode().Perm(); mode != 0o600 {
				t.Errorf("mode is %o, want 600", mode)
			}
			leftovers, err := filepath.Glob(filepath.Join(guest.dir, ".distributed-seed.*"))
			if err != nil || len(leftovers) != 0 {
				t.Errorf("temporary files left behind: %v (%v)", leftovers, err)
			}
			guest.requireSmallCommandLines(t)
		})
	}
}

// An empty or whitespace-only settings file, what an unclean stop leaves of an
// interrupted write, is seeded as if absent: no notice, nothing moved aside.
func TestEmptyClaudeSettingsIsSeeded(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "whitespace": " \n\t\n"} {
		t.Run(name, func(t *testing.T) {
			guest := &hostSeedGuest{dir: t.TempDir()}
			settings := filepath.Join(guest.dir, ".claude", "settings.json")
			if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(settings, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			notices := &recordedNotices{}

			if err := configureClaudeHubMCP(t.Context(), guest, true, notices.report); err != nil {
				t.Fatalf("restart MCP: %v", err)
			}

			permissions, _ := readJSON(t, settings)["permissions"].(map[string]any)
			allow, _ := permissions["allow"].([]any)
			if len(allow) != 1 || allow[0] != claudeHubMCPAllow {
				t.Errorf("allow is %v, want [%s]", allow, claudeHubMCPAllow)
			}
			moved, err := filepath.Glob(settings + ".malformed-*")
			if err != nil || len(moved) != 0 {
				t.Errorf("an empty file was moved aside: %v (%v)", moved, err)
			}
			if len(notices.progress) != 0 {
				t.Errorf("an empty file produced reports: %+v", notices.progress)
			}
		})
	}
}

// A non-empty malformed settings file is moved to a timestamped sibling, never
// deleted; a fresh one is seeded and the operator is told where the old one
// went. The next restart finds a valid file and moves nothing.
func TestMalformedClaudeSettingsIsMovedAsideAndReported(t *testing.T) {
	guest := &hostSeedGuest{dir: t.TempDir()}
	settings := filepath.Join(guest.dir, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	const malformed = `{"permissions": {"allow": [`
	if err := os.WriteFile(settings, []byte(malformed), 0o600); err != nil {
		t.Fatal(err)
	}
	notices := &recordedNotices{}

	if err := configureClaudeHubMCP(t.Context(), guest, true, notices.report); err != nil {
		t.Fatalf("restart MCP: %v", err)
	}

	moved, err := filepath.Glob(settings + ".malformed-*")
	if err != nil || len(moved) != 1 {
		t.Fatalf("moved-aside files: %v (%v), want one", moved, err)
	}
	if !regexp.MustCompile(`\.malformed-\d{8}T\d{6}Z$`).MatchString(moved[0]) {
		t.Errorf("moved-aside name %s is not timestamped in UTC", moved[0])
	}
	kept, err := os.ReadFile(moved[0])
	if err != nil || string(kept) != malformed {
		t.Errorf("moved-aside file holds %q (%v), want the malformed original", kept, err)
	}
	permissions, _ := readJSON(t, settings)["permissions"].(map[string]any)
	if allow, _ := permissions["allow"].([]any); len(allow) != 1 || allow[0] != claudeHubMCPAllow {
		t.Errorf("allow is %v, want [%s]", allow, claudeHubMCPAllow)
	}
	if len(notices.progress) != 1 || notices.progress[0].Notice == nil {
		t.Fatalf("reports are %+v, want one notice", notices.progress)
	}
	notice := notices.progress[0].Notice
	if notice.Source != guestSeedNoticeSource || notice.Key != "malformed:"+claudeSettingsPath || notice.TopicID != "" {
		t.Errorf("notice is %+v", notice)
	}
	if !strings.Contains(notice.Detail, moved[0]) {
		t.Errorf("notice detail %q does not name %s", notice.Detail, moved[0])
	}

	if err := configureClaudeHubMCP(t.Context(), guest, true, notices.report); err != nil {
		t.Fatalf("second restart MCP: %v", err)
	}
	if again, _ := filepath.Glob(settings + ".malformed-*"); len(again) != 1 || len(notices.progress) != 1 {
		t.Errorf("a valid file was moved aside again: %v, reports %+v", again, notices.progress)
	}
}

// runGuestFileWrite runs the write script under the host's /bin/sh.
func runGuestFileWrite(t *testing.T, target string, declared int, aside string, content []byte) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", guestFileWriteArgs(target, declared, aside)...)
	cmd.Stdin = bytes.NewReader(content)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Content that did not arrive whole never replaces the document, and the
// temporary file goes with the failed run.
func TestGuestFileWriteRefusesAnIncompleteTransfer(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "doc.json")
	if err := os.WriteFile(target, []byte(`{"before":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runGuestFileWrite(t, target, 100, "", []byte(`{}`))
	if err == nil {
		t.Fatalf("a short transfer succeeded: %s", out)
	}
	if !strings.Contains(out, "arrived incomplete") {
		t.Errorf("output %q does not name the incomplete transfer", out)
	}
	if body, _ := os.ReadFile(target); string(body) != `{"before":true}` {
		t.Errorf("the document became %q", body)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".distributed-seed.*")); len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}
}

// A symlinked document keeps its link; the file it points to is replaced.
func TestGuestFileWriteReplacesTheFileASymlinkPointsTo(t *testing.T) {
	dir := t.TempDir()
	dotfiles := filepath.Join(dir, "dotfiles")
	if err := os.Mkdir(dotfiles, 0o700); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dotfiles, "claude.json")
	if err := os.WriteFile(real, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, ".claude.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	content := []byte(`{"seeded":true}` + "\n")
	if out, err := runGuestFileWrite(t, link, len(content), "", content); err != nil {
		t.Fatalf("write: %v: %s", err, out)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v %v", info, err)
	}
	if body, _ := os.ReadFile(real); string(body) != string(content) {
		t.Errorf("the linked file holds %q", body)
	}
}

// A moved-aside file from earlier is never overwritten.
func TestGuestFileWriteKeepsAnEarlierMovedAsideFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "doc.json")
	const suffix = ".malformed-20260101T000000Z"
	for path, body := range map[string]string{target: "broken", target + suffix: "earlier"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if out, err := runGuestFileWrite(t, target, 2, suffix, []byte(`{}`)); err == nil {
		t.Fatalf("the write replaced an earlier moved-aside file: %s", out)
	}
	for path, want := range map[string]string{target: "broken", target + suffix: "earlier"} {
		if body, _ := os.ReadFile(path); string(body) != want {
			t.Errorf("%s holds %q, want %q", path, body, want)
		}
	}
}

// A temporary file an earlier write left behind, as a VM killed mid-write
// does, is removed by the next write beside it.
func TestGuestFileWriteRemovesStaleTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "doc.json")
	stale := filepath.Join(dir, ".distributed-seed.AbC123")
	if err := os.WriteFile(stale, []byte("half a docu"), 0o600); err != nil {
		t.Fatal(err)
	}

	if out, err := runGuestFileWrite(t, target, 2, "", []byte(`{}`)); err != nil {
		t.Fatalf("write: %v: %s", err, out)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the stale temporary file survived: %v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".distributed-seed.*")); len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}
}

// A target that is a directory, directly or through a symbolic link, is
// refused with the script's own message; mv would otherwise move the file into
// it and succeed. Nothing is left behind.
func TestGuestFileWriteRefusesADirectoryTarget(t *testing.T) {
	for _, viaLink := range []bool{false, true} {
		name := "direct"
		if viaLink {
			name = "symlink"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "doc.json")
			if viaLink {
				real := filepath.Join(dir, "real")
				if err := os.Mkdir(real, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(real, target); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}

			out, err := runGuestFileWrite(t, target, 2, "", []byte(`{}`))
			if err == nil {
				t.Fatalf("a directory target succeeded: %s", out)
			}
			if !strings.Contains(out, target+" is a directory") {
				t.Errorf("output %q does not say the target is a directory", out)
			}
			inside, _ := filepath.Glob(filepath.Join(dir, "*", "*"))
			hidden, _ := filepath.Glob(filepath.Join(dir, "*", ".distributed-seed.*"))
			stray, _ := filepath.Glob(filepath.Join(dir, ".distributed-seed.*"))
			if len(inside)+len(hidden)+len(stray) != 0 {
				t.Errorf("files left behind: %v %v %v", inside, hidden, stray)
			}
		})
	}
}

// A dangling symbolic link whose directory exists gets its file created
// through the link; one into a missing directory is an error and nothing
// changes.
func TestGuestFileWriteThroughADanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	dotfiles := filepath.Join(dir, "dotfiles")
	if err := os.Mkdir(dotfiles, 0o700); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dotfiles, "claude.json")
	link := filepath.Join(dir, ".claude.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	content := []byte(`{"seeded":true}` + "\n")
	if out, err := runGuestFileWrite(t, link, len(content), "", content); err != nil {
		t.Fatalf("write: %v: %s", err, out)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v %v", info, err)
	}
	if body, _ := os.ReadFile(real); string(body) != string(content) {
		t.Errorf("the linked file holds %q", body)
	}

	missing := filepath.Join(dir, "missing", "claude.json")
	hole := filepath.Join(dir, ".other.json")
	if err := os.Symlink(missing, hole); err != nil {
		t.Fatal(err)
	}
	out, err := runGuestFileWrite(t, hole, len(content), "", content)
	if err == nil {
		t.Fatalf("a link into a missing directory succeeded: %s", out)
	}
	if !strings.Contains(out, "cannot resolve the symbolic link") {
		t.Errorf("output %q does not name the unresolvable link", out)
	}
	if _, err := os.Lstat(filepath.Dir(missing)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the missing directory was created: %v", err)
	}
}

// A document that is JSON null or an array is not an object: both are
// malformed, are moved aside byte for byte, and are replaced by a new document.
func TestSeedJSONTreatsNullAndArrayDocumentsAsMalformed(t *testing.T) {
	for _, original := range []string{"null", "[1, 2]"} {
		t.Run(original, func(t *testing.T) {
			guest := &hostSeedGuest{dir: t.TempDir()}
			path := filepath.Join(guest.dir, "doc.json")
			if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			notices := &recordedNotices{}

			err := seedJSON(t.Context(), guest, path, "doc.json", notices.report, func(document map[string]any) {
				document["seeded"] = true
			})
			if err != nil {
				t.Fatal(err)
			}
			moved, _ := filepath.Glob(path + ".malformed-*")
			if len(moved) != 1 {
				t.Fatalf("moved-aside files: %v, want one", moved)
			}
			if kept, _ := os.ReadFile(moved[0]); string(kept) != original {
				t.Errorf("moved-aside file holds %q, want %q", kept, original)
			}
			if readJSON(t, path)["seeded"] != true {
				t.Error("the new document was not seeded")
			}
			if len(notices.progress) != 1 || notices.progress[0].Notice == nil {
				t.Errorf("reports are %+v, want one notice", notices.progress)
			}
		})
	}
}

// The Docker configuration and an OAuth seed go through the same seedJSON as
// the Claude documents, so a malformed one moved aside reaches the progress
// report as a notice naming the seed and the moved file.
func TestMovedAsideDockerAndOAuthSeedsReachTheProgressReport(t *testing.T) {
	for _, name := range []string{dockerConfigPath, "OAuth seed ~/.codex/auth.json"} {
		t.Run(name, func(t *testing.T) {
			guest := &hostSeedGuest{dir: t.TempDir()}
			path := filepath.Join(guest.dir, "doc.json")
			if err := os.WriteFile(path, []byte(`{"broken":`), 0o600); err != nil {
				t.Fatal(err)
			}
			notices := &recordedNotices{}

			if err := seedJSON(t.Context(), guest, path, name, notices.report, func(map[string]any) {}); err != nil {
				t.Fatal(err)
			}
			moved, _ := filepath.Glob(path + ".malformed-*")
			if len(moved) != 1 {
				t.Fatalf("moved-aside files: %v, want one", moved)
			}
			if len(notices.progress) != 1 || notices.progress[0].Notice == nil {
				t.Fatalf("reports are %+v, want one notice", notices.progress)
			}
			notice := notices.progress[0].Notice
			if notice.Key != "malformed:"+name || !strings.Contains(notice.Title, name) || !strings.Contains(notice.Detail, moved[0]) {
				t.Errorf("notice is %+v", notice)
			}
		})
	}
}
