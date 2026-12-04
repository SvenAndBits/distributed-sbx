package vm

import (
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

// The head command is run here the way the guest would run it: a POSIX shell,
// a real git, a real base64, against a real repository in a temp directory.
// What that proves is everything the string is doing — the quoting, the
// prefix, the framing and every exit code — without a VM, which is what makes
// it worth having beside the tagged test that boots one.

// headRepo makes a temp directory a repository with one commit, and answers
// where it is. The identity comes from the flags rather than the machine: a
// runner with no user.email configured would otherwise fail the commit.
func headRepo(t *testing.T, seed map[string]string) string {
	t.Helper()

	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	headGit(t, dir, "init", "-q")

	for name, content := range seed {
		at := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(at), err)
		}
		if err := os.WriteFile(at, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", at, err)
		}
	}

	headGit(t, dir, "add", "-A")
	headGit(t, dir, "-c", "user.name=A Test", "-c", "user.email=test@example.com",
		"commit", "-q", "-m", "the commit under test")

	return dir
}

func headGit(t *testing.T, dir string, args ...string) {
	t.Helper()

	out, err := exec.CommandContext(t.Context(), "git",
		append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// runHead runs the command through a shell and answers its stdout and its
// exit code.
func runHead(t *testing.T, dir, name string, max int64) (string, int) {
	t.Helper()

	return runHeadIn(t, dir, name, max, t.TempDir(), nil)
}

// runHeadIn is runHead with the guest's TMPDIR named — so a test can look at
// what the run left behind — and with extra environment, for the one test
// that puts a broken base64 in front of the real one.
func runHeadIn(t *testing.T, dir, name string, max int64, tmp string, extra []string) (string, int) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "sh", "-c", headCommand(dir, name, max))
	// Nothing of the machine's git configuration, for the reason headRepo
	// sets it: a global core.excludesFile or a commit template must not
	// decide what this sees.
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"TMPDIR="+tmp)
	cmd.Env = append(cmd.Env, extra...)
	out, err := cmd.Output()

	// A non-zero exit is an answer here, not a failure; anything else — no
	// shell, no git — is the test's own environment being wrong.
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("running the head command: %v", err)
	}

	return string(out), cmd.ProcessState.ExitCode()
}

// The claim the whole face rests on, guest side: what is committed, not what
// is on disk — for a file at the top of the work tree and for one in a
// subdirectory, whose path git is asked about through --show-prefix.
func TestHeadCommandAnswersTheCommittedBytes(t *testing.T) {
	dir := headRepo(t, map[string]string{
		"notes.txt":     "as committed\n",
		"pkg/inner.txt": "inner, as committed\n",
	})
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("edited\n"), 0o644); err != nil {
		t.Fatalf("edit the working copy: %v", err)
	}

	out, code := runHead(t, dir, "notes.txt", 1<<20)
	if code != 0 {
		t.Fatalf("the head command exited %d, want 0", code)
	}
	size, content, err := parseHead(out)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if string(content) != "as committed\n" {
		t.Errorf("content = %q, want the committed bytes", content)
	}
	if size != int64(len("as committed\n")) {
		t.Errorf("size = %d, want the blob's %d", size, len("as committed\n"))
	}

	out, code = runHead(t, filepath.Join(dir, "pkg"), "inner.txt", 1<<20)
	if code != 0 {
		t.Fatalf("the head command in a subdirectory exited %d, want 0", code)
	}
	_, content, err = parseHead(out)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if string(content) != "inner, as committed\n" {
		t.Errorf("content in a subdirectory = %q, want the committed bytes", content)
	}
}

// Binary content is why the bytes are base64 on the way out: a committed PNG
// has to arrive as the same bytes through a channel that carries a string.
func TestHeadCommandCarriesBytesThatAreNotText(t *testing.T) {
	blob := string([]byte{0x89, 'P', 'N', 'G', 0x00, 0x0d, 0x0a, 0x1a, 0x0a, 0xff, 0xfe})
	dir := headRepo(t, map[string]string{"icon.png": blob})

	out, code := runHead(t, dir, "icon.png", 1<<20)
	if code != 0 {
		t.Fatalf("the head command exited %d, want 0", code)
	}
	_, content, err := parseHead(out)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if string(content) != blob {
		t.Errorf("content = %x, want the committed bytes %x", content, blob)
	}
}

