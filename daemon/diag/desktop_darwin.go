//go:build darwin

package diag

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// DesktopSession requires this process's Aqua bootstrap session and console
// account, not merely another user's desktop. SSH is never a dialog context.
func DesktopSession(ctx context.Context) bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return false
	}
	info, err := os.Stat("/dev/console")
	if err != nil {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid == 0 || int(stat.Uid) != os.Getuid() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/bin/launchctl", "managername").Output()
	return err == nil && strings.TrimSpace(string(output)) == "Aqua"
}
