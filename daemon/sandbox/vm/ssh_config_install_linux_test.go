package vm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The install script runs in Linux guests; this test exercises its real shell
// and Git without a VM. The tagged VM proof additionally establishes non-root
// ownership, production launch environment and persistence across a guest boot.
func TestGitGlobalInstallPreservesUserConfiguration(t *testing.T) {
	dir := t.TempDir()
	user := SSHUser{Home: dir, XDGConfigHome: filepath.Join(dir, "image xdg")}
	config := SSHGlobalGitConfig(user)
	managed := filepath.Join(dir, "managed signing")
	custom := filepath.Join(dir, "custom")
	xdg := filepath.Join(user.XDGConfigHome, "git", "config")
	home := filepath.Join(user.Home, ".gitconfig")
	if err := os.MkdirAll(filepath.Dir(xdg), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(file, data string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(file string) string {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write(xdg, "[core]\n\teditor = xdg-editor\n\tpager = xdg-pager\n")
	write(home, "[core]\n\teditor = home-editor\n")
	write(managed, "[commit]\n\tgpgsign = true\n")
	write(custom, "[alias]\n\tproof = status --short\n")
	originalXDG, originalHome := read(xdg), read(home)
	t.Setenv("HOME", user.Home)
	t.Setenv("XDG_CONFIG_HOME", user.XDGConfigHome)
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	install := func() ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), "bash", "-c", GitGlobalInstallScript(user, managed))
		cmd.Dir = dir
		return cmd.CombinedOutput()
	}
	provision := func() {
		t.Helper()
		if output, err := install(); err != nil {
			t.Fatalf("install global Git configuration: %v\n%s", err, output)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	provision()
	if git("config", "--get", "core.editor") != "home-editor" || git("config", "--get", "core.pager") != "xdg-pager" {
		t.Fatal("initial XDG/home precedence was not preserved")
	}
	git("config", "--global", "core.editor", "vim")
	git("config", "--global", "--add", "include.path", custom)
	git("config", "--global", "--add", "include.path", managed)
	const userTail = "\n[commit]\n\t# User-owned comment and later section.\n\tgpgsign = false\n"
	write(config, read(config)+userTail)
	if git("config", "--get", "core.editor") != "vim" || git("config", "--get", "commit.gpgsign") != "false" {
		t.Fatal("user global writes did not take effect before reprovisioning")
	}
	check := func() {
		t.Helper()
		if git("config", "--get", "core.editor") != "vim" || git("config", "--get", "alias.proof") != "status --short" {
			t.Fatal("reprovisioning lost user values or a custom source include")
		}
		if git("config", "--get", "commit.gpgsign") != "true" {
			t.Fatal("managed include did not restore signing precedence")
		}
		want := strings.Join([]string{xdg, home, custom, managed}, "\n")
		if got := git("config", "--global", "--no-includes", "--get-all", "include.path"); got != want {
			t.Fatalf("source includes or managed include count changed: %q", got)
		}
		data := read(config)
		if !strings.Contains(data, userTail) || !strings.HasSuffix(data, "[include]\n\tpath = "+gitQuote(managed)+"\n") {
			t.Fatal("user content was replaced or managed include was not physically last")
		}
		if read(xdg) != originalXDG || read(home) != originalHome {
			t.Fatal("provisioning edited original source files")
		}
	}
	for range 2 {
		provision()
		check()
	}
	// Git's absent-value exit must not publish an empty file when the user has
	// removed the owned include. Staging and the lock must be different inodes.
	git("config", "--global", "--no-includes", "--fixed-value", "--unset-all", "include.path", managed)
	provision()
	check()

	for _, lockType := range []string{"file", "directory"} {
		lock := config + ".lock"
		if lockType == "directory" {
			if err := os.Mkdir(lock, 0o700); err != nil {
				t.Fatal(err)
			}
		} else {
			write(lock, "another writer's staged configuration")
		}
		before := read(config)
		owner, err := os.Stat(lock)
		if err != nil {
			t.Fatal(err)
		}
		writer := exec.CommandContext(t.Context(), "git", "config", "--global", "core.editor", "blocked-editor")
		writer.Dir = dir
		if output, err := writer.CombinedOutput(); err == nil {
			t.Fatalf("Git did not recognize the %s lock: %s", lockType, output)
		}
		if output, err := install(); err == nil || !strings.Contains(string(output), "locked by another writer") {
			t.Fatalf("provisioning did not refuse the %s lock: %v\n%s", lockType, err, output)
		}
		current, err := os.Stat(lock)
		if err != nil || !os.SameFile(owner, current) || read(config) != before {
			t.Fatal("failed provisioning replaced the lock or published configuration")
		}
		if lockType == "file" && read(lock) != "another writer's staged configuration" {
			t.Fatal("failed provisioning changed another writer's staged content")
		}
		entries, err := os.ReadDir(filepath.Dir(config))
		if err != nil || len(entries) != 2 {
			t.Fatal("failed provisioning left staging files behind")
		}
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
	}
	before := read(config)
	if err := os.Rename(config, config+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(config+".saved", config); err != nil {
		t.Fatal(err)
	}
	if output, err := install(); err == nil {
		t.Fatalf("provisioning replaced a user-controlled symlink: %s", output)
	}
	if target, err := os.Readlink(config); err != nil || target != config+".saved" || read(config) != before {
		t.Fatal("failed provisioning changed the symlink or its target")
	}
}
