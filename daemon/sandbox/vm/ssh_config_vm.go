//go:build sandboxvm

package vm

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// ProvisionSSH resolves the image user through passwd, not project-controlled
// HOME, and installs only public restart-pinned configuration.
func (m *Manager) ProvisionSSH(ctx context.Context, topic string, generation uint64, snapshot sshkeys.Snapshot) (SSHUser, error) {
	release, err := m.locks.acquire(ctx, protocol.TopicResourceIdentity(topic, generation))
	if err != nil {
		return SSHUser{}, err
	}
	defer release()
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return SSHUser{}, err
	}
	return provisionSSH(ctx, sb, snapshot)
}

// resolveSSHUser asks the guest for the image's effective user through passwd.
func resolveSSHUser(ctx context.Context, sb *microsandbox.Sandbox) (SSHUser, error) {
	// No project environment is supplied to this probe. XDG_CONFIG_HOME is the
	// image user's configuration, not an overlay from the project environment.
	out, err := sb.Shell(ctx, `uid=$(id -u) && gid=$(id -g) && entry=$(getent passwd "$uid") && printf '%s\n%s\n%s\n%s\n' "$uid" "$gid" "$entry" "${XDG_CONFIG_HOME-}"`)
	if err != nil {
		return SSHUser{}, fmt.Errorf("resolve SSH image user: %w", err)
	}
	lines := strings.Split(strings.TrimSuffix(out.Stdout(), "\n"), "\n")
	if out.ExitCode() != 0 || len(lines) != 4 {
		return SSHUser{}, fmt.Errorf("image must resolve its effective user through passwd")
	}
	fields := strings.Split(lines[2], ":")
	if len(fields) != 7 || !path.IsAbs(fields[5]) || strings.ContainsAny(fields[5], "\n\r\x00") {
		return SSHUser{}, fmt.Errorf("image user has no absolute home")
	}
	for _, number := range lines[:2] {
		if _, err := strconv.ParseUint(number, 10, 32); err != nil {
			return SSHUser{}, fmt.Errorf("invalid image user id: %w", err)
		}
	}
	xdg := lines[3]
	if xdg == "" {
		// This is Git/XDG's specified default when the image leaves it unset.
		xdg = path.Join(fields[5], ".config")
	}
	if !path.IsAbs(xdg) || strings.ContainsAny(xdg, "\n\r\x00") {
		return SSHUser{}, fmt.Errorf("image XDG_CONFIG_HOME must be an absolute configuration directory")
	}
	return SSHUser{Name: fields[0], UID: lines[0], GID: lines[1], Home: fields[5], XDGConfigHome: xdg}, nil
}

