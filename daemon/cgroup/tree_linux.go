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
	tree, err := openAt(root)
	if err != nil {
		log.Warn("node cgroup protection is unavailable", "error", err)
	}
	return tree
}

func openAt(root string) (*Tree, error) {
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
	workloads, err := os.Open(filepath.Join(root, "workloads"))
	if err != nil {
		return nil, fmt.Errorf("open workloads directory at %s: %w", root, err)
	}
	return &Tree{workloads: workloads}, nil
}
