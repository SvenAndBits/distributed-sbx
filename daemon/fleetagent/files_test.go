package fleetagent

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"golang.org/x/crypto/ssh"
)

func testTarget(t *testing.T, id string) fleet.Target {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	return fleet.Target{ID: id, Name: "Database", Account: "diagnostics", Host: "2001:db8::2", Port: 2222, PublicKey: text, HostKey: text}
}

func TestPublishPublicGeneration(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Fleet")
	agents := filepath.Join(root, "agents")
	target := testTarget(t, "machine-1")
	directory, err := Publish(root, agents, []fleet.Target{target})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(directory)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatal("generation directory is not private")
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s is not mode 0600", entry.Name())
		}
		data, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "PRIVATE KEY") {
			t.Fatal("private material published")
		}
	}
	second, err := Publish(root, agents, nil)
	if err != nil {
		t.Fatal(err)
	}
	if second == directory {
		t.Fatal("publication overwrote a generation")
	}
	data, err := os.ReadFile(filepath.Join(directory, "ssh_config"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), fleet.Alias(target.ID)) {
		t.Fatal("publication mutated the previous generation")
	}
}

func TestProtectDirectoryRefusesSymlinkAndMode(t *testing.T) {
	root := t.TempDir()
	symlink := filepath.Join(root, "link")
	if err := os.Symlink(root, symlink); err != nil {
		t.Fatal(err)
	}
	if err := ProtectDirectory(symlink); err == nil {
		t.Fatal("symlink directory accepted")
	}
	dir := filepath.Join(root, "public")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ProtectDirectory(dir); err == nil {
		t.Fatal("public directory accepted")
	}
}

func TestListenerCleanupKeepsReplacement(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "agents")
	path := fleet.TargetAgentPath(directory, "one")
	_, open := wireFixture(t)
	listener, err := Listen(t.Context(), path, "one", open, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "replacement" {
		t.Fatalf("replacement was removed: %s %v", data, err)
	}
}
