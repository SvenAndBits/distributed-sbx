package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// terminal is an operator's login shell inside a topic's sandbox.
//
// Held only here. A terminal has no conversation behind it, so there is nothing
// a later daemon could reopen.
type terminal struct {
	protocol.Terminal

	live *pty.Process
	// cleanup gives aggregate topic cleanup removal custody while End runs
	// without n.mu. The reaper leaves the handle reachable for a retry.
	cleanup bool
}

// OpenTerminal starts a login shell in a topic's ready sandbox.
//
// Generation, checkout and the declared guest environment come from the
// topic's preparation; the hub supplies only the shell list and its own guest
// environment. The shell starts in the clone's directory, or the guest home
// for a topic without a checkout. A topic without a ready sandbox is refused:
// a terminal never falls back to a host shell.
func (n *Node) OpenTerminal(command protocol.TerminalOpenCommand) (protocol.TerminalCreationResult, error) {
	topicID := command.TopicID
	n.prepMu.Lock()
	n.mu.Lock()
	// Topic cleanup releases mu while ending its snapshot; no new shell may
	// publish after that snapshot and escape the checked termination.
	forgetting := n.forgetting[topicID]
	n.mu.Unlock()
	preparation := n.prep[topicID]
	var generation uint64
	var checkout string
	ready := preparation != nil && preparation.status == prepReady
	if ready {
		generation, checkout = preparation.generation, preparation.checkout
	}
	n.prepMu.Unlock()
	if forgetting {
		return protocol.TerminalCreationResult{}, fmt.Errorf("%w: topic %s is being forgotten", ErrInvalid, topicID)
	}
	if !ready {
		return protocol.TerminalCreationResult{}, fmt.Errorf("%w: the sandbox for topic %s is not ready", ErrInvalid, topicID)
	}

	// The list is resolved where the shell will run: the guest's own PATH
	// decides, in one exec before the terminal starts, so the launch reported
	// back names what runs and not what was hoped for.
	shell, err := n.guestShell(topicID, generation, command.Shells)
	if err != nil {
		return protocol.TerminalCreationResult{}, fmt.Errorf("select terminal shell: %w", err)
	}
	argv, err := n.guestArgvIn(topicID, generation,
		append([]string{shell.Executable}, shell.Args...), guestWorkDir(checkout), checkout, command.GuestEnv)
	if err != nil {
		return protocol.TerminalCreationResult{}, fmt.Errorf("open terminal: %w", err)
	}

	id := newID(protocol.TerminalIDPrefix)
	env := n.terminalEnviron()
	vaultEpoch, err := n.vaultLaunchEpoch(n.lifecycleCtx, topicID)
	if err != nil {
		return protocol.TerminalCreationResult{}, fmt.Errorf("observe sandbox cloud access: %w", err)
	}
	// Idle stop and lifecycle actions take prepMu before touching the VM. Hold
	// it from the final readiness check through process publication: either
	// this shell belongs to the ready environment or the lifecycle action wins
	// before it starts.
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	if n.prep[topicID] != preparation || preparation.status != prepReady {
		return protocol.TerminalCreationResult{}, fmt.Errorf("%w: the sandbox for topic %s is not ready", ErrInvalid, topicID)
	}
	credential, err := n.vaultCredentialLocked(preparation, vaultEpoch)
	if err != nil {
		return protocol.TerminalCreationResult{}, err
	}
	env = setEnviron(env, VaultTokenEnv, credential)
	env = setEnviron(env, MCPTokenEnv, preparation.mcpCredential)
	live, err := pty.Start(pty.Spec{
		CgroupFD: n.workloadCgroupFD(),
		Argv:     argv,
		// The wrapper is a host process; the guest directory travels on its
		// command line. Empty inherits the daemon's directory.
		Cwd:  checkout,
		Env:  env,
		Cols: n.cfg.Cols,
		Rows: n.cfg.Rows,
	})
	if err != nil {
		return protocol.TerminalCreationResult{}, fmt.Errorf("open terminal: %w", err)
	}
	n.setWorkloadOOMScore(live)

	term := &terminal{
		Terminal: protocol.Terminal{ID: id, TopicID: topicID, CreatedAt: time.Now().UTC()},
		live:     live,
	}
	n.mu.Lock()
	// The topic may have started being forgotten while the shell was starting.
	// Nothing would then end this shell, so it ends here.
	if n.forgetting[topicID] {
		n.mu.Unlock()
		return protocol.TerminalCreationResult{}, errors.Join(
			fmt.Errorf("%w: topic %s is being forgotten", ErrInvalid, topicID), live.End())
	}
	n.terminals[term.ID] = term
	n.mu.Unlock()

	n.watchers.Add(1)
	go n.reap(term.ID, live)

	return protocol.TerminalCreationResult{
		ID: term.ID, TopicID: topicID, CreatedAt: term.CreatedAt,
		Launch: protocol.TerminalLaunch{Shell: shell, Path: environValue(env, "PATH")},
	}, nil
}

