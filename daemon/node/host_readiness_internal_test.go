//go:build unix

package node

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The wrapper changes only invocation timing. Every answer and command failure
// comes from real Git; FIFOs let the test change input or cancel at an exact call.
type checkoutGitBarrier struct {
	entered chan error
	gate    *os.File
}

func holdCheckoutGit(t *testing.T, command string) *checkoutGitBarrier {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	openFIFO := func(name string) *os.File {
		path := filepath.Join(root, name)
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := f.Close(); err != nil {
				t.Error(err)
			}
		})
		return f
	}
	notify, gate := openFIFO("entered"), openFIFO("release")
	script := fmt.Sprintf(`#!%s
if [ "$3" = %q ]; then
  printf 'entered\n' > %q
  read -r release < %q
fi
exec %q "$@"
`, bash, command, notify.Name(), gate.Name(), git)
	if err := os.WriteFile(filepath.Join(root, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	b := &checkoutGitBarrier{entered: make(chan error, 1), gate: gate}
	go func() {
		line, err := bufio.NewReader(notify).ReadString('\n')
		if err == nil && line != "entered\n" {
			err = fmt.Errorf("unexpected Git barrier: %q", line)
		}
		b.entered <- err
	}()
	return b
}

func (b *checkoutGitBarrier) wait(t *testing.T) {
	t.Helper()
	select {
	case err := <-b.entered:
		if err != nil {
			t.Fatal(err)
		}
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
}

func (b *checkoutGitBarrier) release(t *testing.T) {
	t.Helper()
	if _, err := b.gate.WriteString("continue\n"); err != nil {
		t.Fatal(err)
	}
}

func readinessCheckout(t *testing.T) protocol.LifecycleTopicQuery {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "--quiet", "--initial-branch=main"}, {"remote", "add", "origin", "https://github.com/acme/api.git"}} {
		if out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("initialize Git checkout: %v: %s", err, out)
		}
	}
	return protocol.LifecycleTopicQuery{
		TopicID: "topic", Generation: 1, Repo: "acme/api", Dir: dir,
		Project: protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "acme/api"},
		Source:  &protocol.RepositorySource{HTTPSCloneURL: "https://github.com/acme/api.git", SSHCloneURL: "git@github.com:acme/api.git"},
	}
}

func breakCheckoutConfig(t *testing.T, dir string) {
	t.Helper()
	// A real Git parser error can quote sensitive configuration. The node must
	// preserve the command failure without publishing Git's stderr.
	if err := os.WriteFile(filepath.Join(dir, ".git", "config"), []byte("[https://private-token@example.invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertCheckoutInspectionError(t *testing.T, message string) {
	t.Helper()
	if !strings.Contains(message, "read project checkout origin") || !strings.Contains(message, "exit status") || strings.Contains(message, "private-token") || strings.Contains(message, "approved repository endpoints") {
		t.Fatalf("incorrect or credential-bearing inspection error: %q", message)
	}
}

func TestHostReadinessInspectionPreservesErrors(t *testing.T) {
	topic := readinessCheckout(t)
	barrier := holdCheckoutGit(t, "remote")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := hostEvidence(ctx, topic)
		done <- err
	}()
	barrier.wait(t)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Git cancellation was not preserved: %v", err)
	}

	breakCheckoutConfig(t, topic.Dir)
	_, failure, err := hostEvidence(t.Context(), topic)
	var commandError *exec.ExitError
	if failure != nil || !errors.As(err, &commandError) {
		t.Fatalf("Git command error became contradictory evidence: failure %+v error %v", failure, err)
	}
	deadline, stop := context.WithDeadline(t.Context(), time.Time{})
	defer stop()
	_, failure, err = hostEvidence(deadline, topic)
	if failure != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("inspection deadline was not preserved: failure %+v error %v", failure, err)
	}
}

func TestHostReadinessInspectionWithholdsUnknown(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancel), func(t *testing.T) {
			topic := readinessCheckout(t)
			barrier := holdCheckoutGit(t, "remote")
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			type answer struct {
				failure *protocol.LifecycleFailure
				err     error
			}
			done := make(chan answer, 1)
			go func() {
				_, failure, err := hostEvidence(ctx, topic)
				done <- answer{failure, err}
			}()
			barrier.wait(t)
			if cancel {
				stop()
			} else {
				breakCheckoutConfig(t, topic.Dir)
				barrier.release(t)
			}
			select {
			case got := <-done:
				if got.err == nil || got.failure != nil {
					t.Fatalf("unknown inspection became checkout evidence: failure %+v error %v", got.failure, got.err)
				}
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
		})
	}
}

