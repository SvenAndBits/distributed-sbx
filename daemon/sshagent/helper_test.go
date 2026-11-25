//go:build linux || darwin

package sshagent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	wirebinary "encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func buildHelper(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "distributed-ssh-agent")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", path, "../cmd/distributed-ssh-agent")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build this checkout's helper: %v\n%s", err, out)
	}
	return path
}

func runtimeDirectory(t *testing.T) string {
	t.Helper()
	// t.TempDir includes the full subtest name, which can exhaust the Unix
	// socket path limit before the helper completes its readiness handshake.
	dir, err := os.MkdirTemp(os.Getenv("GOTMPDIR"), "ssh-agent-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return filepath.Join(dir, "run")
}

type helperProcess struct {
	cmd    *exec.Cmd
	output bytes.Buffer
	stderr bytes.Buffer
	port   string
	exited chan struct{}
	err    error
}

func launchHelper(t *testing.T, binary, dir string) *helperProcess {
	t.Helper()
	p := &helperProcess{cmd: exec.CommandContext(t.Context(), binary, "--runtime-dir", dir), exited: make(chan struct{})}
	out, err := p.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p.cmd.Stderr = &p.stderr
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReaderSize(out, MaxAnnouncement)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("announcement: %v", err)
	}
	p.output.WriteString(line)
	if len(line) > MaxAnnouncement || !strings.HasPrefix(line, AnnouncementPrefix) {
		t.Fatalf("invalid announcement %q", line)
	}
	p.port = strings.TrimSpace(strings.TrimPrefix(line, AnnouncementPrefix))
	go func() {
		_, copyErr := io.Copy(&p.output, reader)
		p.err = errors.Join(copyErr, p.cmd.Wait())
		close(p.exited)
	}()
	t.Cleanup(func() {
		select {
		case <-p.exited:
		default:
			if err := p.cmd.Process.Kill(); err != nil {
				t.Error(err)
			}
			<-p.exited
		}
	})
	return p
}

func (p *helperProcess) wait(t *testing.T, success bool) {
	t.Helper()
	select {
	case <-p.exited:
	case <-time.After(2 * time.Second):
		t.Fatal("helper did not exit independently of TCP close")
	}
	if success && p.err != nil {
		t.Fatalf("helper failed: %v: %s", p.err, p.stderr.String())
	}
}

func connectHelper(t *testing.T, p *helperProcess, apply func(context.Context) error) net.Conn {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: HandshakeTimeout}).DialContext(t.Context(), "tcp4", net.JoinHostPort("127.0.0.1", p.port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeTest(t, conn) })
	if err := ConnectBroker(t.Context(), conn, apply); err != nil {
		t.Fatal(err)
	}
	return conn
}

func clientAt(t *testing.T, dir string) net.Conn {
	t.Helper()
	c, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "unix", filepath.Join(dir, SocketName))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetDeadline(time.Now().Add(2 * ExchangeTimeout)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeTest(t, c) })
	return c
}

// fixtureSigner is the only key custody in this test: a real host-side Unix
// agent. The guest helper binary contains no fixture signer or private key.
func fixtureSigner(t *testing.T) (Handler, []ssh.PublicKey) {
	t.Helper()
	ring := agent.NewKeyring()
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if err := ring.Add(agent.AddedKey{PrivateKey: ed}); err != nil {
		t.Fatal(err)
	}
	if err := ring.Add(agent.AddedKey{PrivateKey: rsaKey}); err != nil {
		t.Fatal(err)
	}
	keys, err := ring.List()
	if err != nil {
		t.Fatal(err)
	}
	public := make([]ssh.PublicKey, 0, len(keys))
	for _, key := range keys {
		parsed, err := ssh.ParsePublicKey(key.Blob)
		if err != nil {
			t.Fatal(err)
		}
		public = append(public, parsed)
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(t.TempDir(), "signer.sock"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := listener.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			// One request per connection; agent.ServeAgent exits when our client closes.
			if err := agent.ServeAgent(ring, c); err != nil && !errors.Is(err, io.EOF) {
				t.Error(err)
			}
			if err := c.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
		<-done
	})
	return func(ctx context.Context, p []byte) ([]byte, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, "unix", listener.Addr().String())
		if err != nil {
			return nil, err
		}
		defer closeTest(t, c)
		deadline, _ := ctx.Deadline()
		if err := c.SetDeadline(deadline); err != nil {
			return nil, err
		}
		if err := WriteFrame(c, p); err != nil {
			return nil, err
		}
		return ReadFrame(c)
	}, public
}

