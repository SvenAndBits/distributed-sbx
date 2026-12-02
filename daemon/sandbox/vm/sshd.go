package vm

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

// The node-managed guest sshd (ADR 0060, IDL 0108, IDL 0109).
const (
	// GuestSSHDPort is the reserved guest-loopback port the node's sshd listens
	// on. Below Linux's ephemeral range (32768-60999), so an outgoing
	// connection never holds it, and outside the ports development servers
	// and the image's own sshd (22, 2222) commonly take.
	GuestSSHDPort = 29022
	// GuestSSHDDir holds the node's sshd configuration, host key, authorized
	// keys and session entry. A sibling of SSHConfigDir, which belongs to the
	// guest's SSH client. Root-owned and 0755: sshd reads authorized_keys as the
	// login user, and the session entry runs as that user.
	GuestSSHDDir = "/etc/distributed-sshd"
	// GuestSSHDRuntimeDir is the unit's RuntimeDirectory, holding the pid file.
	GuestSSHDRuntimeDir = "/run/distributed-sshd"
	// GuestSSHDKeyLimit caps authorized_keys. A helper keeps one key until its
	// logout; the cap bounds the file across logins without tracking which
	// keys are retired (IDL 0108). The oldest lines are dropped first.
	GuestSSHDKeyLimit = 8

	// guestSSHDMissingStatus is sshd_ensure.sh's exit status when the image has
	// no sshd (EX_UNAVAILABLE).
	guestSSHDMissingStatus = 69
	// guestSSHDLockedStatus is sshd_ensure.sh's exit status when the login
	// user's shadow entry is locked (EX_CONFIG).
	guestSSHDLockedStatus  = 78
	guestSSHDHostKeyMarker = "distributed-sshd-host-key="
)

// ErrGuestSSHDMissing: the topic's image has no sshd binary.
var ErrGuestSSHDMissing = errors.New("sandbox image has no sshd; install openssh-server in the image")

// ErrGuestSSHDUserLocked: the image's login user has a locked shadow entry
// (`!`, which useradd writes by default). sshd runs with UsePAM no and then
// refuses every login of a locked account, public-key login included. The
// error a connect returns is a GuestSSHDUserLockedError naming the user.
var ErrGuestSSHDUserLocked = errors.New("sandbox image login user is locked for SSH login")

// GuestSSHDUserLockedError is ErrGuestSSHDUserLocked for one login user.
type GuestSSHDUserLockedError struct{ User string }

func (e GuestSSHDUserLockedError) Error() string {
	return fmt.Sprintf("the image's login user %s is locked for SSH login; rebuild the image from distributed-sandbox 3.0.0 or run usermod -p '*' %s in its Dockerfile", e.User, e.User)
}

func (GuestSSHDUserLockedError) Is(target error) bool { return target == ErrGuestSSHDUserLocked }

// GuestSSHD is what a connect needs to reach the guest's sshd.
type GuestSSHD struct {
	User     string   // the image's login user
	HostKeys []string // public host key lines, "ssh-ed25519 AAAA…", no hostname column
}

//go:embed sshd_ensure.sh
var guestSSHDEnsureScript string

//go:embed sshd_session.sh
var guestSSHDSessionScript string

// guestSSHDConfig is the node-written sshd_config. It ignores the image's own
// /etc/ssh entirely.
//
// The session environment reaches sessions through ForceCommand: the session
// entry sources session.env, enters the start directory and execs the client's
// command or a login shell in the user's shell. sshd's own mechanisms cannot
// carry it: SetEnv and the authorized_keys environment= option are single
// config lines, so a value with a newline (a certificate in env.vars) cannot be
// expressed, and neither can change the start directory. The price is SFTP:
// ForceCommand applies to subsystems too, so internal-sftp cannot be used and
// the subsystem is the image's sftp-server binary, which the session entry
// runs like any other command.
func guestSSHDConfig(dir, run, user string, port int) string {
	lines := []string{
		"# Written by distributed-node on every SSH connect; changes are overwritten.",
		"ListenAddress 127.0.0.1",
		"Port " + strconv.Itoa(port),
		"HostKey " + path.Join(dir, "ssh_host_ed25519_key"),
		"PidFile " + path.Join(run, "sshd.pid"),
		"AuthorizedKeysFile " + path.Join(dir, "authorized_keys"),
		"AllowUsers " + user,
		"PasswordAuthentication no",
		"KbdInteractiveAuthentication no",
		"PermitRootLogin no",
		"UsePAM no",
		"PermitUserEnvironment no",
		"PermitUserRC no",
		// ForceCommand covers sessions, not forwarding channels. The client
		// may forward to guest ports (-L, -W); the guest gets no listener on
		// the operator's side (-R), no agent, X11, tunnel or Unix socket
		// forwarding (IDL 0109).
		"AllowTcpForwarding local",
		"GatewayPorts no",
		"AllowAgentForwarding no",
		"AllowStreamLocalForwarding no",
		"X11Forwarding no",
		"PermitTunnel no",
		"ForceCommand " + path.Join(dir, "session"),
		"Subsystem sftp " + path.Join(dir, "sftp-server"),
	}
	return strings.Join(lines, "\n") + "\n"
}