func TestHostReadinessInspectionReportsRepositoryLoss(t *testing.T) {
	for _, loss := range []string{"repository removed", "ancestor repository removed", "origin removed"} {
		t.Run(loss, func(t *testing.T) {
			topic := readinessCheckout(t)
			root := topic.Dir
			if loss == "ancestor repository removed" {
				topic.Dir = filepath.Join(root, "subdirectory")
				if err := os.Mkdir(topic.Dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if before, _, err := hostEvidence(t.Context(), topic); err != nil || before != protocol.LifecycleEvidenceReady {
				t.Fatalf("checkout was not ready before loss: %+v", before)
			}
			switch loss {
			case "repository removed", "ancestor repository removed":
				// Preserve the fixture's metadata elsewhere while removing it from
				// the held directory. The directory itself must continue to exist.
				if err := os.Rename(filepath.Join(root, ".git"), filepath.Join(t.TempDir(), "removed.git")); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(root, ".git")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("repository metadata still present: %v", err)
				}
			case "origin removed":
				if out, err := exec.CommandContext(t.Context(), "git", "-C", topic.Dir, "remote", "remove", "origin").CombinedOutput(); err != nil {
					t.Fatalf("remove origin: %v: %s", err, out)
				}
			}
			if info, err := os.Stat(topic.Dir); err != nil || !info.IsDir() {
				t.Fatalf("held directory missing after repository loss: %v", err)
			}
			evidence, failure, err := hostEvidence(t.Context(), topic)
			if err != nil {
				t.Fatalf("confirmed repository loss was withheld: %v", err)
			}
			if evidence != protocol.LifecycleEvidenceContradictory || failure == nil || failure.Code != "checkout_repository_missing" {
				t.Fatalf("repository loss did not contradict readiness: %s failure %+v", evidence, failure)
			}
		})
	}
}

func TestHostReadinessInspectionWithholdsUnreadableMetadata(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Fatal("unreadable Git metadata requires an ordinary user; root can bypass the permission precondition")
	}
	for _, metadata := range []string{"HEAD", "git directory"} {
		for _, held := range []string{"root", "subdirectory", "symlinked subdirectory", "linked worktree subdirectory"} {
			t.Run(metadata+"/"+held, func(t *testing.T) {
				topic := readinessCheckout(t)
				root := topic.Dir
				metadataPath := filepath.Join(root, ".git")
				if held == "linked worktree subdirectory" {
					linked := filepath.Join(t.TempDir(), "checkout")
					for _, args := range [][]string{
						{"-C", root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "fixture"},
						{"-C", root, "worktree", "add", "-b", "linked", linked},
					} {
						if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
							t.Fatalf("create linked worktree: %v: %s", err, out)
						}
					}
					out, err := exec.CommandContext(t.Context(), "git", "-C", linked, "rev-parse", "--absolute-git-dir").Output()
					if err != nil {
						t.Fatal(err)
					}
					metadataPath = strings.TrimSpace(string(out))
					root = linked
					root, err = filepath.EvalSymlinks(root)
					if err != nil {
						t.Fatal(err)
					}
					if info, err := os.Stat(filepath.Join(root, ".git")); err != nil || !info.Mode().IsRegular() {
						t.Fatalf("linked worktree does not have a .git file: %v", err)
					}
				}
				if held != "root" {
					subdir := filepath.Join(root, "subdirectory")
					if err := os.Mkdir(subdir, 0o700); err != nil {
						t.Fatal(err)
					}
					topic.Dir = subdir
					if held == "symlinked subdirectory" {
						topic.Dir = filepath.Join(t.TempDir(), "held")
						if err := os.Symlink(subdir, topic.Dir); err != nil {
							t.Fatal(err)
						}
					}
				}
				if before, _, err := hostEvidence(t.Context(), topic); err != nil || before != protocol.LifecycleEvidenceReady {
					t.Fatalf("checkout was not ready before permission change: %+v", before)
				}
				path := metadataPath
				if metadata == "HEAD" {
					path = filepath.Join(path, "HEAD")
				}
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Chmod(path, info.Mode().Perm()); err != nil {
						t.Error(err)
					}
				})
				if err := os.Chmod(path, 0); err != nil {
					t.Fatal(err)
				}
				if metadata == "HEAD" {
					if _, err := os.ReadFile(path); !errors.Is(err, os.ErrPermission) {
						t.Fatalf("HEAD is not actually unreadable: %v", err)
					}
				} else if _, err := os.ReadDir(path); !errors.Is(err, os.ErrPermission) {
					t.Fatalf("Git directory is not actually unreadable: %v", err)
				}
				// Prove the real-Git discovery failure, not a simulated process
				// result or a test running with permission bypasses.
				git := exec.CommandContext(t.Context(), "git", "-C", topic.Dir, "rev-parse", "--show-toplevel")
				git.Env = append(os.Environ(), "LC_ALL=C")
				_, err = git.Output()
				var failed *exec.ExitError
				const gitFatalExit = 128
				if !errors.As(err, &failed) || failed.ExitCode() != gitFatalExit {
					t.Fatalf("Git did not return the fatal discovery exit: %v", err)
				}
				if held == "linked worktree subdirectory" {
					// Git 2.56 setup.c: read_gitfile_gently validates the target's
					// HEAD through is_git_directory. Unreadable metadata produces
					// READ_GITFILE_ERR_NOT_A_REPO, not the directory discovery error.
					want := "fatal: gitfile does not point to a valid repository: " + filepath.Join(root, ".git") + "\n"
					if string(failed.Stderr) != want {
						t.Fatalf("Git did not report the unreadable gitfile target: %v: %s", err, failed.Stderr)
					}
				} else if !strings.Contains(string(failed.Stderr), "fatal: not a git repository") {
					t.Fatalf("Git did not return the ambiguous directory discovery failure: %v: %s", err, failed.Stderr)
				}
				if evidence, failure, err := hostEvidence(t.Context(), topic); err == nil || failure != nil {
					t.Fatalf("unreadable metadata became checkout evidence: %s failure %+v error %v", evidence, failure, err)
				}
			})
		}
	}
}

