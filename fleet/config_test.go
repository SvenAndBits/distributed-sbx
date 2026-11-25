package fleet

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func publicKey(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

func TestFilesOpenSSH(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "Fleet files")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	target := Target{ID: "machine-1", Name: "Database", Host: "2001:db8::2", Port: 2222, Account: "diagnostics", PublicKey: publicKey(t), HostKey: publicKey(t)}
	agentDirectory := filepath.Join(directory, "agents")
	files, err := Files(directory, agentDirectory, []Target{target})
	if err != nil {
		t.Fatal(err)
	}
	for name, contents := range files {
		if strings.Contains(contents, "PRIVATE KEY") {
			t.Fatalf("private key in %s", name)
		}
		if err := os.WriteFile(filepath.Join(directory, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command := exec.CommandContext(t.Context(), "ssh", "-T", "-G", "-F", filepath.Join(directory, "ssh_config"), Alias(target.ID))
	var diagnostics bytes.Buffer
	command.Stderr = &diagnostics
	output, err := command.Output()
	if err != nil {
		t.Fatalf("ordinary OpenSSH configuration: %v", err)
	}
	if diagnostics.Len() != 0 {
		t.Fatalf("Fleet configuration emitted OpenSSH warnings: %s", diagnostics.String())
	}
	configuration := string(output)
	for _, line := range []string{
		"hostname 2001:db8::2", "port 2222", "user diagnostics", "hostkeyalias fleet-machine-1",
		"identityagent " + TargetAgentPath(agentDirectory, target.ID), "identityfile " + filepath.Join(directory, "machine-1.pub"),
		"pubkeyauthentication true", "passwordauthentication no", "kbdinteractiveauthentication no",
		"preferredauthentications publickey",
		"stricthostkeychecking true", "identitiesonly yes", "forwardagent no", "forwardx11 no",
		"clearallforwardings yes", "hostkeyalgorithms ssh-ed25519", "updatehostkeys false",
	} {
		if !strings.Contains(configuration, line+"\n") {
			t.Errorf("missing %q in ssh -G output:\n%s", line, configuration)
		}
	}
	if strings.Contains(configuration, "identityfile ~/.ssh/") {
		t.Fatal("Fleet configuration includes an ambient identity")
	}
	unknown := exec.CommandContext(t.Context(), "ssh", "-T", "-G", "-F", filepath.Join(directory, "ssh_config"), "unconfigured.example")
	unknownOutput, err := unknown.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"identityagent none", "identityfile none", "pubkeyauthentication false", "passwordauthentication no", "kbdinteractiveauthentication no"} {
		if !strings.Contains(string(unknownOutput), line+"\n") {
			t.Errorf("unknown target missing %q", line)
		}
	}
	if files["known_hosts"] != Alias(target.ID)+" "+target.HostKey+"\n" {
		t.Fatalf("known hosts not pinned: %q", files["known_hosts"])
	}
}

func TestFilesRejectConfigurationInjection(t *testing.T) {
	good := Target{ID: "machine-1", Host: "10.20.30.40", Port: 22, Account: "diagnostics", PublicKey: publicKey(t), HostKey: publicKey(t)}
	for _, test := range []struct {
		name   string
		change func(*Target)
	}{
		{"ID traversal", func(target *Target) { target.ID = "../outside" }},
		{"ID pattern", func(target *Target) { target.ID = "*" }},
		{"hostname directive", func(target *Target) { target.Host = "valid.example\nProxyCommand malicious" }},
		{"account directive", func(target *Target) { target.Account = "diagnostics\nForwardAgent yes" }},
		{"invalid public identity", func(target *Target) { target.PublicKey = "not a key" }},
		{"host authorization option", func(target *Target) { target.HostKey = "command=\"malicious\" " + target.HostKey }},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := good
			test.change(&target)
			if _, err := Files("/managed", "/runtime/agent.sock", []Target{target}); err == nil {
				t.Fatal("unsafe configuration accepted")
			}
		})
	}
	if _, err := Files("/managed", "/runtime/agent.sock", []Target{good, good}); err == nil {
		t.Fatal("duplicate target IDs accepted")
	}
	for _, directory := range []string{"relative", "/managed\nInclude bad", "/managed/%h", "/managed/$HOME"} {
		if _, err := Files(directory, "/runtime/agent.sock", []Target{good}); err == nil {
			t.Fatalf("unsafe directory accepted: %q", directory)
		}
	}
}

