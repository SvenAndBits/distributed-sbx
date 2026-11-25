package sshkeys

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestSSHGitHubTrustMatchesPublishedFingerprints(t *testing.T) {
	t.Parallel()
	if err := ValidateKnownHosts(BundledKnownHosts()); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		ssh.KeyAlgoED25519:  "SHA256:+DiY3wvvV6TuJJhbpZisF/zLDA0zPMSvHdkr4UvCOqU",
		ssh.KeyAlgoECDSA256: "SHA256:p2QAMXNIC1TJYWeIOttrVc98/R1BUFWu3/LiyKgUfQM",
		ssh.KeyAlgoRSA:      "SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s",
	}
	path := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(path, []byte(BundledKnownHosts()), 0o600); err != nil {
		t.Fatal(err)
	}
	check, err := knownhosts.New(path)
	if err != nil {
		t.Fatal(err)
	}
	rest := []byte(githubKnownHosts)
	count := 0
	for len(rest) != 0 {
		_, hosts, public, _, next, err := ssh.ParseKnownHosts(rest)
		if err != nil {
			t.Fatal(err)
		}
		if len(hosts) != 1 || hosts[0] != "github.com" || ssh.FingerprintSHA256(public) != want[public.Type()] {
			t.Fatalf("published trust mismatch: %v %s", hosts, ssh.FingerprintSHA256(public))
		}
		if err := check("github.com:22", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}, public); err != nil {
			t.Fatal(err)
		}
		delete(want, public.Type())
		count++
		rest = next
	}
	if count != 3 || len(want) != 0 {
		t.Fatal("missing GitHub host algorithm")
	}
}

func TestSSHSnapshotRejectsIncompleteOrInconsistentPublicState(t *testing.T) {
	t.Parallel()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	metadata := Key{ID: "ssh_test", Label: "Test key", Algorithm: key.Type(), Fingerprint: ssh.FingerprintSHA256(key), PublicKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), CreatedAt: "2026-09-13T00:00:00Z"}
	valid := Snapshot{Keys: []Key{metadata}, KnownHosts: BundledKnownHosts()}
	if err := ValidateSnapshot(valid); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Snapshot){
		"missing collection":   func(s *Snapshot) { s.Keys = nil },
		"missing trust":        func(s *Snapshot) { s.KnownHosts = "" },
		"duplicate":            func(s *Snapshot) { s.Keys = append(s.Keys, s.Keys[0]) },
		"unsafe ID":            func(s *Snapshot) { s.Keys[0].ID = "../key" },
		"wrong fingerprint":    func(s *Snapshot) { s.Keys[0].Fingerprint = "wrong" },
		"wrong algorithm":      func(s *Snapshot) { s.Keys[0].Algorithm = ssh.KeyAlgoRSA },
		"missing timestamp":    func(s *Snapshot) { s.Keys[0].CreatedAt = "" },
		"missing selected key": func(s *Snapshot) { s.AuthenticationKeyID = "missing" },
	} {
		t.Run(name, func(t *testing.T) {
			snapshot := valid
			snapshot.Keys = []Key{metadata}
			change(&snapshot)
			if err := ValidateSnapshot(snapshot); !errors.Is(err, ErrInvalidSettings) {
				t.Fatalf("invalid snapshot: %v", err)
			}
		})
	}
	// The complete encoded snapshot is bounded so two applications fit the wire.
	valid.AdditionalKnownHosts = "#" + strings.Repeat("x", MaxKnownHostsBytes-1)
	valid.KnownHosts += valid.AdditionalKnownHosts + "\n"
	if err := ValidateSnapshot(valid); !errors.Is(err, ErrSnapshotTooLarge) {
		t.Fatalf("oversized snapshot: %v", err)
	}
}

func TestSSHSettingsValidateIdentitySelectionsAndTrust(t *testing.T) {
	t.Parallel()
	keys := []Key{{ID: "authentication"}, {ID: "signing"}}
	valid := Settings{SigningKeyID: "signing", CommitterName: "Explicit Person", CommitterEmail: "person@example.com"}
	for _, settings := range []Settings{{}, {AuthenticationKeyID: "authentication"}, {CommitterName: "Retained Person", CommitterEmail: "person@example.com"}, valid} {
		if err := ValidateSettings(settings, keys); err != nil {
			t.Fatalf("valid settings: %v", err)
		}
	}
	for _, settings := range []Settings{
		{AuthenticationKeyID: "missing"},
		{SigningKeyID: "missing"},
		{SigningKeyID: "signing"},
		{SigningKeyID: "signing", CommitterName: "Injected\nname", CommitterEmail: "person@example.com"},
		{SigningKeyID: "signing", CommitterName: "Person", CommitterEmail: "Person <person@example.com>"},
		{SigningKeyID: "signing", CommitterName: "Person", CommitterEmail: "not-an-email"},
		{SigningKeyID: "signing", CommitterName: "Person", CommitterEmail: "person@example.com\nextra"},
	} {
		if err := ValidateSettings(settings, keys); !errors.Is(err, ErrInvalidSettings) {
			t.Fatalf("invalid settings: %v", err)
		}
	}
	for _, label := range []string{"", " \t", "line\nbreak", strings.Repeat("x", MaxLabelBytes+1)} {
		if err := ValidateLabel(label); !errors.Is(err, ErrInvalidSettings) {
			t.Fatalf("label: %v", err)
		}
	}
	_, _, public, _, _, err := ssh.ParseKnownHosts([]byte(BundledKnownHosts()))
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(public)))
	for _, hosts := range []string{"git.example.com", "*.example.com,!blocked.example.com", "[git.example.com]:2222", "[::1]:22", knownhosts.HashHostname("git.example.com")} {
		for _, marker := range []string{"", "@cert-authority ", "@revoked "} {
			if err := ValidateKnownHosts(marker + hosts + " " + key + " optional comment\n"); err != nil {
				t.Fatalf("valid known_hosts: %v", err)
			}
		}
	}
	for _, line := range []string{"not a key", "github.com " + key + "\ninvalid", "@invalid github.com " + key, "|2|bad|hash " + key, "|1|bad|hash " + key, "[host]:0 " + key, "[host]:70000 " + key, "host,,other " + key, "host\x00 " + key, strings.Repeat("x", MaxKnownHostsBytes+1)} {
		if err := ValidateKnownHosts(line); !errors.Is(err, ErrInvalidSettings) {
			t.Fatalf("invalid known_hosts accepted: %v", err)
		}
	}
}
