package cgroup

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const mount = "/sys/fs/cgroup"

// Open configures the delegated CPU tree once at node startup. An unavailable
// tree is logged once and leaves terminal processes and sandbox VMs unprotected.
func Open(log *slog.Logger) *Tree {
	root, err := currentRoot()
	if err != nil {
		log.Warn("node cgroup protection is unavailable", "error", err)
		return nil
	}
	return open(log, root)
}

func currentRoot() (string, error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(mount, &fs); err != nil {
		return "", fmt.Errorf("inspect %s: %w", mount, err)
	}
	// Caller validation: only cgroup v2 supports the delegated CPU tree.
	if fs.Type != unix.CGROUP2_SUPER_MAGIC {
		return "", fmt.Errorf("%s is not a cgroup v2 mount", mount)
	}
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", fmt.Errorf("read /proc/self/cgroup: %w", err)
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if path, ok := strings.CutPrefix(line, "0::/"); ok {
			root := filepath.Join(mount, path)
			// Existing-tree handling: a second Open sees our daemon leaf,
			// not the delegated unit root. Both children precede the move.
			if filepath.Base(root) == "daemon" {
				if info, err := os.Stat(filepath.Join(filepath.Dir(root), "workloads")); err == nil && info.IsDir() {
					root = filepath.Dir(root)
				}
			}
			return root, nil
		}
	}
	return "", fmt.Errorf("/proc/self/cgroup has no cgroup v2 membership")
}

func open(log *slog.Logger, root string) *Tree {
	tree, err := openAt(log, root)
	if err != nil {
		log.Warn("node cgroup protection is unavailable", "error", err)
	}
	return tree
}

func openAt(log *slog.Logger, root string) (*Tree, error) {
	path := filepath.Join(root, "cgroup.controllers")
	controllers, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	// Caller validation: a writable group without delegated cpu cannot protect
	// the daemon, even when other controllers are available.
	if !slices.Contains(strings.Fields(string(controllers)), "cpu") {
		return nil, fmt.Errorf("cpu controller is not delegated at %s", path)
	}
	for _, name := range []string{"daemon", "workloads"} {
		path := filepath.Join(root, name)
		// Existing-tree handling: retain groups from an earlier Open or a
		// surviving service instance; never delete their processes.
		if err := os.Mkdir(path, 0o755); err != nil && !os.IsExist(err) {
			return nil, fmt.Errorf("create %s: %w", path, err)
		}
	}
	left, err := leaveThreadedRoot(root)
	if err != nil {
		return nil, err
	}
	if left {
		log.Info("the node's cgroup was a threaded root left by an earlier instance; its cpu controller was disabled for the move", "cgroup", root)
	}
	if err := write(filepath.Join(root, "daemon", "cgroup.procs"), strconv.Itoa(os.Getpid())); err != nil {
		return nil, err
	}
	// The cgroup v2 no-internal-process rule requires moving the daemon first.
	// EBUSY here means another process still occupies the delegated root; do
	// not move unrelated processes to make controller activation succeed.
	if err := write(filepath.Join(root, "cgroup.subtree_control"), "+cpu"); err != nil {
		return nil, fmt.Errorf("enable delegated cpu controller: %w", err)
	}
	for _, group := range []struct {
		name   string
		weight int
	}{{"daemon", DaemonWeight}, {"workloads", WorkloadsWeight}} {
		if err := write(filepath.Join(root, group.name, "cpu.weight"), strconv.Itoa(group.weight)); err != nil {
			return nil, err
		}
	}
	// Caller validation: a group the kernel left in any other mode refuses
	// process moves, which would leave every VM in the delegated root.
	for _, group := range []string{root, filepath.Join(root, "daemon"), filepath.Join(root, "workloads")} {
		if err := requireDomain(group); err != nil {
			return nil, err
		}
	}
	workloads, err := os.Open(filepath.Join(root, "workloads"))
	if err != nil {
		return nil, fmt.Errorf("open workloads directory at %s: %w", root, err)
	}
	return &Tree{workloads: workloads}, nil
}

// threadedRoot is the kernel's cgroup.type for a domain serving as the root
// of a threaded subtree (Documentation/admin-guide/cgroup-v2.rst).
const threadedRoot = "domain threaded"

// leaveThreadedRoot turns a delegated root the kernel made a threaded root
// back into a plain domain. systemd keeps a unit's cgroup across a restart
// when it cannot remove it, and starts the new daemon in its root, beside the
// cpu controller the previous instance enabled in cgroup.subtree_control. The
// kernel makes a group with processes and a threaded controller enabled a
// threaded root, and its domain children "domain invalid": every write to
// their cgroup.procs fails with EOPNOTSUPP. Disabling the controller in the
// root makes them domains again; openAt enables it once the daemon has left
// the root.
//
// It reports whether the root was a threaded root.
func leaveThreadedRoot(root string) (bool, error) {
	kind, err := cgroupType(root)
	if err != nil {
		return false, err
	}
	if kind != threadedRoot {
		return false, nil
	}
	if err := write(filepath.Join(root, "cgroup.subtree_control"), "-cpu"); err != nil {
		return true, fmt.Errorf("%s is a threaded root left by an earlier node instance; disable its cpu controller: %w", root, err)
	}
	return true, nil
}

// requireDomain fails unless the kernel reports the group as a plain domain.
func requireDomain(group string) error {
	kind, err := cgroupType(group)
	if err != nil {
		return err
	}
	if kind != "domain" {
		return fmt.Errorf("%s has cgroup.type %q, want \"domain\"; stop and start the node's service to recreate its cgroup", group, kind)
	}
	return nil
}

func cgroupType(group string) (string, error) {
	path := filepath.Join(group, "cgroup.type")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return strings.TrimSpace(string(data)), nil
}