// guestSSHDLaunchEnv completes a launch environment for an SSH session the way
// the runtime completes it for a terminal's guest exec. A terminal's exec runs
// in the image's environment — the sandbox config's env, which includes the
// image's defaults, PATH among them — with the launch environment merged over
// it and the locale normalised (guestTerminalLocale). An SSH session starts
// from sshd's own minimal environment instead, so the session file carries the
// image's environment too. TERM is the SSH client's to set.
func guestSSHDLaunchEnv(configJSON string, launch map[string]string) (map[string]string, error) {
	var config struct {
		Env []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"env"`
	}
	if err := json.Unmarshal([]byte(configJSON), &config); err != nil {
		return nil, fmt.Errorf("decode sandbox environment for the SSH session: %w", err)
	}
	env := make(map[string]string, len(config.Env)+len(launch))
	for _, entry := range config.Env {
		env[entry.Key] = entry.Value
	}
	delete(env, "TERM")
	localised, err := guestTerminalLocale(configJSON, launch)
	if err != nil {
		return nil, err
	}
	maps.Copy(env, localised)
	return env, nil
}

var guestEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// guestSSHDSessionOwned are the variables sshd sets for the session itself.
// The session entry also keeps its own variables under
// guestSSHDSessionInternalPrefix.
var guestSSHDSessionOwned = []string{"SSH_ORIGINAL_COMMAND", "SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"}

const guestSSHDSessionInternalPrefix = "distributed_sshd_"

// guestSSHDShellReadonly are the variables bash makes readonly. On an image
// whose /bin/sh is bash, `export UID=…` in session.env is an error that ends
// the session entry, so every SSH session would fail while terminals work.
var guestSSHDShellReadonly = []string{"BASHOPTS", "BASH_VERSINFO", "EUID", "PPID", "SHELLOPTS", "UID"}

// guestSSHDSessionEnv is session.env: one shell-quoted export per variable,
// sorted, then the start directory. Single quotes carry any byte except NUL,
// including newlines.
func guestSSHDSessionEnv(env map[string]string, startDir string) (string, error) {
	if startDir != "" && !path.IsAbs(startDir) {
		return "", fmt.Errorf("SSH session start directory must be absolute, not %q", startDir)
	}
	names := make([]string, 0, len(env))
	for name := range env {
		// Caller validation: a declared or image variable of these names would
		// replace the client's command, its connection details or the session
		// entry's own state, or, readonly in bash, end the session entry. They
		// are dropped, not refused: the session or the shell sets them, so the
		// topic's value has no meaning here.
		if slices.Contains(guestSSHDSessionOwned, name) || slices.Contains(guestSSHDShellReadonly, name) ||
			strings.HasPrefix(name, guestSSHDSessionInternalPrefix) {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	var b strings.Builder
	b.WriteString("# Written by distributed-node on every SSH connect: the topic's terminal environment.\n")
	for _, name := range names {
		value := env[name]
		// Caller validation: a name is spliced into a shell script unquoted.
		if !guestEnvName.MatchString(name) {
			return "", fmt.Errorf("SSH session environment variable name %q is not a shell name", name)
		}
		if strings.ContainsRune(value, 0) {
			return "", fmt.Errorf("SSH session environment variable %s contains a NUL byte", name)
		}
		fmt.Fprintf(&b, "export %s=%s\n", name, shellQuote(value))
	}
	if strings.ContainsRune(startDir, 0) {
		return "", errors.New("SSH session start directory contains a NUL byte")
	}
	fmt.Fprintf(&b, "%sstart_dir=%s\n", guestSSHDSessionInternalPrefix, shellQuote(startDir))
	return b.String(), nil
}

// guestSSHDAuthorizedKey is one public key reduced to "type base64": no
// options, no comment, no second line. Empty stays empty.
func guestSSHDAuthorizedKey(line string) (string, error) {
	if strings.TrimSpace(line) == "" {
		return "", nil
	}
	if strings.ContainsAny(strings.TrimRight(line, "\n"), "\r\n") {
		return "", errors.New("authorized key must be one line")
	}
	key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return "", fmt.Errorf("parse authorized key: %w", err)
	}
	// Caller validation: options such as command= would change what the key may do.
	if len(options) > 0 || len(rest) > 0 {
		return "", errors.New("authorized key must be a single public key without options")
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), nil
}

var guestUserName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9._-]*\$?$`)

// guestSSHDScriptEnv is the environment sshd_ensure.sh runs with, and
// session.env, which the script reads from its standard input. session.env
// carries the whole topic environment, so it does not travel as an
// environment variable: Linux caps one variable at 128 KiB (MAX_ARG_STRLEN).
func guestSSHDScriptEnv(dir, run, user string, port int, authorizedKey string, env map[string]string, startDir string) (map[string]string, string, error) {
	// Caller validation: the name becomes an AllowUsers pattern and a script argument.
	if !guestUserName.MatchString(user) {
		return nil, "", fmt.Errorf("image login user %q is not a valid user name", user)
	}
	key, err := guestSSHDAuthorizedKey(authorizedKey)
	if err != nil {
		return nil, "", err
	}
	session, err := guestSSHDSessionEnv(env, startDir)
	if err != nil {
		return nil, "", err
	}
	return map[string]string{
		"DISTRIBUTED_SSHD_DIR":            dir,
		"DISTRIBUTED_SSHD_RUN":            run,
		"DISTRIBUTED_SSHD_USER":           user,
		"DISTRIBUTED_SSHD_PORT":           strconv.Itoa(port),
		"DISTRIBUTED_SSHD_KEY_LIMIT":      strconv.Itoa(GuestSSHDKeyLimit),
		"DISTRIBUTED_SSHD_AUTHORIZED_KEY": key,
		"DISTRIBUTED_SSHD_CONFIG":         guestSSHDConfig(dir, run, user, port),
		"DISTRIBUTED_SSHD_SESSION":        guestSSHDSessionScript,
		"DISTRIBUTED_SSHD_SESSION_BYTES":  strconv.Itoa(len(session)),
		"DISTRIBUTED_SSHD_SHADOW":         "/etc/shadow",
	}, session, nil
}

// guestSSHDResult reads sshd_ensure.sh's outcome.
func guestSSHDResult(user, stdout, stderr string, status int) (GuestSSHD, error) {
	switch status {
	case 0:
	case guestSSHDMissingStatus:
		return GuestSSHD{}, ErrGuestSSHDMissing
	case guestSSHDLockedStatus:
		return GuestSSHD{}, GuestSSHDUserLockedError{User: user}
	default:
		return GuestSSHD{}, fmt.Errorf("start guest sshd: exit status %d: %s", status, strings.TrimSpace(stderr))
	}
	result := GuestSSHD{User: user}
	for line := range strings.SplitSeq(stdout, "\n") {
		text, ok := strings.CutPrefix(strings.TrimSpace(line), guestSSHDHostKeyMarker)
		if !ok {
			continue
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(text))
		if err != nil {
			return GuestSSHD{}, fmt.Errorf("parse guest sshd host key: %w", err)
		}
		result.HostKeys = append(result.HostKeys, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))))
	}
	if len(result.HostKeys) == 0 {
		return GuestSSHD{}, errors.New("start guest sshd: no host key reported")
	}
	return result, nil
}

// GuestSSHDListener reports whether a listening socket is the node's guest
// sshd, which the topic's port list hides. Only the node's own sshd is hidden:
// the process must run with the node-written configuration, which OpenSSH
// keeps in its listener's process title.
func GuestSSHDListener(port int, command string) bool {
	return port == GuestSSHDPort && strings.Contains(command, path.Join(GuestSSHDDir, "sshd_config"))
}
