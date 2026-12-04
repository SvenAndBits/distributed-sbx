package vm_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	sshproof "github.com/SvenAndBits/distributed-sbx/v2/e2e/ssh"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// This process proof uses the same public files OpenSSH receives in the guest.
// Git and OpenSSH are real executables; the disposable SSH service executes
// real upload-pack/receive-pack. Private identities stay in the host agent.
func TestRepositorySourceUsesRealGitAndOpenSSHWithoutGuestSecrets(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), sshproof.Timeout)
	defer cancel()
	root := t.TempDir()
	socket := filepath.Join(root, "agent")
	ring := agent.NewKeyring()
	var keys []sshkeys.Key
	var publicKeys []ssh.PublicKey
	for _, id := range []string{"selected", "decoy"} {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if err := ring.Add(agent.AddedKey{PrivateKey: private}); err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewSignerFromKey(private)
		if err != nil {
			t.Fatal(err)
		}
		key := signer.PublicKey()
		publicKeys = append(publicKeys, key)
		keys = append(keys, sshkeys.Key{ID: id, Label: id, Algorithm: key.Type(), Fingerprint: ssh.FingerprintSHA256(key), PublicKey: string(ssh.MarshalAuthorizedKey(key)), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)})
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			conn, err := listener.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer func() {
					if err := conn.Close(); err != nil {
						t.Error(err)
					}
				}()
				if err := agent.ServeAgent(ring, conn); err != nil && !errors.Is(err, io.EOF) {
					t.Error(err)
				}
			}()
		}
	}()
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
		workers.Wait()
	})
	configDir := filepath.Join(root, "public")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(configDir, "config")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	env := append(os.Environ(), "HOME="+root, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_COUNT=0", "GIT_TERMINAL_PROMPT=0", "GIT_SSH_COMMAND=ssh -F "+quote(config))
	gitOutput := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Env = env
		return cmd.CombinedOutput()
	}
	git := func(args ...string) string {
		t.Helper()
		output, err := gitOutput(args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	upstream, commit := sshproof.ModuleRepository(t, ctx)
	bare := filepath.Join(root, "upstream.git")
	git("clone", "--bare", "--", upstream, bare)
	if git("--git-dir="+bare, "rev-parse", "--is-bare-repository") != "true" {
		t.Fatal("push proof requires a disposable bare repository")
	}
	server := sshproof.ServeNamedRepository(t, ctx, bare, []ssh.PublicKey{publicKeys[0]}, "/acme/api.git", true)
	source := protocol.RepositorySource{SSHCloneURL: "ssh://deploy@" + server.Address + "/acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}
	project := protocol.ProjectDescriptor{Provider: "github", Instance: "https://enterprise.example", Namespace: "acme/api"}
	if err := source.ValidateProject(project); err != nil {
		t.Fatal(err)
	}
	endpoint, _, err := protocol.SSHRepositoryURL(source.SSHCloneURL)
	if err != nil {
		t.Fatal(err)
	}
	if endpoint.Port == 22 {
		t.Fatal("endpoint proof requires a nonstandard SSH port")
	}
	snapshot := sshkeys.Snapshot{Project: &project, Source: &source, RepositoryEndpoint: &endpoint, Keys: keys, Settings: sshkeys.Settings{AuthenticationKeyID: "selected"}, KnownHosts: sshkeys.BundledKnownHosts() + server.KnownHost}
	install := func() {
		t.Helper()
		files, err := vm.SSHFiles(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		// Mount the guest's fixed public paths under a temporary root for this
		// host-process proof. No identity or trust directive is bypassed.
		relocate := strings.NewReplacer(vm.SSHConfigDir, configDir, vm.SSHSocket, socket)
		for name, data := range files {
			if strings.Contains(data, "PRIVATE KEY") {
				t.Fatal("guest public files contain private key material")
			}
			if err := os.WriteFile(filepath.Join(configDir, name), []byte(relocate.Replace(data)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	install()
	checkout := filepath.Join(root, "checkout")
	git("clone", "--", source.SSHCloneURL, checkout)
	if got := git("-C", checkout, "rev-parse", "HEAD"); got != commit {
		t.Fatalf("cloned %s, want real upstream commit %s", got, commit)
	}
	if got := git("-C", checkout, "config", "--get", "remote.origin.url"); got != source.SSHCloneURL {
		t.Fatalf("clone changed the explicit source URL to %s", got)
	}
	contents, err := os.ReadFile(filepath.Join(checkout, "main.tf"))
	if err != nil || string(contents) != sshproof.ModuleContents {
		t.Fatalf("wrong real upstream contents: %q %v", contents, err)
	}
	git("-C", checkout, "-c", "user.name=SSH proof", "-c", "user.email=proof@example.test", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "SSH push proof")
	git("-C", checkout, "push", "origin", "HEAD:refs/heads/source-proof")
	if git("--git-dir="+bare, "rev-parse", "refs/heads/source-proof") != git("-C", checkout, "rev-parse", "HEAD") {
		t.Fatal("push did not reach the real bare repository")
	}
	git("-C", checkout, "fetch", "origin")
	snapshot.AuthenticationKeyID = "decoy"
	install()
	if output, err := gitOutput("-C", checkout, "ls-remote", "origin"); err == nil || !strings.Contains(string(output), "Permission denied") {
		t.Fatalf("unregistered selected key did not fail SSH authentication: %v\n%s", err, output)
	}
	snapshot.AuthenticationKeyID = "selected"
	snapshot.KnownHosts = sshkeys.BundledKnownHosts() + knownhosts.Line([]string{server.Address}, publicKeys[1]) + "\n"
	install()
	if output, err := gitOutput("-C", checkout, "ls-remote", "origin"); err == nil || !strings.Contains(string(output), "Host key verification failed") {
		t.Fatalf("wrong server key did not fail strict trust: %v\n%s", err, output)
	}
}
