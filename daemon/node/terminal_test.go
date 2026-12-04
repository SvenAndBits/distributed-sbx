package node_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// topicTerminalNode is a node with one ready sandboxed topic.
// The fake sandbox wraps argv transparently, so the "guest" shell runs on this
// machine with exactly the environment the guest wrapper would get, and the
// guest's shell resolution runs on this machine's /bin/sh.
func topicTerminalNode(t *testing.T, topic string, env ...string) (*node.Node, *recordingSandbox, string) {
	t.Helper()

	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	fake.wrap = func(_ string, argv []string, _ string) ([]string, bool) { return argv, true }
	n := nodeWith(t, node.Config{
		Env: append([]string{"PATH=" + os.Getenv("PATH")}, env...),
	})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	// macOS exposes /var through /private/var; the shell's pwd is physical.
	checkout, err := filepath.EvalSymlinks(sandboxedCheckout(t))
	if err != nil {
		t.Fatal(err)
	}
	prepareSandboxLifecycle(t, n, topic, checkout)
	drainGuestCalls(fake)

	return n, fake, checkout
}

// drainGuestCalls empties the recorded GuestArgv calls, so the next one is the
// terminal's.
func drainGuestCalls(fake *recordingSandbox) {
	for {
		select {
		case <-fake.guest:
		default:
			return
		}
	}
}

func openTopicTerminal(t *testing.T, n *node.Node, topic string) protocol.TerminalCreationResult {
	t.Helper()

	term, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: topic, Shells: shellsOf("/bin/sh", "-l")})
	if err != nil {
		t.Fatalf("OpenTerminal: %v", err)
	}

	return term
}

func onlyTopicTerminal(t *testing.T, n *node.Node, topic string) protocol.Terminal {
	t.Helper()

	terminals := n.TopicTerminals(topic)
	if len(terminals) != 1 {
		t.Fatalf("the topic has %d terminals, want 1", len(terminals))
	}

	return terminals[0]
}

// A terminal opens on a ready topic: a real PTY through the
// guest seam, in the clone's directory, with the emulator's TERM.
func TestATopicTerminalRunsOnARealPTYInTheClone(t *testing.T) {
	t.Parallel()

	n, fake, checkout := topicTerminalNode(t, "tpc_work", "TERM=wrong", "COLORTERM=wrong")
	term := openTopicTerminal(t, n, "tpc_work")
	if term.TopicID != "tpc_work" {
		t.Fatalf("result topic = %q, want tpc_work", term.TopicID)
	}

	call := awaitGuestCall(t, fake)
	if call.topic != "tpc_work" || call.cwd != filepath.Base(checkout) {
		t.Fatalf("GuestArgv topic %q cwd %q, want tpc_work in %q", call.topic, call.cwd, filepath.Base(checkout))
	}
	typeInto(t, n, term.ID, "test -t 0 && printf '__pty__%s\\n' yes; printf 'term=[%s|%s]\\n' \"$TERM\" \"$COLORTERM\"; test \"$(pwd -P)\" = '"+checkout+"' && printf '__cwd__%s\\n' clone\n")
	waitForTerminalScreen(t, n, term.ID, "__pty__yes")
	waitForTerminalScreen(t, n, term.ID, "term=[xterm-256color|truecolor]")
	// Asserted with a short marker: a long checkout path wraps across rows.
	waitForTerminalScreen(t, n, term.ID, "__cwd__clone")

	listed := onlyTopicTerminal(t, n, "tpc_work")
	if listed.ID != term.ID || listed.TopicID != "tpc_work" {
		t.Fatalf("listed terminal = %+v, want %s in tpc_work", listed, term.ID)
	}
	if all := n.Terminals(); len(all) != 1 || all[0].ID != term.ID {
		t.Fatalf("node terminals = %+v, want the one terminal", all)
	}
}

// The guest wrapper carries the topic's Vault and MCP bearers and the
// node's environment.
func TestATopicTerminalCarriesTheTopicCredentials(t *testing.T) {
	t.Parallel()

	n, _, _ := topicTerminalNode(t, "tpc_env", "OPENAI_API_KEY=sk-the-operators")
	term := openTopicTerminal(t, n, "tpc_env")

	// Two short lines: one would wrap on an 80-column screen behind a prompt
	// such as dash's, which lands after the echoed input.
	typeInto(t, n, term.ID, "printf 'vault=[%s] mcp=[%s]\\nkey=[%s]\\n' "+
		"\"$(test -n \"$DISTRIBUTED_VAULT_TOKEN\" && printf yes)\" \"$(test -n \"$DISTRIBUTED_MCP_TOKEN\" && printf yes)\" "+
		"\"$OPENAI_API_KEY\"\n")
	waitForTerminalScreen(t, n, term.ID, "vault=[yes] mcp=[yes]")
	waitForTerminalScreen(t, n, term.ID, "key=[sk-the-operators]")
}

