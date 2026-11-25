package vm

import (
	"fmt"
	"io"
	"maps"
	"slices"
)

// The guest PTY wrapper. A sandboxed terminal's argv is not the shell — it is
// this wrapper, and the shell runs inside the topic's VM on a guest TTY. To
// everything above pty.Process (the VT emulator, the fan-out, the attach socket,
// the web app) the wrapper is just a program on a PTY drawing bytes; none of it
// knows the terminal is sandboxed. The wrapper's whole job is to be transparent,
// which is a contract of four properties, and terminal fidelity depends on all
// four:
//
//  1. stdin/stdout passthrough between the host PTY and the guest TTY.
//  2. winsize propagation: a host resize reaches the guest TTY, so the program
//     inside sees the right dimensions.
//  3. signal forwarding: ctrl-c reaches the guest process, not the wrapper. This
//     falls out of (1) done honestly — the wrapper puts the host terminal in raw
//     mode and forwards every byte, so the ^C byte lands on the guest TTY whose
//     own line discipline raises SIGINT in the guest, exactly as a real terminal
//     would. The wrapper never interprets it.
//  4. exit code = guest exit code: the wrapper exits with the guest process's
//     status, which is what the node's exited/attach-restart logic reads. A
//     guest exec that never ran has no status to carry, and the wrapper fails
//     with the runtime's reason instead.
//
// The guest side is the microsandbox SDK's own TTY-backed exec: it gives an
// interactive PTY in the guest with stdin, streamed stdout, a Resize for (2) and
// a real exit code for (4). No guest-side relay binary is needed — see
// wrapper_vm.go for the adapter onto it. This file is the part that has no SDK
// in it: the plumbing between a host terminal and a GuestSession, split out so it
// builds and tests without CGO.

// WrapperVerb is the hidden distributed-node subcommand the wrapper runs as. The
// node re-invokes its own binary as this verb for a sandboxed terminal, and the
// verb connects to the topic's VM and runs the shell inside it.
const WrapperVerb = "run-in-sandbox"

// WrapperRuntime is the host executor's runtime selection, captured before it
// creates any VMs. These paths configure only the host wrapper, never GuestEnv.
type WrapperRuntime struct {
	Dir, Home, FFI, MSB, Libkrunfw string
}

// WrapperArgv is the argv that runs adapterArgv inside a topic's VM on a guest
// TTY: the node's own executable, the hidden wrapper verb, the sandbox to run in,
// the guest working directory and the node endpoint the guest can reach, then the
// harness argv after a `--`.
//
// exe is the host node binary (os.Executable); the wrapper is the same program
// re-invoked, so a sandboxed terminal needs nothing on the machine the node did
// not already ship. guestCwd is where the shell runs inside the guest — the
// clone's directory, not the host checkout path. endpoint is the guest-reachable
// node address the wrapper hands the harness as DISTRIBUTED_ENDPOINT: the host's
// loopback address is the guest's own inside the VM, so the node passes the
// runtime's host alias and its guest-facing listener's port here rather than
// letting the guest inherit the host's endpoint.
// runtime is the executor's captured host selection. Its dedicated options are
// separate from declared guest environment and survive harness filtering or a
// terminal-supplied override of a runtime environment variable.
// declared is the topic's declared environment — `env.vars` and `env.files`
// merged, plus one placeholder per name in `secrets.allow`. It travels on the
// command line, which is only safe because of what it is: the config contract
// calls `env.vars` and `env.files` plaintext and non-secret, and a static
// secret's real value is never here — the guest holds a placeholder, and the
// runtime swaps it in on the wire. Nothing on this argv is worth reading out of
// `ps`.
func WrapperArgv(exe, sandbox, guestCwd, endpoint string, runtime WrapperRuntime, declared map[string]string, adapterArgv []string) []string {
	argv := []string{
		exe, WrapperVerb,
		"--runtime-dir", runtime.Dir, "--runtime-home", runtime.Home,
		"--runtime-ffi", runtime.FFI, "--runtime-msb", runtime.MSB, "--runtime-libkrunfw", runtime.Libkrunfw,
		"--sandbox", sandbox, "--cwd", guestCwd, "--endpoint", endpoint,
	}
	// Sorted, so one topic's wrapper argv is the same list every spawn: a
	// reported launch, a log line and a test all read one order.
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		argv = append(argv, "--env", name+"="+declared[name])
	}
	return append(append(argv, "--"), adapterArgv...)
}

