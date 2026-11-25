package opencodeserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// CommandTimeout bounds one OpenCode CLI query. A query starts the CLI's
// runtime and reads one small file; it does not contact a server.
const CommandTimeout = 30 * time.Second

// Location is where native OpenCode keeps its store and its global
// configuration for one environment.
type Location struct {
	Database, DataDirectory, ConfigDir, StateDirectory string
	// Env is the environment OpenCode's background service runs with: the
	// starting client's environment with the service configuration's env
	// applied, which is how `opencode service` spawns it.
	Env []string
}

// Locate asks the opencode on env's PATH where its files are. It reads the env
// `opencode service set env` stored (`opencode service get env`), applies it to
// env as `opencode service` does when it spawns the service, and reads the
// paths that environment resolves to (`opencode debug paths`). OpenCode
// creates its global directories when it runs; the database may not exist yet.
//
// An opencode that is not a supported stable V2 release fails Locate before
// any other query, so no caller writes into or installs for OpenCode V1. The
// error wraps exec.ErrNotFound only when no opencode is on env's PATH.
//
// OpenCode answers for the environment it is given, not for a running
// service's: the result matches the service only when env, with the stored
// service env applied, sets XDG_DATA_HOME, XDG_CONFIG_HOME, XDG_STATE_HOME,
// OPENCODE_CONFIG_DIR and OPENCODE_DB as the service's environment does.
//
// OpenCode creates its data, configuration, state, log and cache directories
// under env's HOME and XDG directories on every invocation. A caller running as
// root for another user's OpenCode passes that user as as, so those
// directories belong to that user; nil runs the CLI as this process's user.
func Locate(ctx context.Context, env []string, as *syscall.Credential) (Location, error) {
	executable, err := lookPath(env)
	if err != nil {
		return Location{}, err
	}
	if err := RequireSupported(ctx, executable, env, as); err != nil {
		return Location{}, err
	}
	output, err := run(ctx, executable, env, as, "service", "get", "env")
	if err != nil {
		return Location{}, err
	}
	var serviceEnv map[string]string
	if err := json.Unmarshal(output, &serviceEnv); err != nil {
		return Location{}, fmt.Errorf("parse `opencode service get env` output: %w", err)
	}
	merged := slices.Clone(env)
	for _, key := range slices.Sorted(maps.Keys(serviceEnv)) {
		merged = slices.DeleteFunc(merged, func(entry string) bool { return strings.HasPrefix(entry, key+"=") })
		merged = append(merged, key+"="+serviceEnv[key])
	}
	output, err = run(ctx, executable, merged, as, "debug", "paths")
	if err != nil {
		return Location{}, err
	}
	paths := make(map[string]string)
	for line := range strings.Lines(string(output)) {
		// Each line is a name padded to a column, then the path.
		name, path, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		paths[name] = strings.TrimLeft(path, " ")
	}
	location := Location{Database: paths["db"], DataDirectory: paths["data"], ConfigDir: paths["config"], StateDirectory: paths["state"], Env: merged}
	for _, name := range []string{"db", "data", "config", "state"} {
		// Caller validation: OPENCODE_DB=:memory: cannot hold persistent
		// credentials or archives, and a relative OPENCODE_CONFIG_DIR resolves
		// against whichever directory the service was started in.
		if !filepath.IsAbs(paths[name]) {
			return Location{}, fmt.Errorf("`opencode debug paths` reports %s %q, not an absolute path", name, paths[name])
		}
	}
	return location, nil
}

// lookPath finds opencode on env's PATH, not this process's. The error wraps
// exec.ErrNotFound when no PATH entry holds it.
func lookPath(env []string) (string, error) {
	var path string
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			path = value
		}
	}
	for _, dir := range filepath.SplitList(path) {
		// Caller validation: a relative PATH entry depends on this process's cwd.
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, "opencode")
		info, err := os.Stat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("inspect %s: %w", candidate, err)
		}
		if info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("opencode is not on PATH %q: %w", path, exec.ErrNotFound)
}

// Version is what `opencode --version` prints, run with env as as (nil: this
// process's user). It creates OpenCode's directories as Locate's queries do.
func Version(ctx context.Context, executable string, env []string, as *syscall.Credential) (string, error) {
	output, err := run(ctx, executable, env, as, "--version")
	return strings.TrimSpace(string(output)), err
}

// RequireSupported fails unless the opencode at executable reports a stable
// version at MinimumVersion or newer.
func RequireSupported(ctx context.Context, executable string, env []string, as *syscall.Credential) error {
	output, err := Version(ctx, executable, env, as)
	if err != nil {
		return fmt.Errorf("could not determine the version of OpenCode at %s; install the stable OpenCode CLI %s or newer: %w", executable, MinimumVersion, err)
	}
	// Version handling: V1, prereleases and unrecognized builds lack the native V2 APIs and store.
	if CheckVersion(output) != nil {
		version := strings.TrimPrefix(strings.TrimPrefix(output, "opencode "), "v")
		return fmt.Errorf("OpenCode %s at %s is not supported; install the stable OpenCode CLI %s or newer", commandDiagnostic(version, env), executable, MinimumVersion)
	}
	return nil
}