// The hub's guest environment and the topic's declared environment both reach
// the guest seam.
func TestATopicTerminalSeesTheDeclaredAndHubEnvironment(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	fake.wrap = func(_ string, argv []string, _ string) ([]string, bool) { return argv, true }
	n := nodeWith(t, node.Config{Env: []string{"PATH=" + os.Getenv("PATH")}})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	checkout := declaredCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_term_env", checkout)
	drainGuestCalls(fake)

	relay := map[string]string{"PUBLIC_URL": "https://app.topic.relay.example:31000"}
	if _, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_term_env", Shells: shellsOf("/bin/sh", "-l"), GuestEnv: relay}); err != nil {
		t.Fatalf("OpenTerminal: %v", err)
	}
	call := awaitGuestCall(t, fake)
	if call.declared["REGION"] != "eu" || call.declared["PUBLIC_URL"] != relay["PUBLIC_URL"] {
		t.Fatalf("the terminal's guest environment is %v, want the project's REGION and the hub's PUBLIC_URL", call.declared)
	}
}

// The shell is the hub's list resolved inside the guest, never on the host.
func TestATopicTerminalResolvesItsShellInTheGuest(t *testing.T) {
	t.Parallel()

	n, fake, _ := topicTerminalNode(t, "tpc_guest_terminal")
	catPath, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	guest := &answeringShell{answer: "1 " + catPath}
	fake.guestShell = guest
	list := protocol.ShellList{Entries: []protocol.ShellEntry{
		{Kind: protocol.ShellCustom, Enabled: true, Paths: []string{"/opt/host/only"}, Args: []string{"--host"}},
		{Kind: protocol.ShellFish, Enabled: true},
		{Kind: protocol.ShellZsh, Enabled: false},
		{Kind: protocol.ShellBash, Enabled: true},
		{Kind: protocol.ShellNu, Enabled: false},
		{Kind: protocol.ShellSh, Enabled: true},
	}}
	result, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_guest_terminal", Shells: list})
	if err != nil {
		t.Fatalf("OpenTerminal: %v", err)
	}
	call := awaitGuestCall(t, fake)
	if !slices.Equal(call.argv, []string{catPath, "-l"}) || result.Launch.Shell.Executable != catPath {
		t.Errorf("GuestArgv argv %v, launch %q, want the guest's answer [%s -l]", call.argv, result.Launch.Shell.Executable, catPath)
	}
	for _, want := range []string{"'/opt/host/only'", "'fish'", "'bash'", "'/bin/sh'"} {
		if !strings.Contains(guest.script, want) {
			t.Errorf("the resolution script lacks %s:\n%s", want, guest.script)
		}
	}
	if strings.Contains(guest.script, "'zsh'") || strings.Contains(guest.script, "'nu'") {
		t.Errorf("the resolution script asks about a switched-off shell:\n%s", guest.script)
	}
}

// A guest whose answer names no shell fails the open in words.
func TestAGuestAnswerThatNamesNoShellRefusesTheTerminal(t *testing.T) {
	t.Parallel()

	for _, answer := range []string{"", "9 /bin/bash", "0 bash", "nonsense"} {
		n, fake, _ := topicTerminalNode(t, "tpc_guest_noshell")
		fake.guestShell = &answeringShell{answer: answer}
		_, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_guest_noshell", Shells: shellsOf("/bin/sh", "-l")})
		if err == nil || !strings.Contains(err.Error(), "the guest named no shell") {
			t.Errorf("answer %q: OpenTerminal = %v, want a refusal naming the guest's answer", answer, err)
		}
	}
}

// A topic without a ready sandbox gets no terminal, and never a host shell.
func TestATerminalOnATopicWithoutAReadySandboxIsRefused(t *testing.T) {
	t.Parallel()

	n, fake, _ := topicTerminalNode(t, "tpc_not_ready")
	dir := t.TempDir()
	marker := filepath.Join(dir, "argv")
	list := shellsOf(recordingShell(t, dir, marker), "-l")

	if _, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_unknown", Shells: list}); !errors.Is(err, node.ErrInvalid) {
		t.Fatalf("OpenTerminal(unprepared topic) = %v, want ErrInvalid", err)
	}
	fake.markStopped("tpc_not_ready", 1)
	fake.guestShell = nil
	if _, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_not_ready", Shells: list}); !errors.Is(err, node.ErrInvalid) {
		t.Fatalf("OpenTerminal(stopped VM) = %v, want ErrInvalid", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a host shell ran for a topic without a ready sandbox")
	}
	if got := n.TopicTerminals("tpc_not_ready"); len(got) != 0 {
		t.Errorf("the topic lists %d terminal(s) after a refused open", len(got))
	}
}

