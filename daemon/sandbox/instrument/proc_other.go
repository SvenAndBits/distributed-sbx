//go:build !linux

package instrument

import "fmt"

// supported is false: there is no /proc to sample, and New refuses.
const supported = false

func delayAccounting() bool { return false }

func readHost(string) Host { return Host{} }

func readCgroup() *Cgroup { return nil }

func findMachines(map[string]bool, bool) (map[string]*Machine, error) { return nil, nil }

// MachinePID is unavailable on platforms without Linux /proc.
func MachinePID(name string) (int, error) {
	return 0, fmt.Errorf("find msb machine %q: /proc lookup requires Linux", name)
}
