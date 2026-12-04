package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodeserver"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// openCodeEnvironment is the node's home and the environment the doctor runs
// the node's opencode with.
func openCodeEnvironment(m Machine, installation Installation) (home string, env []string, err error) {
	scope := setup.User
	if service := installation.Service; service != nil {
		scope = service.Active
		// Caller validation: an unreadable service environment cannot identify its files.
		if service.EnvTrouble != "" {
			return "", nil, fmt.Errorf("could not read the node service environment %s: %s", service.EnvPath, service.EnvTrouble)
		}
		for key, value := range service.Env {
			env = append(env, key+"="+value)
		}
	}
	home = m.daemonHome(scope)
	if installation.Service != nil && installation.Service.Env["HOME"] != "" {
		home = installation.Service.Env["HOME"]
	}
	// A root doctor's environment is root's, not the node user's.
	if os.Geteuid() != 0 && (installation.Service == nil || scope == setup.User) {
		// Native user configuration follows the operator's XDG environment too.
		env = append(os.Environ(), env...)
	}
	return home, replaceDoctorEnvironment(env, "HOME", home), nil
}

// openCodeCredential is the user the doctor runs the node's opencode as, and
// env with that user's USER and LOGNAME.
//
// OpenCode creates its data, configuration, state, log and cache directories
// on every invocation. A doctor running as root, the system-scope check
// included, runs opencode as the owner of the node's home, the node's service
// user; otherwise it would leave root-owned directories the node cannot write.
// A doctor that is not root cannot switch users and runs opencode as itself,
// the credential then nil, only when it is the owner of the node's home;
// otherwise opencode would run as the wrong user with the node's HOME.
func openCodeCredential(home string, env []string) (*syscall.Credential, []string, error) {
	if os.Geteuid() != 0 {
		uid, err := openCodeHomeOwner(home)
		if err != nil {
			return nil, nil, err
		}
		if uid != uint32(os.Geteuid()) {
			return nil, nil, fmt.Errorf("the doctor runs as uid %d, but %s belongs to uid %d; run the doctor as root or as the node's user", os.Geteuid(), home, uid)
		}
		return nil, env, nil
	}
	owner, err := openCodeUser(home)
	if err != nil {
		return nil, nil, err
	}
	env = replaceDoctorEnvironment(env, "USER", owner.name)
	env = replaceDoctorEnvironment(env, "LOGNAME", owner.name)
	return &syscall.Credential{Uid: owner.uid, Gid: owner.gid, Groups: owner.groups}, env, nil
}

// openCodeHomeOwner is the uid that owns the node's home.
func openCodeHomeOwner(home string) (uint32, error) {
	info, err := os.Stat(home)
	if err != nil {
		return 0, fmt.Errorf("find the node's user from its home directory: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("%s does not report an owner", home)
	}
	return stat.Uid, nil
}

type openCodeOwner struct {
	name     string
	uid, gid uint32
	groups   []uint32
}

// openCodeUser is the owner of the node's home: the user the node runs as.
func openCodeUser(home string) (openCodeOwner, error) {
	uid, err := openCodeHomeOwner(home)
	if err != nil {
		return openCodeOwner{}, err
	}
	account, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		return openCodeOwner{}, fmt.Errorf("find the node's user, the owner of %s: %w", home, err)
	}
	owner := openCodeOwner{name: account.Username, uid: uid}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return openCodeOwner{}, fmt.Errorf("read the primary group of %s: %w", account.Username, err)
	}
	owner.gid = uint32(gid)
	ids, err := account.GroupIds()
	if err != nil {
		return openCodeOwner{}, fmt.Errorf("read the groups of %s: %w", account.Username, err)
	}
	for _, id := range ids {
		group, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return openCodeOwner{}, fmt.Errorf("read group %q of %s: %w", id, account.Username, err)
		}
		owner.groups = append(owner.groups, uint32(group))
	}
	return owner, nil
}