// run runs one OpenCode CLI query with env as as (nil: this process's user)
// and returns its standard output. The query starts in env's HOME, or in "/"
// when env sets none: OpenCode reads its starting directory, and this
// process's may not be readable by as (a root doctor's /root).
func run(ctx context.Context, executable string, env []string, as *syscall.Credential, args ...string) ([]byte, error) {
	stdout, _, err := runWithDiagnostics(ctx, executable, env, as, args...)
	return stdout, err
}

// runWithDiagnostics also retains bounded, redacted stderr for callers that
// validate the native command's result after it exits successfully.
func runWithDiagnostics(ctx context.Context, executable string, env []string, as *syscall.Credential, args ...string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, CommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Env = env
	cmd.Dir = workingDirectory(env)
	if as != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: as}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return nil, "", fmt.Errorf("start %s %s: %w", executable, strings.Join(args, " "), err)
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("%w: %w after %s", err, ctx.Err(), CommandTimeout)
		}
		return nil, "", fmt.Errorf("%s %s: %w\nstdout: %s\nstderr: %s", executable, strings.Join(args, " "), err, commandDiagnostic(stdout.String(), env), commandDiagnostic(stderr.String(), env))
	}
	return stdout.Bytes(), commandDiagnostic(stderr.String(), env), nil
}

// Bound displayed native diagnostics, not successful discovery responses.
const commandOutputLimit = 64 << 10

func commandDiagnostic(output string, env []string) string {
	for _, entry := range env {
		// The native service password is the credential this command receives.
		if password, ok := strings.CutPrefix(entry, "OPENCODE_PASSWORD="); ok && password != "" {
			output = strings.ReplaceAll(output, password, "[REDACTED]")
		}
	}
	output = strings.TrimSpace(output)
	// Bound the reported tail after redaction so truncation cannot split a known password.
	if len(output) > commandOutputLimit {
		return fmt.Sprintf("[output truncated to the last %d bytes]\n%s", commandOutputLimit, output[len(output)-commandOutputLimit:])
	}
	return output
}

// workingDirectory is env's HOME, or "/" when env sets no absolute HOME.
func workingDirectory(env []string) string {
	home := "/"
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "HOME="); ok {
			home = value
		}
	}
	// Caller validation: a relative HOME resolves against this process's cwd.
	if !filepath.IsAbs(home) {
		return "/"
	}
	return home
}

// CreateStore has OpenCode create or migrate its store at l.Database by
// running `opencode api get /api/info --standalone`. The server opens its store
// before reporting readiness; this global endpoint does not boot location
// services or wait for plugin activation, unlike `auth list`. --standalone keeps
// the command from starting the background service. An empty temporary
// configuration and the bundled model catalog exclude configured plugins and
// network installs. distributed-sbx runs it only in a sandbox guest, whose
// store is the node's to initialize; a host store is created by the operator's
// own opencode. An existing store keeps its rows.
func (l Location) CreateStore(ctx context.Context) error {
	executable, err := lookPath(l.Env)
	if err != nil {
		return err
	}
	configDir, err := os.MkdirTemp("", "opencode-store-")
	if err != nil {
		return fmt.Errorf("create OpenCode store initialization configuration: %w", err)
	}
	env := slices.DeleteFunc(slices.Clone(l.Env), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return slices.Contains([]string{"OPENCODE_CONFIG_DIR", "OPENCODE_CONFIG", "OPENCODE_CONFIG_CONTENT", "OPENCODE_CONFIG_PROJECT_DISABLE", "OPENCODE_DISABLE_MODELS_FETCH", "OPENCODE_DB", "OPENCODE_PRINT_LOGS"}, key)
	})
	// Include the standalone server's own failure in the command diagnostic.
	env = append(env, "OPENCODE_CONFIG_DIR="+configDir, "OPENCODE_CONFIG_PROJECT_DISABLE=1", "OPENCODE_DISABLE_MODELS_FETCH=1", "OPENCODE_DB="+l.Database, "OPENCODE_PRINT_LOGS=1")
	output, stderr, runErr := runWithDiagnostics(ctx, executable, env, nil, "api", "get", "/api/info", "--standalone")
	cleanupErr := os.RemoveAll(configDir)
	if cleanupErr != nil {
		cleanupErr = fmt.Errorf("remove OpenCode store initialization configuration: %w", cleanupErr)
	}
	if err := errors.Join(runErr, cleanupErr); err != nil {
		return err
	}
	if err := l.RequireStore(); err != nil {
		return fmt.Errorf("opencode api get /api/info --standalone exited 0: %w\nstdout: %s\nstderr: %s", err, commandDiagnostic(string(output), env), stderr)
	}
	return nil
}

// RequireStore fails, naming the database, when OpenCode has not created its
// store. distributed-sbx never creates it: OpenCode applies its own migrations when
// it first opens the database.
func (l Location) RequireStore() error {
	info, err := os.Stat(l.Database)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("OpenCode database %s does not exist; run opencode once to create it", l.Database)
	}
	if err != nil {
		return fmt.Errorf("inspect OpenCode database: %w", err)
	}
	// Disk integrity: a directory or device at the store path is not a database.
	if !info.Mode().IsRegular() {
		return fmt.Errorf("OpenCode database %s is not a regular file", l.Database)
	}
	return nil
}