func provisionSSH(ctx context.Context, sb *microsandbox.Sandbox, snapshot sshkeys.Snapshot) (SSHUser, error) {
	user, err := resolveSSHUser(ctx, sb)
	if err != nil {
		return SSHUser{}, err
	}
	if len(snapshot.Keys) > 0 || snapshot.AdditionalKnownHosts != "" {
		// Defend the selected image contract; never install tools into operator VMs.
		check, err := sb.Shell(ctx, `git --version && ssh -V 2>&1 && command -v ssh-keygen >/dev/null`)
		if err != nil {
			return user, fmt.Errorf("SSH userland probe: %w", err)
		}
		if check.ExitCode() != 0 || !sshUserlandSupported(check.Stdout()) {
			return user, fmt.Errorf("managed SSH requires Git >=2.34 and OpenSSH >=9.9; update the sandbox image")
		}
	}
	files, err := SSHFiles(snapshot)
	if err != nil {
		return user, err
	}
	root := microsandbox.WithExecUser("0")
	setup := fmt.Sprintf("test ! -L %s && test ! -L %s && mkdir -p %s %s && chown 0:0 %s && chmod 755 %s && chmod 700 %s && chown %s:%s %s", SSHConfigDir, SSHRuntimeDir, SSHConfigDir, SSHRuntimeDir, SSHConfigDir, SSHConfigDir, SSHRuntimeDir, user.UID, user.GID, SSHRuntimeDir)
	if result, err := sb.Shell(ctx, setup, root); err != nil {
		return user, fmt.Errorf("create SSH service directories: %w", err)
	} else if result.ExitCode() != 0 {
		return user, fmt.Errorf("cannot protect SSH service directories")
	}
	for name, content := range files {
		file := path.Join(SSHConfigDir, name)
		if err := writeSSHPublicFile(ctx, sb, file, []byte(content)); err != nil {
			return user, err
		}
	}
	// The user's existing configuration survives. The managed SSH include comes
	// first because OpenSSH uses the first obtained value, including image config.
	sshdir := path.Join(user.Home, ".ssh")
	sshconfig := path.Join(sshdir, "config")
	// Read and replace the user's file as that user, entirely inside the guest.
	// Root must neither follow a user-controlled symlink nor capture its contents
	// in exec stdout. Both includes are replaced atomically, never truncated.
	install := fmt.Sprintf(`set -eu
directory=%s
config=%s
mkdir -p "$directory"
chmod 700 "$directory"
tmp=$(mktemp "$directory/.distributed-ssh.XXXXXXXX")
trap 'rm -f "$tmp"' EXIT
printf 'Include %s/config\n' > "$tmp"
if [ -e "$config" ] || [ -L "$config" ]; then
  sed '1{\|^Include %s/config$|d;}' "$config" >> "$tmp"
fi
chmod 600 "$tmp"
mv -f "$tmp" "$config"
trap - EXIT`, shellQuote(sshdir), shellQuote(sshconfig), SSHConfigDir, SSHConfigDir)
	if result, err := sb.Shell(ctx, install, microsandbox.WithExecUser(user.UID)); err != nil {
		return user, fmt.Errorf("install user SSH include: %w", err)
	} else if result.ExitCode() != 0 {
		return user, fmt.Errorf("cannot safely replace user SSH configuration")
	}
	// This runs as the image user and preserves normal --global writes. Publish
	// the root-owned path pointer only after the user-owned aggregate is complete.
	gitInstall, err := sb.Shell(ctx, GitGlobalInstallScript(user, SSHConfigDir+"/gitconfig"), microsandbox.WithExecUser(user.UID))
	if err != nil {
		return user, fmt.Errorf("reconcile user-owned Git entrypoint: %w", err)
	}
	if gitInstall.ExitCode() != 0 {
		return user, fmt.Errorf("cannot reconcile user-owned Git entrypoint (an active Git writer may hold its lock)")
	}
	if err := writeSSHPublicFile(ctx, sb, SSHGlobalGitConfigPathFile, []byte(SSHGlobalGitConfig(user))); err != nil {
		return user, err
	}
	return user, nil
}

func writeSSHPublicFile(ctx context.Context, sb *microsandbox.Sandbox, file string, data []byte) (result error) {
	temporary := file + ".next-" + rand.Text()
	defer func() {
		if result == nil {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		exists, err := sb.FS().Exists(cleanup, temporary)
		if err != nil {
			result = errors.Join(result, err)
			return
		}
		if exists {
			result = errors.Join(result, sb.FS().Remove(cleanup, temporary))
		}
	}()
	if err := sb.FS().Write(ctx, temporary, data); err != nil {
		return fmt.Errorf("stage public SSH configuration: %w", err)
	}
	out, err := sb.Shell(ctx, "chmod 644 "+shellQuote(temporary), microsandbox.WithExecUser("0"))
	if err != nil {
		return fmt.Errorf("protect staged SSH configuration: %w", err)
	}
	if out.ExitCode() != 0 {
		return fmt.Errorf("cannot protect staged SSH configuration")
	}
	if err := sb.FS().Rename(ctx, temporary, file); err != nil {
		return fmt.Errorf("replace public SSH configuration: %w", err)
	}
	return nil
}

func guestSSHEnv(ctx context.Context, sb *microsandbox.Sandbox, env map[string]string) (map[string]string, error) {
	env = ManagedSSHEnv(env)
	file := SSHGlobalGitConfigPathFile
	exists, err := sb.FS().Exists(ctx, file)
	if err != nil {
		return nil, fmt.Errorf("inspect managed SSH configuration: %w", err)
	}
	// Raw runtime VMs need not have been through topic provisioning. Their
	// ordinary Git config is not an unsigned decision: the node's bootstrap
	// separately refuses a missing applied binding.
	if !exists {
		return env, nil
	}
	config, err := sb.FS().ReadString(ctx, file)
	if err != nil {
		return nil, fmt.Errorf("read managed Git entrypoint path: %w", err)
	}
	// Defend launches against malformed persisted provisioning metadata.
	if !path.IsAbs(config) || strings.ContainsAny(config, "\r\n\x00") {
		return nil, errors.New("invalid managed Git entrypoint path; restart the sandbox")
	}
	env["GIT_CONFIG_GLOBAL"] = config
	return env, nil
}