// reap forgets a terminal once its shell has gone.
//
// An operator who types `exit` has closed that tab, and nothing else is going
// to say so. A shell has nothing behind it, so the row goes with the process —
// otherwise the tab bar would fill up with tabs that attach to a PTY nobody is
// on the other end of.
//
// It joins the node's watcher wait group, so Close still returns
// only once nothing is left writing to this node.
func (n *Node) reap(id string, live *pty.Process) {
	defer n.watchers.Done()

	<-live.Exited()

	n.mu.Lock()
	defer n.mu.Unlock()

	if term := n.terminals[id]; term != nil && term.cleanup {
		return
	}
	// Already gone if CloseTerminal got here first, which is ordinary rather
	// than a race to defend against: both take this lock.
	delete(n.terminals, id)
}

// LiveTerminal is the process behind a terminal, for attaching to.
func (n *Node) LiveTerminal(id string) (*pty.Process, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	term, ok := n.terminals[id]
	if !ok {
		return nil, fmt.Errorf("terminal %s: %w", id, ErrNotFound)
	}

	return term.live, nil
}

// TerminalTrouble is a close that stopped short: why, and which processes it is
// about.
//
// One type for all three kinds, because the layer above does one thing with
// them — hands them to the operator — and the kind is what it draws
// differently.
type TerminalTrouble struct {
	Kind      protocol.TerminalTroubleKind
	Processes []protocol.TerminalProcess

	// Err is what went wrong, for the two kinds where something did. Nil for
	// the guard: declining to kill a shell that is busy is not a failure.
	Err error
}

func (t *TerminalTrouble) Error() string {
	if t.Err != nil {
		return t.Err.Error()
	}

	return fmt.Sprintf("%d process(es) are running in this terminal", len(t.Processes))
}

func (t *TerminalTrouble) Unwrap() error { return t.Err }

// CloseTerminal ends a terminal and forgets it.
//
// Ending and forgetting are one act: a terminal's record does not outlive its
// process because there is nothing to come back to.
//
// Unforced, this refuses a shell with private work running under it and says
// what will end. Shared server subtrees are preserved and do not require force.
// A build or an ssh session
// is not a thing to lose to a click on a control the size of a full stop. The
// refusal carries the same read the operator is then shown, so the list they
// answer about is one round trip old rather than one dialog old.
func (n *Node) CloseTerminal(id string, force bool) error {
	n.mu.Lock()
	term, ok := n.terminals[id]
	n.mu.Unlock()
	if !ok {
		return fmt.Errorf("terminal %s: %w", id, ErrNotFound)
	}

	if !force {
		// Outside the lock, like the End below: reading the tree runs `ps` over
		// every process on the machine, and this node's mutex is what every
		// attention report on it waits for.
		tree, err := term.live.PrivateTree()
		if err != nil {
			// The same failure the forced path reports, and the same word for
			// it: the process table could not be read, so nothing was signalled
			// and this is the one thing here worth trying again. Two names for
			// it would mean the app offering that retry on one route and not
			// the other, for a machine in exactly the same state.
			return &TerminalTrouble{
				Kind: protocol.TerminalUnsignalled,
				Err:  fmt.Errorf("read the processes in terminal %s: %w", id, err),
			}
		}

		// Without the root, which is the shell itself: that is what the operator
		// is closing, not what they are being warned about.
		if under := descendantsOf(tree); len(under) > 0 {
			return &TerminalTrouble{Kind: protocol.TerminalBusy, Processes: under}
		}
	}

	// Ended before it is forgotten, and forgotten only once that worked. The
	// other order was here first, and it loses a terminal on the one failure
	// that leaves the shell running: a process table this daemon could not read
	// means nothing was signalled, and a row deleted anyway is a live shell that
	// nothing on the machine can name, show, or close a second time. Where the
	// shell really did die, reap takes the row out without help from here.
	if err := term.live.End(); err != nil {
		return closeTrouble(id, err)
	}

	n.mu.Lock()
	delete(n.terminals, id)
	n.mu.Unlock()

	return nil
}

