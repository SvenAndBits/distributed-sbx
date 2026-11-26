// Package claudedesktop is the operator-machine helper that lists a hub's
// topics as SSH hosts in Claude Desktop and carries each SSH connection to a
// topic's guest sshd through hubd (ADR 0060, ADR 0061).
//
// It owns its state directory, one marked Include block in ~/.ssh/config and
// the sshConfigs entries of ~/.claude/settings.json whose id carries its hub
// prefix (IDL 0110).
package claudedesktop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// StateDirEnv overrides the state directory, for tests and for an operator
// who keeps it elsewhere.
const StateDirEnv = "DISTRIBUTED_CLAUDE_DESKTOP_DIR"

// Paths are the files the helper reads and writes.
type Paths struct {
	// Home is the operator's home: ~/.ssh and ~/.claude are below it.
	Home string
	// State is the helper's own directory.
	State string
}

// DefaultPaths are the paths below $HOME, with the state directory from
// StateDirEnv when it is set.
func DefaultPaths() (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, fmt.Errorf("find the home directory: %w", err)
	}
	state := os.Getenv(StateDirEnv)
	if state == "" {
		state = filepath.Join(home, ".config", "distributed", "claude-desktop")
	}
	// Caller configuration: these paths are written into OpenSSH
	// configuration, which resolves relative paths against ~/.ssh.
	if !filepath.IsAbs(home) || !filepath.IsAbs(state) {
		return Paths{}, errors.New("the home and state directories must be absolute paths")
	}
	return Paths{Home: home, State: state}, nil
}

// Credentials is the hub login.
func (p Paths) Credentials() string { return filepath.Join(p.State, "credentials.json") }

// LoggingOut is the login of a logout in progress: Logout moves the
// credentials here first, so sync stops at once, and reads the hub from here
// when it is run again after stopping part way.
func (p Paths) LoggingOut() string { return filepath.Join(p.State, "logging-out.json") }

// Key is the helper's private SSH key; Key()+".pub" is its public half.
func (p Paths) Key() string { return filepath.Join(p.State, "id_ed25519") }

// SSHConfig is the helper's own OpenSSH configuration, included from
// ~/.ssh/config.
func (p Paths) SSHConfig() string { return filepath.Join(p.State, "ssh_config") }

// KnownHosts holds the topics' host keys, written by connect.
func (p Paths) KnownHosts() string { return filepath.Join(p.State, "known_hosts") }

// Users caches each topic's login user, written by connect.
func (p Paths) Users() string { return filepath.Join(p.State, "users.json") }

// Created records what login created below ~/.ssh, so logout removes only
// that.
func (p Paths) Created() string { return filepath.Join(p.State, "created.json") }

// lock serialises the helper's own writes to its state between connect, sync
// and logout processes.
func (p Paths) lock() string { return filepath.Join(p.State, ".lock") }

// UserSSHDir is ~/.ssh.
func (p Paths) UserSSHDir() string { return filepath.Join(p.Home, ".ssh") }

// UserSSHConfig is ~/.ssh/config.
func (p Paths) UserSSHConfig() string { return filepath.Join(p.Home, ".ssh", "config") }

// ClaudeDir is ~/.claude, which the helper never creates.
func (p Paths) ClaudeDir() string { return filepath.Join(p.Home, ".claude") }

// Settings is ~/.claude/settings.json.
func (p Paths) Settings() string { return filepath.Join(p.Home, ".claude", "settings.json") }

// ensureState creates the state directory at 0700.
func (p Paths) ensureState() error {
	if err := os.MkdirAll(p.State, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", p.State, err)
	}
	// MkdirAll leaves an existing directory's mode; the directory holds the
	// hub token and the private key.
	if err := os.Chmod(p.State, 0o700); err != nil {
		return fmt.Errorf("restrict %s: %w", p.State, err)
	}
	return nil
}
