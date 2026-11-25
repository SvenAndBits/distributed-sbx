//go:build linux || darwin

package sshproof

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// Scheduled by the ordinary make ci / go test ./... path. No credential, cloud,
// provider registry or hypervisor is involved; every subprocess and socket is real.
func TestTerraformPrivateModuleThroughHubBackedAgent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	for _, tool := range []string{"go", "git", "ssh", "terraform"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("pinned devbox tool %s is required: %v", tool, err)
		}
	}
	hub := NewHub(t)
	const decoys = 4
	for index := range decoys {
		_, unrelated, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		block, err := ssh.MarshalPrivateKey(unrelated, "unrelated identity")
		if err != nil {
			t.Fatal(err)
		}
		hub.Import(t, pem.EncodeToMemory(block), "unrelated-"+strconv.Itoa(index))
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "host-only fixture")
	if err != nil {
		t.Fatal(err)
	}
	key := hub.Import(t, pem.EncodeToMemory(block), "Terraform authentication")
	sshPublic, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	socket, _, closeAgent := LocalAgent(t, ctx, hub)
	defer closeAgent()
	repository, commit := ModuleRepository(t, ctx)
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	server := ServeRepository(t, ctx, repository, []ssh.PublicKey{sshPublic})
	config := t.TempDir()
	identity, known := filepath.Join(config, "identity.pub"), filepath.Join(config, "known_hosts")
	write(identity, key.PublicKey)
	write(known, server.KnownHost)
	mirror := filepath.Join(config, "empty-provider-mirror")
	if err := os.Mkdir(mirror, 0o700); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(config, "terraform.rc")
	write(cli, "disable_checkpoint = true\nprovider_installation {\n  filesystem_mirror {\n    path = "+strconv.Quote(mirror)+"\n  }\n}\n")
	sshCommand := "ssh -F /dev/null -o BatchMode=yes -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o GlobalKnownHostsFile=/dev/null -o UserKnownHostsFile=" + shellWord(known) + " -i " + shellWord(identity)
	env := append(os.Environ(), "SSH_AUTH_SOCK="+socket, "GIT_SSH_COMMAND="+sshCommand, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "CHECKPOINT_DISABLE=1", "TF_IN_AUTOMATION=1", "TF_CLI_CONFIG_FILE="+cli)
	initModule := func(sock, failure string) {
		t.Helper()
		root := t.TempDir()
		write(filepath.Join(root, "main.tf"), "module \"private\" { source = \"git::ssh://git@"+server.Address+"/module.git?ref="+commit+"\" }\n")
		cmd := exec.CommandContext(ctx, "terraform", "init", "-backend=false", "-input=false", "-no-color")
		cmd.Dir, cmd.Env = root, append(append([]string{}, env...), "SSH_AUTH_SOCK="+sock, "TF_DATA_DIR="+filepath.Join(root, ".terraform"))
		before := server.Observations()
		out, err := cmd.CombinedOutput()
		after := server.Observations()
		if failure == "" && err != nil {
			t.Fatalf("private Terraform module init: %v\n%s", err, out)
		}
		if failure != "" {
			if err == nil || !strings.Contains(string(out), failure) {
				t.Fatalf("Terraform failed for a different reason than %q: %s", failure, out)
			}
			if after.Connections <= before.Connections || after.Authenticated != before.Authenticated || after.Uploads != before.Uploads {
				t.Fatal("negative control did not reach SSH and fail before authenticated upload-pack")
			}
		}
		if failure == "" {
			if after.Authenticated <= before.Authenticated || after.Uploads <= before.Uploads {
				t.Fatal("module init did not authenticate and run real upload-pack")
			}
			module, err := os.ReadFile(filepath.Join(root, ".terraform", "modules", "private", "main.tf"))
			if err != nil || string(module) != ModuleContents {
				t.Fatal("Terraform did not retrieve the private Git module")
			}
			if _, err := os.Stat(filepath.Join(root, ".terraform.lock.hcl")); !os.IsNotExist(err) {
				t.Fatal("provider-free fixture unexpectedly installed a provider")
			}
		}
	}
	initModule(filepath.Join(config, "absent-agent"), "Permission denied (publickey")
	initModule(socket, "")
	write(known, "")
	initModule(socket, "Host key verification failed")
	write(known, server.KnownHost)
	initModule(socket, "")
	// Open once, prove it works, delete through the real operator route, then
	// use that very connection again. No agent reconnect can hide stale custody.
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := connection.Close(); err != nil {
			t.Error(err)
		}
	}()
	client := agent.NewClient(connection)
	if keys, err := client.List(); err != nil || len(keys) != decoys+1 {
		t.Fatal("many-identity precondition was not established")
	}
	if _, err := client.Sign(sshPublic, []byte("before-removal")); err != nil {
		t.Fatal(err)
	}
	hub.DeleteKey(t, key.ID)
	if _, err := client.Sign(sshPublic, []byte("after-removal")); err == nil {
		t.Fatal("removed key signed on an existing agent connection")
	}
	initModule(socket, "Permission denied (publickey")
}

func shellWord(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
