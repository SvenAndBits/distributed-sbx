package vm

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

func TestRepositoryEndpointSelectsManagedAuthenticationInOpenSSH(t *testing.T) {
	t.Parallel()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	source := &protocol.RepositorySource{SSHCloneURL: "ssh://deploy@ssh.enterprise.example:2222/acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}
	endpoint, _, err := protocol.SSHRepositoryURL(source.SSHCloneURL)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := sshkeys.Snapshot{
		Project: &protocol.ProjectDescriptor{Provider: "github", Instance: "https://enterprise.example", Namespace: "acme/api"},
		Source:  source, RepositoryEndpoint: &endpoint,
		Keys:       []sshkeys.Key{{ID: "selected", Label: "Endpoint proof", Algorithm: key.Type(), PublicKey: string(ssh.MarshalAuthorizedKey(key)), Fingerprint: ssh.FingerprintSHA256(key), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}},
		KnownHosts: sshkeys.BundledKnownHosts(), Settings: sshkeys.Settings{AuthenticationKeyID: "selected"},
	}
	files, err := SSHFiles(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(file, []byte(files["config"]), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved := func(host string) string {
		t.Helper()
		// Git supplies the URL's explicit user/port when invoking OpenSSH.
		out, err := exec.CommandContext(t.Context(), "ssh", "-G", "-F", file, "-l", endpoint.User, "-p", strconv.Itoa(int(endpoint.Port)), host).CombinedOutput()
		if err != nil {
			t.Fatalf("OpenSSH config %s: %v\n%s", host, err, out)
		}
		return string(out)
	}
	got := resolved(endpoint.Host)
	for _, line := range []string{"user deploy\n", "port 2222\n", "identitiesonly yes\n", "identityfile " + SSHConfigDir + "/selected.pub\n", "stricthostkeychecking true\n", "batchmode yes\n"} {
		if !strings.Contains(got, line) {
			t.Errorf("OpenSSH did not apply %q:\n%s", line, got)
		}
	}
	if strings.Contains(resolved("github.com"), SSHConfigDir+"/selected.pub") || strings.Contains(resolved("foreign.example"), SSHConfigDir+"/selected.pub") {
		t.Fatal("managed key selected for a host outside the repository endpoint")
	}
	snapshot.RepositoryEndpoint = nil
	if _, err := SSHFiles(snapshot); err == nil {
		t.Fatal("source without its pinned endpoint was accepted")
	}
	snapshot.Source = nil
	if _, err := SSHFiles(snapshot); err == nil {
		t.Fatal("selected authentication without a destination was applied to arbitrary hosts")
	}
}