func TestHelperRealProcess(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Fatal("proof requires a non-root effective user")
	}
	binary := buildHelper(t)
	handle, keys := fixtureSigner(t)
	ok := func(context.Context) error { return nil }
	t.Run("sign-concurrent-fragmented-and-readiness", func(t *testing.T) {
		dir := runtimeDirectory(t)
		p := launchHelper(t, binary, dir)
		if _, err := os.Stat(filepath.Join(dir, SocketName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("socket usable before applied acknowledgment")
		}
		conn := connectHelper(t, p, ok)
		server := make(chan error, 1)
		go func() { server <- ServeBroker(t.Context(), conn, ok, handle) }()
		var workers sync.WaitGroup
		for range MaxClients {
			workers.Go(func() {
				c := clientAt(t, dir)
				defer closeTest(t, c)
				var frame bytes.Buffer
				if err := WriteFrame(&frame, []byte{11}); err != nil {
					t.Error(err)
					return
				}
				for _, b := range frame.Bytes() {
					if _, err := c.Write([]byte{b}); err != nil {
						t.Error(err)
						return
					}
				}
				if response, err := ReadFrame(c); err != nil || response[0] != 12 {
					t.Errorf("fragmented list: %x %v", response, err)
					return
				}
				a := agent.NewClient(c)
				for _, key := range keys {
					flags := agent.SignatureFlags(0)
					if key.Type() == ssh.KeyAlgoRSA {
						flags = agent.SignatureFlagRsaSha512
					}
					data := []byte("DISTINCTIVE_AGENT_PAYLOAD_SENTINEL_8dc03e76")
					sig, err := a.SignWithFlags(key, data, flags)
					if err != nil {
						t.Error(err)
						return
					}
					if err := key.Verify(data, sig); err != nil {
						t.Error(err)
					}
					if key.Type() == ssh.KeyAlgoRSA && sig.Format != ssh.KeyAlgoRSASHA512 {
						t.Errorf("RSA signature algorithm %s", sig.Format)
					}
				}
			})
		}
		workers.Wait()
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
		// Closing the broker connection ends its frame reader with EOF or a closed socket.
		if err := <-server; err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
		p.wait(t, true)
		if strings.Contains(p.output.String()+p.stderr.String(), "DISTINCTIVE_AGENT_PAYLOAD_SENTINEL") {
			t.Fatal("payload leaked to exec logs")
		}
		if _, err := os.Stat(filepath.Join(dir, SocketName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("owned socket was not removed")
		}
	})
	t.Run("malformed-oversized-and-mutation", func(t *testing.T) {
		dir := runtimeDirectory(t)
		p := launchHelper(t, binary, dir)
		conn := connectHelper(t, p, ok)
		var calls atomic.Int32
		runBroker(t, conn, func(ctx context.Context, p []byte) ([]byte, error) { calls.Add(1); return handle(ctx, p) })
		for _, request := range [][]byte{{17}, {13}, {11, 1}, {27}} {
			c := clientAt(t, dir)
			if err := WriteFrame(c, request); err != nil {
				t.Fatal(err)
			}
			response, err := ReadFrame(c)
			if err != nil || !bytes.Equal(response, []byte{5}) {
				t.Fatalf("unsupported response %x %v", response, err)
			}
			closeTest(t, c)
		}
		for _, length := range []uint32{0, MaxFrame + 1, ^uint32(0)} {
			c := clientAt(t, dir)
			var header [4]byte
			wirebinary.BigEndian.PutUint32(header[:], length)
			if _, err := c.Write(header[:]); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadFrame(c); err == nil {
				t.Fatal("oversized frame accepted")
			}
			closeTest(t, c)
		}
		if calls.Load() != 0 {
			t.Fatal("invalid local request reached signer")
		}
		closeTest(t, conn)
		p.wait(t, true)
	})
	t.Run("singleton-crash-stale-socket", func(t *testing.T) {
		dir := runtimeDirectory(t)
		p := launchHelper(t, binary, dir)
		conn := connectHelper(t, p, ok)
		live, err := os.Lstat(filepath.Join(dir, SocketName))
		if err != nil {
			t.Fatal(err)
		}
		other := exec.CommandContext(t.Context(), binary, "--runtime-dir", dir)
		if err := other.Run(); err == nil {
			t.Fatal("competing helper acquired singleton")
		}
		current, err := os.Lstat(filepath.Join(dir, SocketName))
		if err != nil || !os.SameFile(live, current) {
			t.Fatal("competitor unlinked live socket")
		}
		if err := p.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		p.wait(t, false)
		if _, err := ReadFrame(conn); err == nil {
			t.Fatal("helper crash did not close TCP")
		}
		if _, err := os.Lstat(filepath.Join(dir, SocketName)); err != nil {
			t.Fatal("crash precondition: stale socket missing")
		}
		replacement := launchHelper(t, binary, dir)
		newConn := connectHelper(t, replacement, ok)
		closeTest(t, newConn)
		replacement.wait(t, true)
	})
	t.Run("stale-reply-fence", func(t *testing.T) {
		dir := runtimeDirectory(t)
		p := launchHelper(t, binary, dir)
		conn := connectHelper(t, p, ok)
		var valid atomic.Bool
		valid.Store(true)
		started := make(chan struct{})
		release := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- ServeBroker(t.Context(), conn, func(context.Context) error {
				if !valid.Load() {
					return errors.New("same generation replaced")
				}
				return nil
			}, func(ctx context.Context, p []byte) ([]byte, error) { close(started); <-release; return handle(ctx, p) })
			closeTest(t, conn)
		}()
		c := clientAt(t, dir)
		if err := WriteFrame(c, []byte{11}); err != nil {
			t.Fatal(err)
		}
		<-started
		valid.Store(false)
		close(release)
		if err := <-done; err == nil || !strings.Contains(err.Error(), "replaced") {
			t.Fatalf("stale response not fenced: %v", err)
		}
		if _, err := ReadFrame(c); err == nil {
			t.Fatal("stale response delivered")
		}
		p.wait(t, true)
	})
	t.Run("competing-loopback-handshake", func(t *testing.T) {
		dir := runtimeDirectory(t)
		p := launchHelper(t, binary, dir)
		c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp4", net.JoinHostPort("127.0.0.1", p.port))
		if err != nil {
			t.Fatal(err)
		}
		defer closeTest(t, c)
		if _, err := ReadFrame(c); err != nil {
			t.Fatal(err)
		}
		if err := WriteFrame(c, []byte("foreign authority")); err != nil {
			t.Fatal(err)
		}
		p.wait(t, false)
		if _, err := os.Stat(filepath.Join(dir, SocketName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("competing handshake published readiness")
		}
	})
	t.Run("bounded-clients-and-stalled-framing", func(t *testing.T) {
		dir := runtimeDirectory(t)
		p := launchHelper(t, binary, dir)
		conn := connectHelper(t, p, ok)
		var clients []net.Conn
		for range MaxClients {
			c := clientAt(t, dir)
			clients = append(clients, c)
			// An invalid complete request gets a local reply, proving this slot is
			// admitted before the next connection is made (no timing sleep).
			if err := WriteFrame(c, []byte{17}); err != nil {
				t.Fatal(err)
			}
			if response, err := ReadFrame(c); err != nil || !bytes.Equal(response, []byte{5}) {
				t.Fatalf("admission: %x %v", response, err)
			}
			if _, err := c.Write([]byte{0}); err != nil {
				t.Fatal(err)
			}
		}
		excess := clientAt(t, dir)
		if _, err := ReadFrame(excess); err == nil {
			t.Fatal("excess client not refused")
		}
		for _, c := range clients {
			if _, err := ReadFrame(c); err == nil {
				t.Fatal("stalled partial frame did not expire")
			}
		}
		closeTest(t, conn)
		p.wait(t, true)
	})
	t.Run("uncertain-sign-is-never-replayed", func(t *testing.T) {
		dir := runtimeDirectory(t)
		p := launchHelper(t, binary, dir)
		conn := connectHelper(t, p, ok)
		c := clientAt(t, dir)
		request := append([]byte{13}, ssh.Marshal(struct {
			Key, Data []byte
			Flags     uint32
		}{keys[0].Marshal(), []byte("uncertain-sign"), 0})...)
		if err := WriteFrame(c, request); err != nil {
			t.Fatal(err)
		}
		got, err := ReadFrame(conn)
		if err != nil || !bytes.Equal(got, request) {
			t.Fatalf("sign request: %v", err)
		}
		if _, err := ReadFrame(c); err == nil {
			t.Fatal("stalled sign unexpectedly returned a response")
		}
		p.wait(t, false)
		// A timeout retires the entire stream instead of sending an uncertain
		// request again or treating the next reply as somebody else's signature.
		if _, err := ReadFrame(conn); err == nil {
			t.Fatal("uncertain request replayed")
		}
	})
	t.Run("old-cleanup-preserves-replaced-socket", func(t *testing.T) {
		dir := runtimeDirectory(t)
		p := launchHelper(t, binary, dir)
		conn := connectHelper(t, p, ok)
		path := filepath.Join(dir, SocketName)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		replacement, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer closeTest(t, replacement)
		owned, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		closeTest(t, conn)
		p.wait(t, true)
		current, err := os.Lstat(path)
		if err != nil || !os.SameFile(owned, current) {
			t.Fatal("old cleanup unlinked replacement")
		}
	})
	t.Run("unsolicited-broker-reply", func(t *testing.T) {
		dir := runtimeDirectory(t)
		p := launchHelper(t, binary, dir)
		conn := connectHelper(t, p, ok)
		if err := WriteFrame(conn, []byte{5}); err != nil {
			t.Fatal(err)
		}
		p.wait(t, false)
		if _, err := ReadFrame(conn); err == nil {
			t.Fatal("unsolicited reply kept broker live")
		}
	})
	t.Run("partial-broker-response-expires", func(t *testing.T) {
		dir := runtimeDirectory(t)
		p := launchHelper(t, binary, dir)
		conn := connectHelper(t, p, ok)
		if _, err := conn.Write([]byte{0}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-p.exited:
		case <-time.After(ExchangeTimeout + 2*time.Second):
			t.Fatal("partial broker frame never expired")
		}
		if p.err == nil {
			t.Fatal("partial broker frame reported clean EOF")
		}
	})
	t.Run("signer-outage-recovers-on-existing-socket", func(t *testing.T) {
		dir := runtimeDirectory(t)
		p := launchHelper(t, binary, dir)
		conn := connectHelper(t, p, ok)
		var calls atomic.Int32
		runBroker(t, conn, func(ctx context.Context, p []byte) ([]byte, error) {
			if calls.Add(1) == 1 {
				return nil, errors.New("fixture hub unavailable")
			}
			return handle(ctx, p)
		})
		c := clientAt(t, dir)
		a := agent.NewClient(c)
		if _, err := a.List(); err == nil {
			t.Fatal("outage did not fail request")
		}
		if keys, err := a.List(); err != nil || len(keys) != 2 {
			t.Fatalf("same socket recovery: %d keys %v", len(keys), err)
		}
		closeTest(t, conn)
		p.wait(t, true)
	})
}

func TestFrameAllocationBound(t *testing.T) {
	var header [4]byte
	wirebinary.BigEndian.PutUint32(header[:], ^uint32(0))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, err := ReadFrame(bytes.NewReader(header[:])); err == nil {
		t.Fatal("oversize frame accepted")
	}
	runtime.ReadMemStats(&after)
	if after.TotalAlloc-before.TotalAlloc > MaxFrame {
		t.Fatalf("header allocated %d bytes before rejection", after.TotalAlloc-before.TotalAlloc)
	}
}

func TestHelperOpenSSH(t *testing.T) {
	// The caller must install OpenSSH through the repository's devbox pin.
	for _, tool := range []string{"ssh", "ssh-keygen"} {
		path, err := exec.LookPath(tool)
		if err != nil || (!strings.Contains(path, "/nix/") && !strings.Contains(path, "/nix/store/") && !strings.Contains(path, "/.devbox/")) {
			t.Fatalf("%s must come from pinned devbox tooling; resolved %q (%v)", tool, path, err)
		}
	}
	binary := buildHelper(t)
	handle, keys := fixtureSigner(t)
	dir := runtimeDirectory(t)
	p := launchHelper(t, binary, dir)
	ok := func(context.Context) error { return nil }
	conn := connectHelper(t, p, ok)
	runBroker(t, conn, handle)
	for _, key := range keys {
		t.Run(key.Type(), func(t *testing.T) {
			work := t.TempDir()
			public := filepath.Join(work, "identity.pub")
			if err := os.WriteFile(public, ssh.MarshalAuthorizedKey(key), 0o600); err != nil {
				t.Fatal(err)
			}
			allowed := filepath.Join(work, "allowed_signers")
			if err := os.WriteFile(allowed, append([]byte("proof@example.test "), ssh.MarshalAuthorizedKey(key)...), 0o600); err != nil {
				t.Fatal(err)
			}
			run := func(input string, command string, args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), command, args...)
				cmd.Dir = work
				cmd.Env = append(os.Environ(), "SSH_AUTH_SOCK="+filepath.Join(dir, SocketName), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
				cmd.Stdin = strings.NewReader(input)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s %v: %v\n%s", command, args, err, out)
				}
				return string(out)
			}
			payload := filepath.Join(work, "payload")
			if err := os.WriteFile(payload, []byte("real SSHSIG fixture\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			run("", "ssh-keygen", "-Y", "sign", "-f", public, "-n", "git", payload)
			run("real SSHSIG fixture\n", "ssh-keygen", "-Y", "verify", "-f", allowed, "-I", "proof@example.test", "-n", "git", "-s", payload+".sig")
			run("", "git", "init", "-q")
			run("", "git", "-c", "user.name=Proof", "-c", "user.email=proof@example.test", "-c", "gpg.format=ssh", "-c", "user.signingkey="+public, "-c", "commit.gpgsign=true", "commit", "--allow-empty", "-m", "signed transport proof")
			run("", "git", "-c", "gpg.format=ssh", "-c", "gpg.ssh.allowedSignersFile="+allowed, "verify-commit", "HEAD")
			address, hostKey := sshFixture(t, key)
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				t.Fatal(err)
			}
			known := filepath.Join(work, "known_hosts")
			if err := os.WriteFile(known, append(fmt.Appendf(nil, "[%s]:%s ", host, port), ssh.MarshalAuthorizedKey(hostKey)...), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := run("", "ssh", "-F", "/dev/null", "-p", port, "-i", public, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+known, "proof@"+host, "proof"); got != "authenticated\n" {
				t.Fatalf("SSH output %q", got)
			}
		})
	}
	closeTest(t, conn)
	p.wait(t, true)
}

func sshFixture(t *testing.T, allowed ssh.PublicKey) (string, ssh.PublicKey) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), allowed.Marshal()) {
			return nil, errors.New("unknown fixture key")
		}
		return &ssh.Permissions{}, nil
	}}
	config.AddHostKey(host)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			t.Error(err)
			return
		}
		defer closeTest(t, c)
		server, channels, requests, err := ssh.NewServerConn(c, config)
		if err != nil {
			t.Error(err)
			return
		}
		defer closeTest(t, server)
		go ssh.DiscardRequests(requests)
		for incoming := range channels {
			channel, requests, err := incoming.Accept()
			if err != nil {
				t.Error(err)
				return
			}
			for request := range requests {
				accepted := request.Type == "exec"
				if err := request.Reply(accepted, nil); err != nil {
					t.Error(err)
				}
				if accepted {
					if _, err := channel.Write([]byte("authenticated\n")); err != nil {
						t.Error(err)
					}
					if _, err := channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0})); err != nil {
						t.Error(err)
					}
					if err := channel.Close(); err != nil {
						t.Error(err)
					}
					break
				}
			}
		}
	}()
	t.Cleanup(func() { closeTest(t, listener); <-done })
	return listener.Addr().String(), host.PublicKey()
}

func closeTest(t *testing.T, c io.Closer) {
	t.Helper()
	if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.EOF) {
		t.Error(err)
	}
}

func runBroker(t *testing.T, conn net.Conn, handle Handler) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := ServeBroker(t.Context(), conn, func(context.Context) error { return nil }, handle)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { closeTest(t, conn); <-done })
}
