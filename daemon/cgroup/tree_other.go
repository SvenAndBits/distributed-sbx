//go:build !linux

package cgroup

import "log/slog"

// Open leaves non-Linux nodes unprotected; their platforms have no cgroup v2.
func Open(log *slog.Logger) *Tree {
	log.Info("node cgroup protection is unavailable", "reason", "cgroup v2 requires Linux")
	return nil
}