// A filename that is shell syntax is one word rather than a parse, because
// every one is single-quoted on the way into the command.
func TestHeadCommandSurvivesANameThatIsShellSyntax(t *testing.T) {
	const name = "a file $HOME `id` 'quoted'.txt"
	dir := headRepo(t, map[string]string{name: "committed under a silly name\n"})

	out, code := runHead(t, dir, name, 1<<20)
	if code != 0 {
		t.Fatalf("the head command exited %d, want 0", code)
	}
	_, content, err := parseHead(out)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if string(content) != "committed under a silly name\n" {
		t.Errorf("content = %q, want the committed bytes", content)
	}
}

// One exit code per way there is nothing committed to answer with, so the
// caller can say which it was rather than showing an empty diff.
func TestHeadCommandNamesWhyThereIsNothingCommitted(t *testing.T) {
	dir := headRepo(t, map[string]string{"kept.txt": "committed\n"})
	if err := os.WriteFile(filepath.Join(dir, "fresh.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatalf("write an untracked file: %v", err)
	}
	loose := t.TempDir()

	for _, one := range []struct {
		what, dir, name string
		want            int
	}{
		{"an untracked file", dir, "fresh.txt", headNoObject},
		{"a directory in no repository", loose, "loose.txt", headNoRepo},
		{"a directory that is not there", filepath.Join(dir, "gone"), "any.txt", headNoDir},
	} {
		if _, code := runHead(t, one.dir, one.name, 1<<20); code != one.want {
			t.Errorf("%s exited %d, want %d", one.what, code, one.want)
		}
	}
}

// A repository with no commits: HEAD resolves to nothing, so every file in it
// is untracked at HEAD and answers the same code an untracked one does.
func TestHeadCommandRefusesARepositoryWithNoCommits(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	headGit(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "first.txt"), []byte("first\n"), 0o644); err != nil {
		t.Fatalf("write the first file: %v", err)
	}

	if _, code := runHead(t, dir, "first.txt", 1<<20); code != headNoObject {
		t.Errorf("a repository with no commits exited %d, want %d", code, headNoObject)
	}
}

// The cap is applied inside the guest, before a byte is encoded: the run says
// how big the committed file is and stops, so the caller can name the size
// without the bytes having crossed.
func TestHeadCommandRefusesPastTheCapWithoutSendingTheBytes(t *testing.T) {
	dir := headRepo(t, map[string]string{"big.txt": strings.Repeat("x", 64)})

	out, code := runHead(t, dir, "big.txt", 16)
	if code != headTooLarge {
		t.Fatalf("an oversized file exited %d, want %d", code, headTooLarge)
	}
	size, content, err := parseHead(out)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if size != 64 {
		t.Errorf("the refusal named %d bytes, want 64", size)
	}
	if len(content) != 0 {
		t.Errorf("the refusal carried %d bytes of content, want none", len(content))
	}
}

// Output the command could not have produced is an error rather than an empty
// diff: a guest whose shell answered something else is not a file with no
// changes in it.
func TestParseHeadRefusesOutputItCannotRead(t *testing.T) {
	for _, out := range []string{"", "12", "not a number\x00", "12\x00not base64!"} {
		if _, _, err := parseHead(out); err == nil {
			t.Errorf("parseHead(%q) answered no error", out)
		}
	}
}

