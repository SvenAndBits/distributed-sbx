package vm

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

func TestSSHManagedGitIncludeReplacesOnlyManagedIdentity(t *testing.T) {
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := sshkeys.Snapshot{Keys: []sshkeys.Key{{ID: "key", Label: "Proof", PublicKey: string(ssh.MarshalAuthorizedKey(key)), Algorithm: key.Type(), Fingerprint: ssh.FingerprintSHA256(key), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}}, KnownHosts: sshkeys.BundledKnownHosts(), Settings: sshkeys.Settings{SigningKeyID: "key", CommitterName: `Proof "Name"`, CommitterEmail: "proof@example.test"}}
	files, err := SSHFiles(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(files["config"], "IdentitiesOnly") {
		t.Fatal("signing-only selection added an authentication pin")
	}
	dir := t.TempDir()
	managed := filepath.Join(dir, "managed")
	config := filepath.Join(dir, "gitconfig")
	user := SSHUser{Home: dir, XDGConfigHome: filepath.Join(dir, "image-xdg")}
	if err := os.MkdirAll(filepath.Join(user.XDGConfigHome, "git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(user.XDGConfigHome, "git", "config"), []byte("[core]\n\tpager = xdg-only\n\teditor = xdg-editor\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "early"), []byte("[commit]\n\tgpgsign = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	imageConfig := "[include]\n\tpath = early\n[commit]\n\tgpgsign = false\n[user]\n\tname = Image User\n[core]\n\teditor = preserved\n"
	if err := os.WriteFile(filepath.Join(dir, ".gitconfig"), []byte(imageConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managed, []byte(files["gitconfig"]), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(GitGlobalConfiguration(user, managed)), 0o600); err != nil {
		t.Fatal(err)
	}
	get := func(key string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", "config", "--file", config, "--includes", "--get", key)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git config %s: %v", key, err)
		}
		return strings.TrimSpace(string(out))
	}
	if get("user.name") != snapshot.CommitterName || get("user.email") != snapshot.CommitterEmail || get("gpg.format") != "ssh" || get("commit.gpgsign") != "true" {
		t.Fatal("real Git did not read managed signing identity")
	}
	snapshot.SigningKeyID = ""
	files, err = SSHFiles(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managed, []byte(files["gitconfig"]), 0o600); err != nil {
		t.Fatal(err)
	}
	if get("commit.gpgsign") != "false" || get("core.editor") != "preserved" || get("core.pager") != "xdg-only" {
		t.Fatal("disabled signing changed unrelated Git configuration")
	}
	if get("user.name") != snapshot.CommitterName || get("user.email") != snapshot.CommitterEmail {
		t.Fatal("disabling signing did not retain the managed identity")
	}
	if data, err := os.ReadFile(filepath.Join(dir, ".gitconfig")); err != nil || string(data) != imageConfig {
		t.Fatal("managed aggregation edited user configuration")
	}
	if files["allowed_signers"] != "" {
		t.Fatal("disabled signing retained managed verification identity")
	}
	snapshot.CommitterName, snapshot.CommitterEmail = "", ""
	files, err = SSHFiles(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managed, []byte(files["gitconfig"]), 0o600); err != nil {
		t.Fatal(err)
	}
	if get("user.name") != "Image User" {
		t.Fatal("clearing the managed identity did not restore the image user's name")
	}
}

func TestSSHUnsignedGitIdentity(t *testing.T) {
	for _, tc := range []struct {
		label, name, email string
	}{
		{label: "empty"},
		{label: "name only", name: `Unsigned "Name"`},
		{label: "email only", email: "unsigned@example.test"},
		{label: "full", name: `Unsigned "Name"`, email: "unsigned@example.test"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			files, err := SSHFiles(sshkeys.Snapshot{
				Keys:       []sshkeys.Key{},
				KnownHosts: sshkeys.BundledKnownHosts(),
				Settings:   sshkeys.Settings{CommitterName: tc.name, CommitterEmail: tc.email},
			})
			if err != nil {
				t.Fatal(err)
			}
			managed := filepath.Join(t.TempDir(), "managed")
			if err := os.WriteFile(managed, []byte(files["gitconfig"]), 0o600); err != nil {
				t.Fatal(err)
			}
			get := func(file, key, want string) {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), "git", "config", "--file", file, "--includes", "--get", key)
				out, err := cmd.Output()
				if want == "" {
					// Git's exit code 1 means the omitted managed field is absent.
					var exit *exec.ExitError
					if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(out) != 0 {
						t.Fatalf("git config %s: got %q, %v; want absent", key, out, err)
					}
					return
				}
				if err != nil || strings.TrimSuffix(string(out), "\n") != want {
					t.Fatalf("git config %s: got %q, %v; want %q", key, out, err, want)
				}
			}
			get(managed, "user.name", tc.name)
			get(managed, "user.email", tc.email)
			get(managed, "commit.gpgsign", "false")
			get(managed, "user.signingkey", "")
			get(managed, "gpg.format", "")
			if files["allowed_signers"] != "" {
				t.Fatal("unsigned identity emitted allowed signers")
			}
			config := filepath.Join(t.TempDir(), "gitconfig")
			if err := os.WriteFile(config, []byte("[user]\n\tname = Image User\n\temail = image@example.test\n[commit]\n\tgpgsign = true\n[include]\n\tpath = "+gitQuote(managed)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			wantName, wantEmail := tc.name, tc.email
			if wantName == "" {
				wantName = "Image User"
			}
			if wantEmail == "" {
				wantEmail = "image@example.test"
			}
			get(config, "user.name", wantName)
			get(config, "user.email", wantEmail)
			get(config, "commit.gpgsign", "false")
		})
	}
}

func TestSSHUserlandFloor(t *testing.T) {
	for _, tc := range []struct {
		output string
		want   bool
	}{{"git version 2.34.0\nOpenSSH_9.9p2, OpenSSL", true}, {"git version 2.33.9\nOpenSSH_9.9p2", false}, {"git version 2.47.2\nOpenSSH_9.8p1", false}, {"git version 3.0\nOpenSSH_10.0p1", true}, {"git version 2.47.2\nnot found", false}} {
		if got := sshUserlandSupported(tc.output); got != tc.want {
			t.Errorf("userland %q = %v", tc.output, got)
		}
	}
}
