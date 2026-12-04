//go:build sandboxvm

package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// OpenManagedStorage initializes durable disk custody beside the runtime home.
// The installed backend must actually provide ext4 maintenance; there is no
// sparse-but-unformatted disk substitute when these tools are absent.
func (m *Manager) OpenManagedStorage(ctx context.Context, directory string) error {
	dir, err := e2fsprogsDir()
	if err != nil {
		return err
	}
	store, err := storage.Open(directory, storage.Options{Inventory: m.managedInventory, Backend: storage.E2FS{Dir: dir}}) //nolint:contextcheck // Store.Open recovers its journal through a contextless API.
	if err != nil {
		return fmt.Errorf("open managed storage: %w", err)
	}
	m.UseManagedStorage(store)
	_, err = m.managedInventory(ctx)
	return err
}

// e2fsprogsDirs is where e2fsprogs lives when it is not on the node's PATH:
// Debian's /usr/sbin, which a user-scoped unit's PATH omits, and Homebrew's
// keg, which is keg-only. The .deb depends on the distribution's package and
// the formula on Homebrew's; the node only has to find them.
var e2fsprogsDirs = []string{"/usr/sbin", "/sbin", "/opt/homebrew/opt/e2fsprogs/sbin", "/usr/local/opt/e2fsprogs/sbin"}

// e2fsprogsDir finds every tool the ext4 backend runs: on PATH (empty answer),
// or all of them in one of the directories above. There is no formatting
// without them, so a node missing one refuses managed storage by name.
func e2fsprogsDir() (string, error) {
	var missing error
	for _, tool := range storage.Tools {
		if _, err := exec.LookPath(tool); err != nil {
			missing = err
			break
		}
	}
	if missing == nil {
		return "", nil
	}
	for _, keg := range e2fsprogsDirs {
		found := true
		for _, tool := range storage.Tools {
			if info, err := os.Stat(filepath.Join(keg, tool)); err != nil || info.Mode()&0o111 == 0 {
				found = false
				break
			}
		}
		if found {
			return keg, nil
		}
	}
	return "", fmt.Errorf("managed storage requires e2fsprogs (%s) on PATH or in %s: %w", strings.Join(storage.Tools, ", "), strings.Join(e2fsprogsDirs, ", "), missing)
}

// managedInventory reserves a conservative upper bound for roots because the
// current runtime does not expose live-root host allocation. It never treats an
// unknown root as free. Retained snapshots already reduce statfs available bytes;
// they do not have potential growth while stopped.
func (m *Manager) managedInventory(ctx context.Context) (storage.Inventory, error) {
	handles, err := m.runtime.ListSandboxes(ctx)
	if err != nil {
		return storage.Inventory{}, fmt.Errorf("listing sandboxes: %w", err)
	}
	m.mu.Lock()
	reservations := make(map[string]int64, len(m.rootReservations))
	for name, capacity := range m.rootReservations {
		reservations[name] = capacity
	}
	for name, capacity := range m.goldenReservations {
		reservations[name+":docker"] = capacity
	}
	m.mu.Unlock()
	for _, handle := range handles {
		if handle.Status() == microsandbox.SandboxStatusStopped || handle.Status() == microsandbox.SandboxStatusCrashed {
			continue
		}
		var config microsandbox.SandboxConfig
		if err := json.Unmarshal([]byte(handle.ConfigJSON()), &config); err != nil {
			return storage.Inventory{}, fmt.Errorf("inspect root inventory %s: %w", handle.Name(), err)
		}
		metadata, err := parseManagedLabels(config.Labels)
		if err != nil {
			return storage.Inventory{}, err
		}
		if metadata != nil {
			reservations[handle.Name()] = metadata.Command.Settings.Capacities.RootBytes
			// A builder left by a crashed node still owns its full Docker
			// capacity until recovery confirms shutdown and attachment release.
			if strings.HasPrefix(handle.Name(), "distributed-golden-") {
				capacities := metadata.Command.Settings.Capacities
				if capacities.WorkingBytes <= 0 || capacities.VolumeBytes <= 0 || capacities.WorkingBytes > math.MaxInt64-capacities.VolumeBytes {
					return storage.Inventory{}, storage.ErrInventory
				}
				reservations[handle.Name()+":docker"] = capacities.WorkingBytes + capacities.VolumeBytes
			}
		} else {
			// Non-managed roots can coexist in the runtime; missing size remains
			// unknown inventory rather than unreserved host storage.
			if config.RootDisk == nil || config.RootDisk.SizeMiB == 0 {
				return storage.Inventory{}, fmt.Errorf("root inventory %s has unknown capacity", handle.Name())
			}
			reservations[handle.Name()] = int64(config.RootDisk.SizeMiB) * (1 << 20)
		}
	}
	result := storage.Inventory{Known: true}
	for _, capacity := range reservations {
		if capacity <= 0 || capacity > math.MaxInt64-result.AdditionalReservedBytes {
			return storage.Inventory{}, storage.ErrInventory
		}
		result.AdditionalReservedBytes += capacity
	}
	return result, nil
}
