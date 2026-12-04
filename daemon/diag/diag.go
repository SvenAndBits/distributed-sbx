// Package diag publishes ordinary node facts and a separate owner-only context
// exchange explicitly requested for optional OpenCode setup.
//
// It exists because two of those facts are otherwise unobtainable. Whether the
// daemon is running is a question for the process table. Which address it bound
// is a question for the socket table. What it was configured with is in its
// environment file. But whether it is actually connected to its hub, and why it
// is not, lives inside `hublink.Link`'s retry loop and has until now only ever
// been said in a log line — which is exactly the fact somebody wants when a node
// is up and nothing is working.
//
// **This is not the node's API.** The API on the loopback port is opened by a
// bearer token the hub holds and nobody on this machine has, and it stays that
// way: it lists terminals, opens them with the machine's environment in
// them, and reads and writes arbitrary files. Nothing here can do any of that.
// Ordinary diagnostics serve one document, on one socket, and every field in it is
// something an operator standing at the machine could work out for themselves
// given long enough with `systemctl`, `ss` and the daemon's log. The separate,
// explicit OpenCode setup POST is secret-bearing and never part of that document.
//
// A Unix socket rather than a port, and that is the whole of the access control:
// the file belongs to the user the daemon runs as, and the filesystem decides
// who may open it. A system-scope node's socket is readable by root and by that
// daemon's own user, and not by every account with a shell on the machine — which
// an unauthenticated loopback route would have been, and which is a poor trade
// for a hub URL and a connection error. It also means the two scopes cannot be
// confused: each daemon's socket is under its own home, so two of them running
// at once is two files, and the doctor sees both rather than inferring it.
package diag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// SocketName is the socket's filename. It sits beside the credential, because
// that directory is already the one place per scope that belongs to this daemon
// and to no other — and, more usefully, because the daemon creates it at
// startup whatever it has been configured to be.
const SocketName = "node-diagnostics.sock"

// SocketEnv names a socket outright, instead of the one beside the credential.
//
// The daemon reads it from its own environment, which for a packaged node is
// its unit's environment file. The doctor reads it from that same file rather
// than from whatever the operator's shell happens to have — see
// `doctor.Machine.diagnosticSocket`, which is why this constant is exported
// and why `SocketPath` below is the daemon's resolution and not a shared one.
const SocketEnv = "DISTRIBUTED_DIAG_SOCKET"

// Report is everything this socket says.
//
// Deliberately short, and every field is here because a check needs it:
// identity and version to compare with what a hub last heard, the listener to
// compare with what the configuration names, and the connection to answer the
// question nothing else on the machine can.
//
// It is not `protocol`. Nothing here crosses the wire between a node and a hub,
// so it is not part of that contract and does not change with it — this is a
// local document read by a local program.
type Report struct {
	// NodeID is what the hub calls this node, empty on a node that has never
	// been claimed.
	NodeID string `json:"nodeId,omitempty"`

	// InstanceID identifies this daemon process across reconnects. A node
	// restarting in a loop gets a new one each time, so this beside StartedAt
	// is what tells a restart loop from a daemon that has been up for a week.
	InstanceID string `json:"instanceId"`

	// Version is the daemon build, as the binary reports it.
	Version string `json:"version"`

	// StartedAt is when this process came up.
	StartedAt time.Time `json:"startedAt"`

	// Listener is the address the API is actually bound to, which is not
	// necessarily the address the configuration asked for: a node told
	// `127.0.0.1:0` binds a port the operator never named.
	Listener string `json:"listener"`

	// Hub is the enrollment endpoint this node dials, empty on a node with no
	// hub, which is a node waiting to be claimed rather than a broken one.
	Hub string `json:"hub,omitempty"`

	// Connection is what the link to that hub is doing.
	Connection hublink.Connection `json:"connection"`

	// Sandbox is whether this node can boot a sandboxed topic, probed when the
	// report is read, with the same probe the hub's capability poll runs: the
	// doctor reads what the daemon can do as the user it actually runs as.
	Sandbox protocol.SandboxCapability `json:"sandbox"`

	// ClaudeKeychain is a fresh shared-tool read in this daemon's account,
	// profile and security session. Nil on platforms without native Keychain.
	ClaudeKeychain *ClaudeAccess `json:"claudeKeychain,omitempty"`
}