// The title is the tab's label, reported by the shell through OSC and capped.
func TestATopicTerminalTakesItsTitleFromTheShellAndCutsIt(t *testing.T) {
	t.Parallel()

	n, _, _ := topicTerminalNode(t, "tpc_title")
	term := openTopicTerminal(t, n, "tpc_title")

	typeInto(t, n, term.ID, "printf '\\033]0;a title the shell chose\\007'\n")
	waitFor(t, "the title to be reported", func() bool {
		return onlyTopicTerminal(t, n, "tpc_title").Title == "a title the shell chose"
	})
	typeInto(t, n, term.ID, "printf '\\033]0;"+strings.Repeat("wide", protocol.TitleMost)+"\\007'\n")
	waitFor(t, "the title to be cut", func() bool {
		title := onlyTopicTerminal(t, n, "tpc_title").Title
		return strings.HasPrefix(title, "wide") && len(title) <= protocol.TitleMost
	})
}

// Closing a tab ends the shell and forgets it; typing exit does the same.
func TestClosingOrExitingATopicTerminalForgetsIt(t *testing.T) {
	t.Parallel()

	n, _, _ := topicTerminalNode(t, "tpc_close")
	closed := openTopicTerminal(t, n, "tpc_close")
	live, err := n.LiveTerminal(closed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.CloseTerminal(closed.ID, false); err != nil {
		t.Fatalf("CloseTerminal: %v", err)
	}
	select {
	case <-live.Exited():
	case <-time.After(10 * time.Second):
		t.Fatal("the shell was still running after its tab was closed")
	}
	if _, err := n.LiveTerminal(closed.ID); !errors.Is(err, node.ErrNotFound) {
		t.Errorf("LiveTerminal after close = %v, want ErrNotFound", err)
	}

	exited := openTopicTerminal(t, n, "tpc_close")
	typeInto(t, n, exited.ID, "exit\n")
	waitFor(t, "the exited terminal to be forgotten", func() bool {
		return len(n.TopicTerminals("tpc_close")) == 0
	})
}

// The shell dies with the daemon.
func TestTerminalsDieWithTheirDaemon(t *testing.T) {
	t.Parallel()

	n, _, _ := topicTerminalNode(t, "tpc_daemon")
	term := openTopicTerminal(t, n, "tpc_daemon")
	live, err := n.LiveTerminal(term.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-live.Exited():
	case <-time.After(10 * time.Second):
		t.Fatal("the shell outlived the daemon that started it")
	}
}

// recordingShell writes a script that records the arguments it was called with
// and then sits there like a shell would, so a test can see both which program
// was chosen and how it was invoked.
func recordingShell(t *testing.T, dir, marker string) string {
	t.Helper()

	return recordingShellNamed(t, dir, "shell", marker)
}

// recordingShellNamed is recordingShell under a name of the test's choosing,
// so a directory can stand in for a PATH holding a bash, a zsh, or neither.
func recordingShellNamed(t *testing.T, dir, name, marker string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	executableFile(t, path, "printf '%s\\n' \"$@\" > "+marker+"\nexec cat\n")

	return path
}

// awaitGuestCall is one GuestArgv the node made, or a loud timeout.
func awaitGuestCall(t *testing.T, fake *recordingSandbox) guestArgvCall {
	t.Helper()

	select {
	case call := <-fake.guest:
		return call
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a GuestArgv call")

		return guestArgvCall{}
	}
}

// typeInto puts bytes on a terminal's PTY, which is the only input a shell has.
func typeInto(t *testing.T, n *node.Node, terminalID, input string) {
	t.Helper()

	live, err := n.LiveTerminal(terminalID)
	if err != nil {
		t.Fatalf("LiveTerminal: %v", err)
	}
	if _, err := live.Write([]byte(input)); err != nil {
		t.Fatalf("write to terminal: %v", err)
	}
}

func waitForTerminalScreen(t *testing.T, n *node.Node, terminalID, want string) {
	t.Helper()

	seen := ""
	waitFor(t, "the terminal to show "+want, func() bool {
		live, err := n.LiveTerminal(terminalID)
		if err != nil {
			return false
		}

		attachment := live.Attach()
		seen = attachment.Snapshot().Data
		attachment.Detach()

		return strings.Contains(seen, want)
	})
}

// waitFor polls until something is true, or fails saying what never happened.
// Real processes on real PTYs are the thing under test here, so every assertion
// about one is an assertion about something that has not happened yet.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if done() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("timed out waiting for %s", what)
}