// GuestGitHubTokenPlaceholder is the value the guest session holds for gh and
// git's GitHub access. It is a placeholder rather than the real per-repo PAT by
// design: the VM only ever holds a sentinel, and no real credential ever rests
// in the VM's environment. Whether the sentinel is worth anything is the
// project's explicit github grant to decide — granted, the runtime registers
// the PAT behind this exact string (ServiceSecret) and substitutes it on the
// wire toward the approved hosts; ungranted, the variable exists and works
// nowhere.
const GuestGitHubTokenPlaceholder = "distributed-github-token-placeholder"

// GuestGitLabTokenPlaceholder authorizes API calls only with an explicit gitlab
// service grant. It is deliberately separate from the random initial-clone token.
const GuestGitLabTokenPlaceholder = "distributed-gitlab-token-placeholder"

// GuestEnv is the environment a terminal's guest process runs with: the
// deliberate, minimal set the guest needs, composed fresh rather than inherited
// from the host wrapper. The wrapper's environment carries the node's whole
// machine view — the loopback endpoint the guest cannot reach and the node id —
// and none of it belongs in an untrusted VM. So the wrapper hands the guest
// exactly this:
//
//   - DISTRIBUTED_ENDPOINT: the guest-reachable node address (endpoint), not the
//     host loopback. The guest tools dial it.
//   - DISTRIBUTED_VAULT_TOKEN: the topic's ephemeral cloud capability.
//   - DISTRIBUTED_MCP_TOKEN: the topic's hub MCP credential.
//   - TERM: the terminal the node emulates, so the harness draws correctly.
//   - GH_TOKEN: the placeholder above, for gh and git.
//   - BROWSER, GH_BROWSER, npm_config_browser: the mounted browser launch helper.
//
// …and, on top of that, the topic's own declared environment: `env.vars` and
// `env.files` as the real plaintext values the config contract says they are,
// and one placeholder per name in `secrets.allow` — never a static secret's
// value, which stays on the host and is substituted on the wire.
//
// The node's owned variables are applied last and win, and winning includes being
// absent: an empty token *deletes* the name a project declared.
// COLORTERM rides with TERM because the terminal a guest draws on is the node's
// emulated one, and a guest that only heard TERM would announce 256 colours to
// a true-colour screen.
// A declared name that is not node-owned reaches the guest exactly as written.
// RunGuestSession normalizes
// character handling after combining these declarations with the image's locale.
//
// PATH is deliberately not set: WithExecEnv adds to the guest's own login
// environment rather than replacing it, so the image's PATH survives.
// Preparation links distributed-vault into
// /usr/local/bin so login shells can find it after rebuilding their PATH.
func GuestEnv(endpoint, vaultToken, mcpToken, term, colorTerm string, declared map[string]string) map[string]string {
	env := make(map[string]string, len(declared)+10)
	maps.Copy(env, declared)
	env["DISTRIBUTED_ENDPOINT"] = endpoint
	for _, name := range []string{"BROWSER", "GH_BROWSER", "npm_config_browser"} {
		env[name] = LayerBrowser
	}
	env["GH_TOKEN"] = GuestGitHubTokenPlaceholder
	env["SSH_AUTH_SOCK"] = SSHSocket
	set := func(name, value string) {
		if value == "" {
			// Unset, not "set to nothing" — and not the project's value either.
			delete(env, name)
			return
		}
		env[name] = value
	}
	// Project declarations cannot replace the topic's credentials.
	set("DISTRIBUTED_VAULT_TOKEN", vaultToken)
	set("DISTRIBUTED_MCP_TOKEN", mcpToken)
	set("TERM", term)
	set("COLORTERM", colorTerm)
	return env
}

