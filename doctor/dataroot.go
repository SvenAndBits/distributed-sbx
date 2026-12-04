package doctor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

const (
	checkDataDir = "node.config.data-dir"
	checkMSBHome = "node.config.msb-home"
)

// dataRootChecks are about where the node keeps sandbox data: the configured
// data root, and an MSB_HOME setting the node does not read.
func dataRootChecks(m Machine, installation Installation) []Result {
	service := installation.Service
	if service != nil && service.EnvTrouble != "" {
		// The configuration check already says the file could not be read,
		// and the data root it names is unknown.
		return nil
	}

	var results []Result
	if service != nil && service.Active != "" {
		results = append(results, dataDirCheck(m, service))
		if inherited := service.Env[setup.RuntimeHomeEnv]; inherited != "" {
			results = append(results, warn(Node, checkMSBHome,
				fmt.Sprintf("%s sets %s=%s, which the node ignores.", service.EnvPath, setup.RuntimeHomeEnv, inherited),
				"the node's configuration does not set "+setup.RuntimeHomeEnv,
				&Repair{
					What: fmt.Sprintf("remove the %s line from %s; the node keeps the runtime home under %s, set with %s",
						setup.RuntimeHomeEnv, service.EnvPath, setup.DataDirEnv, setup.DataDirEnv),
					NeedsPrivilege: service.Active == setup.System,
				}))
		}
	}

	return results
}

// dataDirCheck is the active scope's data root: a configured one that exists,
// or the default, which the node creates; short enough for the runtime's
// sockets; and a directory the daemon's user can write.
func dataDirCheck(m Machine, service *Service) Result {
	const rule = "the node's data directory exists (the default is created), fits the runtime's socket paths, and its user can write it"

	configured := service.Env[setup.DataDirEnv]
	root, err := setup.ResolveDataRoot(configured, m.daemonHome(service.Active))
	if err != nil {
		repair := &Repair{
			What:           fmt.Sprintf("set %s in %s to an absolute path", setup.DataDirEnv, service.EnvPath),
			NeedsPrivilege: service.Active == setup.System,
			EndsTerminals:  true,
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
			what := fmt.Sprintf("Create %s owned by the node's user, or set %s to a directory that exists.", filepath.Clean(configured), setup.DataDirEnv)
			repair = &Repair{What: what, Command: what, NeedsPrivilege: true}
		case errors.Is(err, fs.ErrPermission) && !m.root():
			// The system daemon's home is its own user's, 0750: an operator
			// who is not root cannot look, which is not the daemon's answer.
			return Result{
				Check: checkDataDir, Component: Node, Status: Skip,
				Observed: fmt.Sprintf("The node's data directory %s could not be looked at without root.", filepath.Clean(configured)),
				Expected: rule,
			}
		case filepath.IsAbs(configured):
			// Something other than absence, which the error names.
			repair = nil
		}
		return fail(Node, checkDataDir, "The node's data directory is unusable, so the node will not start: "+err.Error()+".", rule, repair)
	}
	if err := setup.DataRoot(m.unrooted(string(root))).CheckSocketPaths(m.goos()); err != nil {
		// A warning, not a failure: a node without sandbox support starts
		// (and runs no topic); one with it does not start.
		what := fmt.Sprintf("Set %s in %s to an existing directory with a shorter absolute path.", setup.DataDirEnv, service.EnvPath)
		return warn(Node, checkDataDir, "A sandbox-capable node will not start: "+err.Error()+".", rule,
			&Repair{What: what, Command: what, NeedsPrivilege: service.Active == setup.System, EndsTerminals: true})
	}

	// The nearest directory that is there: the root itself, or the ancestor
	// the node creates it under.
	dir := string(root)
	for {
		info, err := os.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				return fail(Node, checkDataDir,
					fmt.Sprintf("%s is a file, not a directory; the node cannot keep sandbox data under %s.", dir, root), rule, nil)
			}
			break
		}
		// ENOTDIR is a file on the way: the walk up reaches it and says so.
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return fail(Node, checkDataDir, fmt.Sprintf("%s could not be looked at: %v.", dir, err), rule, nil)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}

	if service.Active == setup.System {
		if hidden := protectedHome(m.unrooted(string(root))); hidden != "" {
			what := fmt.Sprintf("Set %s to a directory outside %s, such as one under %s or on another drive.",
				setup.DataDirEnv, hidden, SystemDaemonHome)
			return fail(Node, checkDataDir,
				fmt.Sprintf("The system unit cannot use %s: it hides %s (ProtectHome=true), and ReadWritePaths= does not lift that.", root, hidden),
				rule, &Repair{What: what, Command: what, NeedsPrivilege: true, EndsTerminals: true})
		}
	}
	if service.Active == setup.System && !m.systemUnitWrites(string(root)) {
		what := fmt.Sprintf("The system unit writes only under %s: add %s to ReadWritePaths= in a drop-in (sudo systemctl edit %s), or set %s under %s.",
			SystemDaemonHome, root, daemons[Node].Unit, setup.DataDirEnv, SystemDaemonHome)
		return fail(Node, checkDataDir,
			fmt.Sprintf("The system unit cannot write %s: it is outside %s and no drop-in names it in ReadWritePaths=.", root, SystemDaemonHome),
			rule, &Repair{What: what, Command: what, NeedsPrivilege: true, EndsTerminals: true})
	}
	daemonUser, writable, err := m.nodeCanWrite(service.Active, dir)
	if err != nil {
		return warn(Node, checkDataDir,
			fmt.Sprintf("Whether the node's user can write %s could not be determined: %v.", dir, err), rule, nil)
	}
	if !writable {
		return fail(Node, checkDataDir,
			fmt.Sprintf("%s cannot write %s, so the node cannot keep sandbox data under %s.", daemonUser, dir, root), rule,
			&Repair{
				What:           fmt.Sprintf("create %s owned by %s, or set %s to a directory it can write", root, daemonUser, setup.DataDirEnv),
				Command:        fmt.Sprintf("sudo install -d -o %s %s", daemonUser, root),
				NeedsPrivilege: true,
			})
	}
	if dir != string(root) {
		return pass(Node, checkDataDir,
			fmt.Sprintf("Sandbox data goes in %s, which the node creates under %s.", root, dir), rule)
	}

	return pass(Node, checkDataDir, fmt.Sprintf("Sandbox data goes in %s.", root), rule)
}