// closeTrouble says which kind of failure a close ran into, for the operator
// who has to decide what to do about it.
func closeTrouble(id string, err error) error {
	wrapped := fmt.Errorf("close terminal %s: %w", id, err)

	if errors.Is(err, pty.ErrUnsignalled) {
		return &TerminalTrouble{Kind: protocol.TerminalUnsignalled, Err: wrapped}
	}

	var survived *pty.SurvivorsError
	if errors.As(err, &survived) {
		return &TerminalTrouble{
			Kind:      protocol.TerminalSurvivors,
			Processes: processes(survived.Survivors),
			Err:       wrapped,
		}
	}

	// Anything else is the shell being killed and this daemon not seeing it
	// reaped inside its patience. Nothing here can tell an operator what to do
	// about that, so it goes up as itself.
	return wrapped
}

// descendantsOf is a tree without the shell at the root of it.
func descendantsOf(tree []pty.Proc) []protocol.TerminalProcess {
	if len(tree) == 0 {
		return nil
	}

	return processes(tree[1:])
}

// processes is what this API says about a list of them.
func processes(procs []pty.Proc) []protocol.TerminalProcess {
	found := make([]protocol.TerminalProcess, 0, len(procs))
	for _, one := range procs {
		found = append(found, protocol.TerminalProcess{
			PID:     one.PID,
			PPID:    one.PPID,
			Command: shorten(one.Command, protocol.CommandMost),
		})
	}

	return found
}

// TopicTerminals lists the terminals open in a topic, oldest first.
func (n *Node) TopicTerminals(topicID string) []protocol.Terminal {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.terminalsLocked(func(term *terminal) bool { return term.TopicID == topicID })
}

// Terminals lists every open terminal, oldest first, for the hub's overview.
func (n *Node) Terminals() []protocol.Terminal {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.terminalsLocked(func(*terminal) bool { return true })
}

// terminalsLocked lists the terminals that match, oldest first. The caller
// holds mu.
func (n *Node) terminalsLocked(match func(*terminal) bool) []protocol.Terminal {
	found := []protocol.Terminal{}
	for _, term := range n.terminals {
		if !match(term) {
			continue
		}

		// The title as it stands, capped. It is read here rather than recorded
		// as it arrives because it is a property of the screen.
		described := term.Terminal
		described.Title = shorten(term.live.Title(), protocol.TitleMost)
		found = append(found, described)
	}

	slices.SortFunc(found, func(a, b protocol.Terminal) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}

		return strings.Compare(a.ID, b.ID)
	})

	return found
}

// topicTerminalsLocked is every terminal of a topic, for the lifecycle paths
// that end them. The caller holds mu.
func (n *Node) topicTerminalsLocked(topicID string) []*terminal {
	found := []*terminal{}
	for _, term := range n.terminals {
		if term.TopicID == topicID {
			found = append(found, term)
		}
	}
	slices.SortFunc(found, func(a, b *terminal) int { return strings.Compare(a.ID, b.ID) })

	return found
}

// guestShell resolves the hub's shell list inside the topic's VM. One exec
// runs a POSIX script over the list's programs — `command -v` for a predefined
// name, an executable check for a custom path — and prints the index and the
// absolute path of the first hit, so the arguments the terminal runs with are
// the entry's own. A VM that is not ready is refused the way every guest
// operation is; a list with nothing executable in the guest fails the open
// with the guest's words, which for a list ending in sh means an image with
// no /bin/sh on its login PATH.
func (n *Node) guestShell(topicID string, generation uint64, list protocol.ShellList) (protocol.ShellCommand, error) {
	manager, _, _, _, _, _, _ := n.sandboxManager()
	if manager == nil {
		return protocol.ShellCommand{}, fmt.Errorf("%w: the sandbox for this topic is not ready", ErrInvalid)
	}
	guest, ready := manager.GuestShell(topicID, generation)
	if !ready {
		// No VM, no shell, and never one on the host instead.
		return protocol.ShellCommand{}, fmt.Errorf("%w: the sandbox for this topic is not ready", ErrInvalid)
	}
	candidates := shellCandidates(list)
	ctx, cancel := context.WithTimeout(n.lifecycleCtx, guestShellTimeout)
	defer cancel()
	stdout, stderr, status, err := guest.Run(ctx, vm.ResolveShellScript(candidates), "/", nil)
	if err != nil {
		return protocol.ShellCommand{}, fmt.Errorf("resolve the shell in the guest: %w", err)
	}
	if status != 0 {
		return protocol.ShellCommand{}, fmt.Errorf("no shell in the list is executable in the guest: %s", strings.TrimSpace(stderr))
	}
	index, executable, found := strings.Cut(strings.TrimSpace(stdout), " ")
	which, convErr := strconv.Atoi(index)
	if !found || convErr != nil || which < 0 || which >= len(candidates) || !strings.HasPrefix(executable, "/") {
		return protocol.ShellCommand{}, fmt.Errorf("the guest named no shell: %q", stdout)
	}
	return protocol.ShellCommand{Executable: executable, Args: slices.Clone(candidates[which].Args)}, nil
}