// GuestSession is the guest-side interactive exec the wrapper drives. The real
// implementation (wrapper_vm.go) wraps a microsandbox ExecHandle; a test fake
// stands in for it where a real VM is out of reach.
//
// Output is a single stream the wrapper drains; the guest's exit code is final
// once it closes, read through ExitCode — unless Err reports the stream ended in
// a failure instead of an exit, in which case there is no exit code to have.
// Resize, Kill and Err are safe to call concurrently with draining Output.
type GuestSession interface {
	// Stdin is the guest process's standard input. The wrapper forwards every
	// host byte here unaltered — that is properties (1) and (3).
	Stdin() io.WriteCloser
	// Output yields the guest's stdout and stderr as it arrives, then closes
	// once the guest process has exited — or, if the stream failed instead of
	// the process exiting, once Err has been recorded.
	Output() <-chan []byte
	// Resize sets the guest TTY window size — property (2).
	Resize(rows, cols uint16) error
	// Kill terminates the guest process. The wrapper calls it when the host
	// terminal goes away, so a torn-down PTY does not leave a guest exec running
	// in the VM.
	Kill() error
	// ExitCode is the guest process's exit status. It is only meaningful once
	// Output has closed and Err is nil — property (4).
	ExitCode() int
	// Err is the failure that ended the guest's event stream — the exec never
	// started, or the stream broke — or nil if the guest process ran and exited.
	// A waiter may read it while Output is still open: non-nil means no further
	// output is coming, so a caller polling the screen fails with the runtime's
	// own words instead of waiting out a timeout.
	Err() error
	// Close releases the guest exec's resources. It does not itself terminate the
	// guest; Kill does that.
	Close() error
}

// pump wires a host terminal to a guest exec and returns the guest's exit
// code when the guest exits.
//
//   - in is the host PTY read side (operator keystrokes); every byte is forwarded
//     to the guest verbatim.
//   - out is the host PTY write side; the guest's output is drawn to it.
//   - size reports the host terminal's current dimensions, queried at the start
//     and again on every winch tick.
//   - winch ticks whenever the host terminal is resized.
//
// It returns when the guest process exits (Output closes). If the host input
// ends first — the PTY was torn down — the guest is killed so it does not leak,
// and pump returns once Output closes in response.
//
// A guest whose exec stream failed has no exit code, and pump returns that
// failure as its error: a sandboxed terminal that could not be started says why,
// where it used to end with an unexplained status and a blank screen.
func pump(
	in io.Reader,
	out io.Writer,
	size func() (rows, cols uint16),
	winch <-chan struct{},
	guest GuestSession,
) (int, error) {
	if rows, cols := size(); rows != 0 && cols != 0 {
		_ = guest.Resize(rows, cols)
	}

	go func() {
		for range winch {
			if rows, cols := size(); rows != 0 && cols != 0 {
				_ = guest.Resize(rows, cols)
			}
		}
	}()

	go func() {
		// Passthrough, host → guest. This is the whole of signal forwarding: the
		// ^C byte rides this copy to the guest TTY, which raises SIGINT there.
		_, _ = io.Copy(guest.Stdin(), in)
		_ = guest.Stdin().Close()
		// The host terminal is gone; do not leave the guest exec running.
		_ = guest.Kill()
	}()

	for chunk := range guest.Output() {
		if _, err := out.Write(chunk); err != nil {
			return 0, fmt.Errorf("pty wrapper: draw guest output: %w", err)
		}
	}

	if err := guest.Err(); err != nil {
		return 0, fmt.Errorf("pty wrapper: %w", err)
	}
	return guest.ExitCode(), nil
}