// nodeCanWrite is whether the node's user in this scope may create entries in
// dir. The user unit runs as whoever runs this program, unless that is root,
// so the kernel is asked directly; otherwise the answer comes from the
// directory's mode and the user's groups in the account database.
func (m Machine) nodeCanWrite(scope setup.Scope, dir string) (string, bool, error) {
	daemonUser, err := m.nodeUser(scope)
	if err != nil {
		return "", false, err
	}
	if scope == setup.User && !m.root() {
		return daemonUser, unix.Access(dir, unix.W_OK|unix.X_OK) == nil, nil
	}

	info, err := os.Stat(dir)
	if err != nil {
		return daemonUser, false, fmt.Errorf("look at %s: %w", dir, err)
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		// Caller validation: Linux and macOS, the doctor's platforms, both
		// answer a Stat_t.
		return daemonUser, false, fmt.Errorf("could not read the owner of %s", dir)
	}
	allowed, err := userMay(daemonUser, owner.Uid, owner.Gid, info.Mode().Perm(), writeSearch)

	return daemonUser, allowed, err
}

// systemUnitWrites is whether the system unit, which mounts everything but
// its home read-only (ProtectSystem=strict), may write path: under that home,
// or under a ReadWritePaths= entry in one of its drop-ins.
func (m Machine) systemUnitWrites(path string) bool {
	if within(path, m.daemonHome(setup.System)) {
		return true
	}
	dropIns, err := filepath.Glob(m.path("etc", "systemd", "system", daemons[Node].Unit+".service.d", "*.conf"))
	if err != nil {
		// Caller validation: the pattern is a constant and always well formed.
		return false
	}
	for _, dropIn := range dropIns {
		content, err := os.ReadFile(dropIn)
		if err != nil {
			// A drop-in that cannot be read proves no write access; the
			// finding then names what to check.
			continue
		}
		for _, line := range strings.Split(string(content), "\n") {
			value, ok := strings.CutPrefix(strings.TrimSpace(line), "ReadWritePaths=")
			if !ok {
				continue
			}
			for _, entry := range strings.Fields(value) {
				// systemd's prefixes: "-" ignores a missing path, "+" is
				// relative to the root directory, which this unit does not set.
				if within(path, strings.TrimLeft(entry, "-+")) {
					return true
				}
			}
		}
	}

	return false
}

// protectedHomes are what the system unit's ProtectHome=true makes empty and
// inaccessible to the node, whatever its ReadWritePaths= say.
var protectedHomes = []string{"/home", "/root", "/run/user"}

// protectedHome is the hidden directory path lies in, or empty.
func protectedHome(path string) string {
	for _, hidden := range protectedHomes {
		if within(path, hidden) {
			return hidden
		}
	}
	return ""
}

// within is whether path is dir or lies beneath it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}