func TestLabelsDoNotChangeSSHConfig(t *testing.T) {
	target := Target{ID: "machine-1", Name: "Database", Host: "127.0.0.1", Port: 22, Account: "diagnostics", PublicKey: publicKey(t), HostKey: publicKey(t)}
	before, err := Files("/managed", "/agents", []Target{target})
	if err != nil {
		t.Fatal(err)
	}
	labeled := target
	labeled.Aliases = []string{"db", "production database"}
	labeled.Description = "Primary database"
	after, err := Files("/managed", "/agents", []Target{labeled})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) || !SameSSHConfig([]Target{target}, []Target{labeled}) {
		t.Fatal("discovery labels changed SSH configuration")
	}
	for _, change := range []struct {
		name  string
		apply func(*Target)
	}{
		{"id", func(t *Target) { t.ID += "-new" }},
		{"name", func(t *Target) { t.Name += " new" }},
		{"host", func(t *Target) { t.Host = "127.0.0.2" }},
		{"port", func(t *Target) { t.Port++ }},
		{"account", func(t *Target) { t.Account = "other" }},
		{"public key", func(t *Target) { t.PublicKey = "other" }},
		{"host key", func(t *Target) { t.HostKey = "other" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			changed := target
			change.apply(&changed)
			if SameSSHConfig([]Target{target}, []Target{changed}) {
				t.Fatal("changed SSH field reused configuration")
			}
		})
	}
	if SameSSHConfig([]Target{target}, nil) {
		t.Fatal("removed target reused configuration")
	}
}

func TestEndpoint(t *testing.T) {
	for _, host := range []string{"10.20.30.40", "2001:db8::2", "db.example.com", "db-1.EXAMPLE.com"} {
		if err := ValidateEndpoint(host, 22); err != nil {
			t.Errorf("valid endpoint %q: %v", host, err)
		}
	}
	for _, host := range []string{"", "public", "host", "private", ".example.com", "*.example.com", "999.1.1.1", "01.2.3.4", "10.20.30.0/24", "fe80::1%eth0", "[2001:db8::2]", "db.example.com:22", "db.example.com\n", "bad_.example.com", "https://example.com", "-db.example.com"} {
		if err := ValidateEndpoint(host, 22); err == nil {
			t.Errorf("unsafe endpoint %q accepted", host)
		}
	}
	for _, port := range []int{0, -1, 65536} {
		if err := ValidateEndpoint("10.20.30.40", port); err == nil {
			t.Errorf("invalid port %d accepted", port)
		}
	}
	for _, port := range []int{1, 65535} {
		if err := ValidateEndpoint("10.20.30.40", port); err != nil {
			t.Errorf("valid port %d: %v", port, err)
		}
	}
}

func TestClientSupported(t *testing.T) {
	for _, output := range []string{"OpenSSH_8.9p1, OpenSSL 3.0", "OpenSSH_9.0p1", "OpenSSH_10.4p1"} {
		if !ClientSupported(output) {
			t.Errorf("supported version rejected: %q", output)
		}
	}
	for _, output := range []string{"OpenSSH_8.8p1", "OpenSSH_7.9", "OpenSSH_9", "OpenSSH_9.x", "Dropbear v2026.1", "", "garbage OpenSSH_10.4"} {
		if ClientSupported(output) {
			t.Errorf("unsupported version accepted: %q", output)
		}
	}
}
