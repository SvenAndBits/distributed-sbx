package sshkeys

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// serve answers SSH handshakes on loopback with the given host keys and
// nothing else: a client that stops at the host key is what the scan is.
func serve(t *testing.T, signers ...ssh.Signer) string {
	t.Helper()
	config := &ssh.ServerConfig{NoClientAuth: true}
	for _, signer := range signers {
		config.AddHostKey(signer)
	}
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_, _, _, _ = ssh.NewServerConn(conn, config)
			}()
		}
	}()
	return listener.Addr().String()
}

func ed25519Signer(t *testing.T) ssh.Signer {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func TestScanAddressFindsEveryOfferedKeyOnce(t *testing.T) {
	t.Parallel()
	ed := ed25519Signer(t)
	address := serve(t, ed)
	ctx, cancel := context.WithTimeout(context.Background(), 5*handshakeTimeout)
	defer cancel()
	found, err := scanAddress(ctx, "git.internal.test", address)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].Type != ssh.KeyAlgoED25519 {
		t.Fatalf("expected the one ed25519 key, got %+v", found)
	}
	if found[0].Fingerprint != ssh.FingerprintSHA256(ed.PublicKey()) {
		t.Fatalf("fingerprint %q is not the server's", found[0].Fingerprint)
	}
	if !strings.HasPrefix(found[0].Line, "git.internal.test ssh-ed25519 ") {
		t.Fatalf("line %q is not a known_hosts line for the host", found[0].Line)
	}
	if err := ValidateKnownHosts(found[0].Line); err != nil {
		t.Fatalf("the scanned line must be one the settings accept: %v", err)
	}
}

func TestScanAddressWithNothingListeningIsUnreachable(t *testing.T) {
	t.Parallel()
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := scanAddress(ctx, "closed.test", address); !errors.Is(err, ErrScanUnreachable) {
		t.Fatalf("expected unreachable, got %v", err)
	}
}

func TestScanNonstandardPortTrustIsScopedToTheEndpoint(t *testing.T) {
	t.Parallel()
	signer := ed25519Signer(t)
	address := serve(t, signer)
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	const host = "git.enterprise.test"
	// Production rejects loopback scanning. Exercise the actual SSH handshake
	// below that address guard, using the same endpoint parser and trust formatter.
	name, parsedPort, err := scanEndpoint(net.JoinHostPort(host, port))
	if err != nil || name != host || parsedPort != port || port == "22" {
		t.Fatalf("nonstandard endpoint precondition: %s %s %v", name, parsedPort, err)
	}
	pattern := scanHostPattern(name, parsedPort)
	found, err := scanAddress(t.Context(), pattern, address)
	if err != nil || len(found) != 1 || found[0].Fingerprint != ssh.FingerprintSHA256(signer.PublicKey()) {
		t.Fatalf("scan = %+v, %v", found, err)
	}
	if err := ValidateKnownHosts(found[0].Line); err != nil {
		t.Fatalf("scanned trust cannot be adopted: %v", err)
	}
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte(found[0].Line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check, err := knownhosts.New(file)
	if err != nil {
		t.Fatal(err)
	}
	remote := &net.TCPAddr{IP: net.ParseIP("127.0.0.1")}
	if err := check(net.JoinHostPort(host, port), remote, signer.PublicKey()); err != nil {
		t.Fatalf("scanned endpoint is not trusted: %v", err)
	}
	otherKey := ed25519Signer(t).PublicKey()
	if err := check(net.JoinHostPort(host, port), remote, otherKey); err == nil {
		t.Fatal("scanned endpoint trusts a different server key")
	}
	for _, other := range []string{net.JoinHostPort(host, "22"), net.JoinHostPort("other.enterprise.test", port)} {
		if err := check(other, remote, signer.PublicKey()); err == nil {
			t.Fatalf("scanned trust applies to unscanned endpoint %s", other)
		}
	}
	// Ask real OpenSSH to look up the generated line; it must not interpret the
	// bracketed port as a wildcard or trust the same host on its default port.
	cmd := exec.CommandContext(t.Context(), "ssh-keygen", "-F", pattern, "-f", file)
	if output, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(output), found[0].Line) {
		t.Fatalf("OpenSSH cannot find scanned endpoint: %v\n%s", err, output)
	}
	cmd = exec.CommandContext(t.Context(), "ssh-keygen", "-F", host, "-f", file)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(output) != 0 {
		t.Fatalf("OpenSSH trusts an unscanned port: %v\n%s", err, output)
	}
}

func TestScanHostRefusesWhatTheHubMustNotProbe(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"", "localhost", "127.0.0.1", "::1", "::ffff:127.0.0.1", "169.254.169.254", "0.0.0.0", "224.0.0.1", "127.0.0.1:2222", "localhost:2222", "[::1]:2222", "[::ffff:127.0.0.1]:2222", "169.254.169.254:2222", "user@host", "[::1]", "*.example.com", "ex ample", "!example.com", "|1|salt|hash", "-bad.example"} {
		_, err := ScanHost(context.Background(), host)
		if !errors.Is(err, ErrScanRefused) {
			t.Errorf("%q: expected refusal, got %v", host, err)
		}
	}
	// A name whose resolution is refused is never dialled, whatever answers
	// at the address: the check and the dial see the same addresses.
	accepted := make(chan struct{}, 1)
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	go func() {
		if conn, err := listener.Accept(); err == nil {
			accepted <- struct{}{}
			_ = conn.Close()
		}
	}()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scanResolved(context.Background(), "rebound.example", []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("203.0.113.7")}, port); !errors.Is(err, ErrScanRefused) {
		t.Fatalf("a name with one refused address is refused whole, got %v", err)
	}
	select {
	case <-accepted:
		t.Fatal("a refused name was dialled")
	case <-time.After(100 * time.Millisecond):
	}
	for _, ip := range []string{"10.0.0.5", "192.168.1.9", "172.16.0.1", "fd00::1", "203.0.113.7"} {
		if refusedAddress(net.ParseIP(ip)) {
			t.Errorf("%s: private and public addresses are what a scan is for", ip)
		}
	}
}
