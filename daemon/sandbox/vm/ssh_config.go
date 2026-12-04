package vm

import (
	"context"
	"fmt"
	"maps"
	"path"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

const (
	SSHRuntimeDir              = "/run/distributed-ssh"
	SSHConfigDir               = "/etc/distributed-ssh"
	SSHSocket                  = SSHRuntimeDir + "/agent.sock"
	LayerSSHAgent              = LayerMount + "/bin/distributed-ssh-agent"
	SSHGlobalGitConfigPathFile = SSHConfigDir + "/git-global-path"
)

// BeforeSetup runs after boot and before any clone or project setup command.
type BeforeSetup func(context.Context) error

type SSHUser struct{ Name, UID, GID, Home, XDGConfigHome string }

// ManagedSSHEnv is applied last to sandbox launches.
func ManagedSSHEnv(env map[string]string) map[string]string {
	out := maps.Clone(env)
	if out == nil {
		out = make(map[string]string)
	}
	out["SSH_AUTH_SOCK"] = SSHSocket
	return out
}

// SSHFiles contains public material only; replacement removes cleared identity
// fields and disabled signing by replacing the entire managed Git include.
func SSHFiles(snapshot sshkeys.Snapshot) (map[string]string, error) {
	// Defend root-owned paths and configuration syntax using the complete public
	// contract, including immutable IDs, explicit identity and selected keys.
	if err := sshkeys.ValidateSnapshot(snapshot); err != nil {
		return nil, fmt.Errorf("public SSH snapshot: %w", err)
	}
	files := map[string]string{"known_hosts": snapshot.KnownHosts, "allowed_signers": ""}
	keys := make(map[string]sshkeys.Key)
	for _, key := range snapshot.Keys {
		keys[key.ID] = key
		files[key.ID+".pub"] = strings.TrimSpace(key.PublicKey) + "\n"
	}
	var config strings.Builder
	if id := snapshot.AuthenticationKeyID; id != "" {
		// Selected authentication must have a pinned repository destination;
		// applying a key to every host would change the operator's authority.
		if snapshot.RepositoryEndpoint == nil {
			return nil, fmt.Errorf("the hub supplied no repository SSH endpoint; connect the repository's provider and restart the sandbox")
		}
		endpoint := snapshot.RepositoryEndpoint
		// The source URL supplies its user and port to OpenSSH. Do not change
		// image/user defaults for other SSH commands to the same host.
		fmt.Fprintf(&config, "Host %s\n  IdentityFile %s\n  IdentitiesOnly yes\n", endpoint.Host, path.Join(SSHConfigDir, id+".pub"))
	}
	fmt.Fprintf(&config, "Host *\n  IdentityAgent %s\n  UserKnownHostsFile %s/known_hosts\n  GlobalKnownHostsFile /dev/null\n  KnownHostsCommand none\n  VerifyHostKeyDNS no\n  NoHostAuthenticationForLocalhost no\n  StrictHostKeyChecking yes\n  BatchMode yes\n", SSHSocket, SSHConfigDir)
	files["config"] = config.String()
	var git strings.Builder
	if id := snapshot.SigningKeyID; id != "" {
		fmt.Fprintf(&git, "[gpg]\n\tformat = ssh\n[gpg \"ssh\"]\n\tallowedSignersFile = %s/allowed_signers\n", SSHConfigDir)
		files["allowed_signers"] = snapshot.CommitterEmail + " " + strings.TrimSpace(keys[id].PublicKey) + "\n"
	}
	// Each configured identity field overrides the image independently of signing.
	// Omitted fields keep the image user's own Git configuration.
	if snapshot.CommitterName != "" || snapshot.CommitterEmail != "" || snapshot.SigningKeyID != "" {
		git.WriteString("[user]\n")
		if snapshot.CommitterName != "" {
			fmt.Fprintf(&git, "\tname = %s\n", gitQuote(snapshot.CommitterName))
		}
		if snapshot.CommitterEmail != "" {
			fmt.Fprintf(&git, "\temail = %s\n", gitQuote(snapshot.CommitterEmail))
		}
		if id := snapshot.SigningKeyID; id != "" {
			fmt.Fprintf(&git, "\tsigningkey = %s\n", gitQuote(path.Join(SSHConfigDir, id+".pub")))
		}
	}
	fmt.Fprintf(&git, "[commit]\n\tgpgsign = %t\n", snapshot.SigningKeyID != "")
	files["gitconfig"] = git.String()
	return files, nil
}

func gitQuote(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\b", `\b`).Replace(value) + `"`
}

// SSHGlobalGitConfig is stable for the actual image user's configuration, before
// any project environment overrides. Its directory and file belong to that user so
// ordinary git config --global writes can acquire Git's adjacent lock file.
func SSHGlobalGitConfig(user SSHUser) string {
	return path.Join(user.XDGConfigHome, "distributed", "gitconfig")
}

// GitGlobalConfiguration seeds a new aggregate once. Later provisioning retains
// the aggregate's user writes and original source includes; it only moves the
// owned managed include back to the final position.
func GitGlobalConfiguration(user SSHUser, managed string) string {
	return "[include]\n\tpath = " + gitQuote(path.Join(user.XDGConfigHome, "git", "config")) +
		"\n\tpath = " + gitQuote(path.Join(user.Home, ".gitconfig")) +
		"\n\tpath = " + gitQuote(managed) + "\n"
}

// GitGlobalInstallScript uses Git's config editor and lock-file convention in
// the Linux guest, rather than parsing or regenerating user configuration. The guard
// hard link identifies our lock inode so late cleanup cannot unlink another
// writer's lock after our atomic publication.
func GitGlobalInstallScript(user SSHUser, managed string) string {
	config := SSHGlobalGitConfig(user)
	initial := GitGlobalConfiguration(user, managed)
	tail := "[include]\n\tpath = " + gitQuote(managed) + "\n"
	return fmt.Sprintf(`set -eu
umask 077
directory=%s
config=%s
managed=%s
mkdir -p "$directory"
chmod 700 "$directory"
# Defend the user's existing file: do not replace a symlink with an aggregate.
test ! -L "$config"
guard=$(mktemp "$directory/.git-global.XXXXXXXX")
# Keep staging separate: Git need not replace it when the include is absent.
work="$guard.work"
lock="$config.lock"
cleanup() {
  if [ -e "$guard" ] && [ "$lock" -ef "$guard" ]; then rm -f "$lock"; fi
  rm -f "$work" "$work.lock" "$guard"
}
trap cleanup EXIT
(set -C; : > "$work")
if ! ln -T "$guard" "$lock"; then
  printf 'managed Git entrypoint is locked by another writer\n' >&2
  exit 1
fi
if [ -e "$config" ]; then
  cat "$config" > "$work"
else
  printf '%%s' %s > "$work"
fi
if git config --file "$work" --no-includes --fixed-value --unset-all include.path "$managed"; then
  :
else
  status=$?
  # Git reports 5 when the user has removed the owned include.
  if [ "$status" -ne 5 ]; then exit "$status"; fi
fi
printf '\n%%s' %s >> "$work"
cat "$work" > "$lock"
chmod 600 "$lock"
mv -f "$lock" "$config"`, shellQuote(path.Dir(config)), shellQuote(config), shellQuote(managed), shellQuote(initial), shellQuote(tail))
}

func sshUserlandSupported(output string) bool {
	git, openssh := false, false
	for _, line := range strings.Split(output, "\n") {
		if version, ok := strings.CutPrefix(line, "git version "); ok {
			git = versionAtLeast(version, 2, 34)
		}
		if version, ok := strings.CutPrefix(line, "OpenSSH_"); ok {
			openssh = versionAtLeast(version, 9, 9)
		}
	}
	return git && openssh
}

func versionAtLeast(version string, wantMajor, wantMinor int) bool {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return false
	}
	minorText := parts[1]
	for i, c := range minorText {
		if c < '0' || c > '9' {
			minorText = minorText[:i]
			break
		}
	}
	minor, err := strconv.Atoi(minorText)
	return err == nil && (major > wantMajor || (major == wantMajor && minor >= wantMinor))
}