// The run's status is the status of the command that actually produced the
// bytes. A base64 that fails — the guest's is not the one this expects, its
// disk filled — has to be a non-zero exit, because zero and no content is a
// file that reads to the operator as having been born in this commit.
//
// Proven by putting a base64 that refuses in front of the real one, which is
// the only way to fail that step on demand.
func TestHeadCommandFailsWhenTheEncodingFails(t *testing.T) {
	dir := headRepo(t, map[string]string{"notes.txt": "as committed\n"})
	stub := t.TempDir()
	script := "#!/bin/sh\nexit 3\n"
	if err := os.WriteFile(filepath.Join(stub, "base64"), []byte(script), 0o755); err != nil {
		t.Fatalf("write the refusing base64: %v", err)
	}

	out, code := runHeadIn(t, dir, "notes.txt", 1<<20, t.TempDir(),
		[]string{"PATH=" + stub + string(os.PathListSeparator) + os.Getenv("PATH")})
	if code == 0 {
		t.Errorf("a failed encoding exited 0, with %q on stdout", out)
	}
	if code == headNoObject || code == headNoRepo || code == headNoDir {
		t.Errorf("a failed encoding exited %d, which is one of the answers", code)
	}
}

// The temporary file the run writes goes away with the run — an EXIT trap
// rather than a last line, so it is swept on every one of the exits above and
// its own removal never becomes the status.
func TestHeadCommandSweepsItsTemporaryFile(t *testing.T) {
	dir := headRepo(t, map[string]string{"notes.txt": "as committed\n"})
	tmp := t.TempDir()

	if _, code := runHeadIn(t, dir, "notes.txt", 1<<20, tmp, nil); code != 0 {
		t.Fatalf("the head command exited %d, want 0", code)
	}

	left, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatalf("read the guest's temp directory: %v", err)
	}
	if len(left) != 0 {
		t.Errorf("the run left %d file(s) behind in TMPDIR", len(left))
	}
}

// base64 wraps its output at 76 columns and the guest is not asked to unwrap
// it, so a file long enough to be wrapped has to come back whole.
func TestHeadCommandCarriesAWrappedEncodingBack(t *testing.T) {
	committed := strings.Repeat("a line of committed text\n", 40)
	dir := headRepo(t, map[string]string{"long.txt": committed})

	out, code := runHead(t, dir, "long.txt", 1<<20)
	if code != 0 {
		t.Fatalf("the head command exited %d, want 0", code)
	}
	_, content, err := parseHead(out)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if string(content) != committed {
		t.Errorf("content = %q, want the committed bytes whole", content)
	}
}

// Every exit code the run can end on, and the answer the API gives for it.
// The table is walked here rather than in the VM: what a microVM can prove is
// that the script exits with these codes, and what this proves is that each
// one becomes the status an operator sees.
func TestHeadAnswerMapsEveryExit(t *testing.T) {
	const p = "/work/repo/notes.txt"

	for _, one := range []struct {
		what   string
		code   int
		stdout string
		want   error
	}{
		{"a directory that is gone", headNoDir, "", files.ErrNotFound},
		{"a directory in no repository", headNoRepo, "", files.ErrNotFound},
		{"a file that is not committed", headNoObject, "", files.ErrNotFound},
		{"a committed file over the cap", headTooLarge, "999999999\x00", files.ErrTooLarge},
		// An image with no git and no base64 in it is the operator's to fix,
		// so it is named as the image's failure rather than as this daemon's.
		{"an image the run cannot run in", shellNotFound, "", files.ErrImage},
	} {
		_, err := headAnswer(one.code, p, one.stdout, "the guest said something")
		if !errors.Is(err, one.want) {
			t.Errorf("%s = %v, want %v", one.what, err, one.want)
		}
	}

	// A code the script never exits with is a run that went wrong: no
	// sentinel, so the API answers 500 and the daemon owns it.
	_, err := headAnswer(3, p, "", "something else")
	if err == nil {
		t.Fatal("an unexpected exit answered no error")
	}
	for _, sentinel := range []error{
		files.ErrNotFound, files.ErrImage, files.ErrTooLarge, files.ErrNotAFile,
	} {
		if errors.Is(err, sentinel) {
			t.Errorf("an unexpected exit carried %v, want a plain failure", sentinel)
		}
	}

	// And the success path is the bytes.
	content, err := headAnswer(0, p, "13\x00"+base64.StdEncoding.EncodeToString([]byte("as committed\n")), "")
	if err != nil {
		t.Fatalf("a successful run = %v", err)
	}
	if string(content) != "as committed\n" {
		t.Errorf("a successful run answered %q", content)
	}
}