func TestHostReadinessInspectionWithholdsCommandFailures(t *testing.T) {
	for _, cause := range []string{"invalid local config", "invalid process config", "missing executable"} {
		t.Run(cause, func(t *testing.T) {
			topic := readinessCheckout(t)
			if before, _, err := hostEvidence(t.Context(), topic); err != nil || before != protocol.LifecycleEvidenceReady {
				t.Fatalf("checkout was not ready before inspection failure: %+v", before)
			}
			switch cause {
			case "invalid local config":
				breakCheckoutConfig(t, topic.Dir)
			case "invalid process config":
				t.Setenv("GIT_CONFIG_COUNT", "not-an-integer")
			case "missing executable":
				t.Setenv("PATH", t.TempDir())
			}
			// Verify the actual failure cannot be mistaken for a successful query.
			_, failure, err := hostEvidence(t.Context(), topic)
			if err == nil || failure != nil {
				t.Fatalf("inspection failure became repository evidence: failure %+v error %v", failure, err)
			}
		})
	}
}

func TestHostReadinessInspectionValidatesEffectiveOrigin(t *testing.T) {
	for _, test := range []struct {
		name    string
		remote  string
		rewrite string
		unbound bool
		code    string
	}{
		{name: "approved HTTPS", remote: "https://github.com/acme/api.git"},
		{name: "approved SSH", remote: "git@github.com:acme/api.git"},
		{name: "foreign namespace", remote: "https://github.com/acme/other.git", code: "checkout_endpoint_mismatch"},
		{name: "foreign port", remote: "ssh://git@github.com:2222/acme/api.git", code: "checkout_endpoint_mismatch"},
		{name: "rewritten endpoint", remote: "https://github.com/acme/api.git", rewrite: "https://foreign.example/", code: "checkout_endpoint_mismatch"},
		{name: "unbound namespace", remote: "https://github.com/acme/other.git", unbound: true, code: "checkout_repository_mismatch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			topic := readinessCheckout(t)
			if test.unbound {
				topic.Source = nil
			}
			commands := [][]string{{"remote", "set-url", "origin", test.remote}}
			if test.rewrite != "" {
				commands = append(commands, []string{"config", "url." + test.rewrite + ".insteadOf", "https://github.com/"})
			}
			for _, args := range commands {
				if out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", topic.Dir}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("configure origin: %v: %s", err, out)
				}
			}
			evidence, failure, err := hostEvidence(t.Context(), topic)
			if err != nil {
				t.Fatalf("successful observation was withheld: %v", err)
			}
			if test.code == "" {
				if evidence != protocol.LifecycleEvidenceReady || failure != nil {
					t.Fatalf("approved origin was not ready: %s failure %+v", evidence, failure)
				}
			} else if evidence != protocol.LifecycleEvidenceContradictory || failure == nil || failure.Code != test.code {
				t.Fatalf("wrong origin was not contradictory: %s failure %+v", evidence, failure)
			}
		})
	}
}

func TestHostReadinessInspectionSandboxRestartErrorAndCancellation(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancel), func(t *testing.T) {
			topic := readinessCheckout(t)
			barrier := holdCheckoutGit(t, "remote")
			n := internalNode(t)
			n.UseSandboxDiagnostics(func(context.Context) (protocol.SandboxDiagnostics, error) {
				return protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogInfo}, nil
			})
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			var failure string
			p := &sandboxPrep{generation: 1, status: prepPreparing, project: topic.Project, repositorySource: topic.Source, cancel: stop, fail: func(message string) { failure = message }}
			n.prep[topic.TopicID] = p
			done := make(chan struct{})
			go func() { defer close(done); n.softResetSandbox(ctx, topic.TopicID, topic.Dir, p) }()
			barrier.wait(t)
			if cancel {
				stop()
			} else {
				breakCheckoutConfig(t, topic.Dir)
				barrier.release(t)
			}
			select {
			case <-done:
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			if cancel {
				if failure != "" || p.status != prepPreparing {
					t.Fatalf("cancelled restart published failure %q or changed status %v", failure, p.status)
				}
			} else {
				assertCheckoutInspectionError(t, failure)
			}
		})
	}
}