// openCodeChecks check the host OpenCode the node brokers provider logins
// with: its CLI version, which opencodeserver.Locate requires, and the store
// it reads grants from, which the node requires and never creates. OpenCode on
// the node host is optional (IDL 0111): without it the node brokers no OpenCode
// login.
func openCodeChecks(ctx context.Context, m Machine, installation Installation) []Result {
	const check = "node.opencode.version"
	expected := "installed OpenCode uses the full native stable CLI at version " + opencodeserver.MinimumVersion + " or newer"
	home, env, err := openCodeEnvironment(m, installation)
	if err != nil {
		// Caller validation: the service environment names the PATH, HOME and
		// XDG directories the node runs opencode with, and opencode creates
		// directories on every run. Without it the doctor does not know which
		// opencode the node runs, so it runs none.
		return []Result{warn(Node, check, fmt.Sprintf("Skipped: %v, so the OpenCode the node runs is unknown.", err), expected, nil)}
	}
	path, searchPath, err := openCodeExecutable(m, installation)
	var as *syscall.Credential
	var credentialErr error
	if err == nil {
		var credentialEnv []string
		if as, credentialEnv, credentialErr = openCodeCredential(home, env); credentialErr == nil {
			env = credentialEnv
		}
	}
	switch {
	// Caller validation: lookup failure is not proof of absence unless PATH had no match.
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, exec.ErrNotFound):
		return []Result{pass(Node, check, "OpenCode was not found on the node's PATH; OpenCode logins are not brokered into sandboxes.", expected)}
	case err != nil:
		return []Result{fail(Node, check, fmt.Sprintf("Could not locate OpenCode on the node's PATH: %v.", err), expected, nil)}
	// Caller validation: the doctor runs opencode only as the node's user.
	case credentialErr != nil:
		return []Result{fail(Node, check, fmt.Sprintf("Could not run OpenCode at %s as the node's user: %v.", path, credentialErr), expected, nil)}
	}
	// opencode runs with the PATH the node's service has, which may be
	// systemd's default rather than an env entry: a package manager's shell
	// shim needs the system tools on it. The executable's directory comes
	// first so Locate's lookup finds the same opencode.
	env = replaceDoctorEnvironment(env, "PATH", filepath.Dir(path)+string(filepath.ListSeparator)+searchPath)
	output, err := opencodeserver.Version(ctx, path, env, as)
	switch {
	// A version that could not be read is no evidence the executable is the
	// wrong one, so no replacement is offered.
	case err != nil:
		return []Result{fail(Node, check, fmt.Sprintf("Could not read the version of OpenCode at %s: %v.", path, err), expected, nil)}
	// Version handling: V1, mini, prereleases and unrecognized builds cannot use native V2 APIs.
	case opencodeserver.CheckVersion(output) != nil:
		return []Result{fail(Node, check, fmt.Sprintf("OpenCode at %s does not report a supported stable V2 version: %q.", path, output), expected,
			&Repair{What: "replace this executable with the full standalone OpenCode CLI version " + opencodeserver.MinimumVersion + " or newer"})}
	}
	results := []Result{pass(Node, check, fmt.Sprintf("OpenCode at %s reports version %s.", path, output), expected)}

	// distributed-sbx never creates the host's OpenCode database: brokered logins
	// read the store OpenCode created and migrated itself.
	const storeCheck, storeExpected = "node.opencode.store", "OpenCode has created its database"
	location, err := opencodeserver.Locate(ctx, env, as)
	if err != nil {
		return append(results, fail(Node, storeCheck, fmt.Sprintf("Could not resolve the OpenCode database: %v.", err), storeExpected, nil))
	}
	if err := location.RequireStore(); err != nil {
		return append(results, warn(Node, storeCheck, err.Error()+".", storeExpected,
			&Repair{What: "run opencode once as the node's user to create its database"}))
	}
	return append(results, pass(Node, storeCheck, fmt.Sprintf("OpenCode database %s exists.", location.Database), storeExpected))
}

func replaceDoctorEnvironment(env []string, key, value string) []string {
	result := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, key+"=") {
			result = append(result, entry)
		}
	}
	return append(result, key+"="+value)
}

// openCodeExecutable finds the node's opencode on the PATH the node's service
// runs with, and returns that PATH: the service's PATH entry, or, for a unit
// without one, systemd's default PATH, which is what the node then runs with.
// The shipped units set PATH; the default covers a unit that does not. It is
// never the doctor's own PATH: a doctor run through sudo has root's. Without a
// service, it is the doctor's own PATH.
func openCodeExecutable(m Machine, installation Installation) (path, searchPath string, err error) {
	service := installation.Service
	if service == nil {
		path, err = m.look("opencode")
		return path, os.Getenv("PATH"), err
	}
	directories := filepath.SplitList(service.Env["PATH"])
	if service.Env["PATH"] == "" {
		directories = []string{m.path("/usr/local/sbin"), m.path("/usr/local/bin"), m.path("/usr/sbin"), m.path("/usr/bin"), m.path("/sbin"), m.path("/bin")}
	}
	searchPath = strings.Join(directories, string(filepath.ListSeparator))
	for _, directory := range directories {
		// Caller validation: a service's relative PATH depends on an unknown working directory.
		if !filepath.IsAbs(directory) {
			continue
		}
		candidate := filepath.Join(directory, "opencode")
		info, err := os.Stat(candidate)
		// Disk integrity: an unreadable PATH entry must not be diagnosed as an absent CLI.
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", "", fmt.Errorf("inspect OpenCode executable %s: %w", candidate, err)
		}
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return candidate, searchPath, nil
		}
	}
	return "", "", fmt.Errorf("OpenCode was not found on the node's PATH: %w", exec.ErrNotFound)
}