// guestWorkDir is where a terminal or SSH session in the topic starts, relative
// to the guest user's home: the clone's own directory, the same derivation the
// file API uses, or the home itself when the topic has no checkout.
func guestWorkDir(checkout string) string {
	if checkout == "" {
		return "."
	}
	return filepath.Base(checkout)
}

// guestShellTimeout bounds the resolution exec: a guest that cannot answer
// `command -v` in this long is not one a terminal should wait on.
const guestShellTimeout = 15 * time.Second

// terminalEnviron is the environment a terminal's guest wrapper runs in.
//
// The daemon's own, whole: a terminal is the operator at their own shell. The
// wrapper forwards only TERM, COLORTERM, the endpoint, the process-attribution
// marker and the topic's Vault and MCP bearers into the guest, which
// OpenTerminal sets.
func (n *Node) terminalEnviron() []string {
	env := slices.Clone(n.cfg.Env)
	if env == nil {
		env = os.Environ()
	}

	env = setEnviron(env, "TERM", terminalType)
	env = setEnviron(env, "COLORTERM", terminalColorType)
	env = setEnviron(env, "DISTRIBUTED_ENDPOINT", n.cfg.Endpoint)
	env = setEnviron(env, VaultTokenEnv, "")
	env = setEnviron(env, MCPTokenEnv, "")

	return terminalLocale(env)
}

func setEnviron(env []string, key, value string) []string {
	entry := key + "=" + value
	named := func(e string) bool { name, _, _ := strings.Cut(e, "="); return name == key }
	if at := slices.IndexFunc(env, named); at >= 0 {
		env[at] = entry

		return env
	}

	return append(env, entry)
}

// environValue reads one variable out of an environment slice.
func environValue(env []string, want string) string {
	for _, entry := range env {
		if name, value, ok := strings.Cut(entry, "="); ok && name == want {
			return value
		}
	}

	return ""
}

// shorten cuts a string to a byte budget on a rune boundary.
//
// A title is whatever a program wrote in an OSC sequence, so nothing says it is
// ASCII and nothing says it is short. Slicing bytes would leave half a
// character at the end, which reaches the browser as a replacement glyph once
// encoding/json has dealt with the invalid UTF-8 — the same reason a reason is
// cut this way.
func shorten(s string, most int) string {
	if len(s) <= most {
		return s
	}

	cut := most
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}

	return s[:cut]
}

// shellCandidates flattens the enabled entries of a list into the programs to
// try, in order: one per predefined kind, one per custom path.
func shellCandidates(list protocol.ShellList) []protocol.ShellCommand {
	var candidates []protocol.ShellCommand
	for _, entry := range list.Entries {
		if !entry.Enabled {
			continue
		}
		switch entry.Kind {
		case protocol.ShellSh:
			// The floor is the one path POSIX requires to exist, not a name
			// on a PATH that a node or an image may have narrowed.
			candidates = append(candidates, protocol.ShellCommand{Executable: "/bin/sh", Args: []string{"-l"}})
			continue
		case protocol.ShellCustom:
		default:
			candidates = append(candidates, protocol.ShellCommand{Executable: string(entry.Kind), Args: []string{"-l"}})
			continue
		}
		for _, path := range entry.Paths {
			candidates = append(candidates, protocol.ShellCommand{Executable: path, Args: slices.Clone(entry.Args)})
		}
	}
	return candidates
}
