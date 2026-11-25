package sshkeys

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestSSHGitLabTrustMatchesPublishedFingerprints(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		ssh.KeyAlgoED25519:  "SHA256:eUXGGm1YGsMAS7vkcx6JOJdOGHPem5gQp4taiCfCLB8",
		ssh.KeyAlgoECDSA256: "SHA256:HbW3g8zUjNSksFbqTiUWPWg2Bq1x8xdGUrliXFzSnUw",
		ssh.KeyAlgoRSA:      "SHA256:ROQFvPThGrW4RuWLoL9tq9I9zJ42fK4XywyRtbOz/EQ",
	}
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte(BundledKnownHosts()), 0o600); err != nil {
		t.Fatal(err)
	}
	check, err := knownhosts.New(file)
	if err != nil {
		t.Fatal(err)
	}
	for rest := []byte(gitlabKnownHosts); len(rest) > 0; {
		_, hosts, key, _, next, err := ssh.ParseKnownHosts(rest)
		if err != nil {
			t.Fatal(err)
		}
		if len(hosts) != 1 || hosts[0] != "gitlab.com" || ssh.FingerprintSHA256(key) != want[key.Type()] {
			t.Fatalf("published GitLab trust mismatch: %v %s", hosts, ssh.FingerprintSHA256(key))
		}
		if err := check("gitlab.com:22", &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 22}, key); err != nil {
			t.Fatal(err)
		}
		delete(want, key.Type())
		rest = next
	}
	if len(want) != 0 {
		t.Fatal("missing published GitLab host algorithm")
	}
}