// Server publishes ordinary reports and the separate explicit setup exchange on
// the same owner-only Unix socket.
//
// Facts is called per request rather than captured once: a report that was true
// when the daemon started is the failure this whole package exists to correct.
type Server struct {
	// Path is the socket. Its directory must already exist — the daemon's home
	// is made by whatever installed the daemon, and a diagnostic surface is not
	// a good enough reason for a daemon to start creating directories.
	Path string

	// Facts answers what to report, now.
	Facts func() Report
	// Listening is an optional notification after bind/listen and permissions
	// are complete. The socket file alone can appear before listen succeeds.
	Listening func()
}

// Serve listens and answers until the context ends.
//
// The socket is removed on the way out, and a stale one left by a daemon that
// was killed is removed on the way in. That second one is not a fallback: a
// Unix socket is a file, a process that died with SIGKILL leaves it behind, and
// bind on an existing path fails — so a node that crashed once would never
// serve this again.
func (s *Server) Serve(ctx context.Context) error {
	if err := s.clear(); err != nil {
		return err
	}

	var config net.ListenConfig

	listener, err := config.Listen(ctx, "unix", s.Path)
	if err != nil {
		return fmt.Errorf("diag: listen on %s: %w", s.Path, err)
	}

	// The permission is the access control, so it is set explicitly rather than
	// left to whatever umask the daemon inherited from its unit or its shell.
	//
	// The owner alone, as the OAuth grant broker's socket beside it already
	// does. The directory this sits in is 0700, so a group bit buys nothing
	// today; setting one anyway would be a permission granted on the assumption
	// that the directory stays as it is.
	if err := os.Chmod(s.Path, 0o600); err != nil {
		_ = listener.Close()

		return fmt.Errorf("diag: set the mode of %s: %w", s.Path, err)
	}

	if s.Listening != nil {
		s.Listening()
	}
	server := &http.Server{
		Handler:           http.HandlerFunc(s.answer),
		ReadHeaderTimeout: 5 * time.Second,
	}

	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		// Close rather than Shutdown: nothing here streams, every answer is one
		// short document, and a diagnostic surface must not be able to hold a
		// daemon open on the way down.
		_ = server.Close()
		close(done)
	}()

	err = server.Serve(listener)
	<-done
	_ = s.clear()

	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("diag: serve %s: %w", s.Path, err)
	}

	return nil
}

// answer reports the node's facts.
func (s *Server) answer(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(s.Facts()); err != nil {
		// Nothing to do about it and nowhere to say it: the client has gone.
		return
	}
}

// clear removes a stale socket left at this path.
//
// A socket and nothing else. This runs before bind, so it exists to clear what
// a daemon killed with SIGKILL left behind — and `DISTRIBUTED_DIAG_SOCKET`
// mistyped onto a real file must not make the daemon delete it on the way past.
func (s *Server) clear() error {
	info, err := os.Stat(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("diag: look at %s: %w", s.Path, err)
	}

	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("diag: %s is not a socket, so it is not this daemon's to remove", s.Path)
	}

	if err := os.Remove(s.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("diag: clear %s: %w", s.Path, err)
	}

	return nil
}

// SocketPath is where a node serves this, given the directory it keeps its
// credential in. Empty means the socket cannot be placed and the node serves
// none.
//
// The credential's directory rather than the daemon's home, and the difference
// matters: `DISTRIBUTED_CREDENTIALS` moves the credential anywhere the operator
// likes, and the daemon creates whatever directory that names at startup. A
// socket derived from the home instead would be asked to bind inside a
// directory nothing had made — the daemon would log a failure and carry on, and
// the doctor would then report a perfectly healthy node as not running.
// This is the daemon's own resolution: os.Getenv here is the daemon's
// environment. Anything else asking where a node's socket is has to read that
// node's environment rather than call this.
func SocketPath(stateDir string) string {
	if named := os.Getenv(SocketEnv); named != "" {
		return named
	}
	if stateDir == "" {
		return ""
	}

	return filepath.Join(stateDir, SocketName)
}
