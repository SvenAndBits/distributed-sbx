//go:build (fleetopenssh || (sandboxvm && fleetvm)) && (linux || darwin)

package fleetproof_test

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"golang.org/x/crypto/ssh"
)

// The destination is the installed OpenSSH daemon, not a test SSH implementation.
// Only its own host key lives on disk. The Fleet client key is imported in memory
// into hubd; authorized_keys and client configuration contain its public half.
type sshdFixture struct {
	port    int
	account string
	hostKey string
	logs    *serverLog
}

type serverLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *serverLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func signingKey(t *testing.T) ([]byte, string) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "Fleet proof")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

func writeFile(t *testing.T, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func startSSHD(t *testing.T, ctx context.Context, public string) sshdFixture {
	t.Helper()
	binary, err := exec.LookPath("sshd")
	if err != nil {
		t.Fatal("OpenSSH sshd is required; run through devbox")
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	private, host := signingKey(t)
	writeFile(t, filepath.Join(dir, "host"), private)
	clear(private)
	writeFile(t, filepath.Join(dir, "authorized_keys"), []byte(public+"\n"))
	reservation, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reservation.Addr().(*net.TCPAddr).Port
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	// Both guest families use the explicit IPv4 host-alias port mapping;
	// host callers use the same IPv4 loopback endpoint.
	config := fmt.Sprintf(`ListenAddress 127.0.0.1
Port %d
HostKey %s
AuthorizedKeysFile %s
PidFile %s
AllowUsers %s
StrictModes no
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM no
PubkeyAuthentication yes
AuthenticationMethods publickey
PermitRootLogin prohibit-password
PermitUserRC no
AllowAgentForwarding no
AllowTcpForwarding no
X11Forwarding no
LoginGraceTime 120
LogLevel VERBOSE
Subsystem sftp internal-sftp
`, port, filepath.Join(dir, "host"), filepath.Join(dir, "authorized_keys"), filepath.Join(dir, "sshd.pid"), account.Username)
	path := filepath.Join(dir, "sshd_config")
	writeFile(t, path, []byte(config))
	check := exec.CommandContext(ctx, binary, "-t", "-f", path)
	if output, err := check.CombinedOutput(); err != nil {
		t.Fatalf("sshd configuration: %v\n%s", err, output)
	}
	cmd := exec.CommandContext(ctx, binary, "-D", "-e", "-f", path)
	logs := startServer(t, ctx, cmd, "Server listening on 127.0.0.1 port")
	return sshdFixture{port: port, account: account.Username, hostKey: host, logs: logs}
}

// Both stock daemons emit their foreground readiness line after binding. Own
// and reap the process group so session children cannot outlive a failed proof.
func startServer(t *testing.T, ctx context.Context, cmd *exec.Cmd, announcements ...string) *serverLog {
	t.Helper()
	// Retire sshd-session children too, including a command left by a failing test.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	logs := &serverLog{}
	ready := make(chan struct{})
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		scanner := bufio.NewScanner(stderr)
		seen := make(map[string]bool, len(announcements))
		var announced bool
		for scanner.Scan() {
			line := scanner.Text()
			logs.mu.Lock()
			logs.text.WriteString(line + "\n")
			logs.mu.Unlock()
			if !announced {
				for _, announcement := range announcements {
					if strings.Contains(line, announcement) {
						seen[announcement] = true
					}
				}
				if len(seen) == len(announcements) {
					announced = true
					close(ready)
				}
			}
		}
		if err := scanner.Err(); err != nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Error(err)
		}
		// Drain stderr before Wait closes its pipe; expected SIGKILL is not a failure.
		<-readDone
		var exit *exec.ExitError
		if err := cmd.Wait(); err != nil && !errors.As(err, &exit) {
			t.Error(err)
		}
	})
	select {
	case <-ready:
	case <-readDone:
		t.Fatalf("%s exited before listening:\n%s", cmd.Path, logs.String())
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return logs
}
