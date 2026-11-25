package vm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	relayHostsBegin = "# BEGIN distributed declared relay"
	relayHostsEnd   = "# END distributed declared relay"
)

// ReplaceRelayHosts replaces only the node-owned block. An incomplete or
// repeated marker refuses the update rather than dropping unrelated guest data.
func ReplaceRelayHosts(file string, config RelayProxyConfig) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read guest hosts: %w", err)
	}
	info, err := os.Stat(file)
	if err != nil {
		return fmt.Errorf("inspect guest hosts: %w", err)
	}
	var kept []string
	inside, seen := false, false
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		switch line {
		case relayHostsBegin:
			if inside || seen {
				return errors.New("guest hosts has repeated relay markers")
			}
			inside = true
			seen = true
		case relayHostsEnd:
			if !inside {
				return errors.New("guest hosts has unmatched relay marker")
			}
			inside = false
		default:
			if !inside {
				kept = append(kept, line)
			}
		}
	}
	if inside {
		return errors.New("guest hosts has an incomplete relay block")
	}
	domain := "t" + strings.TrimPrefix(config.TopicID, "tpc_") + "." + strings.Split(config.Relay.Authority, ":")[0]
	kept = append(kept, relayHostsBegin)
	for _, lease := range config.Leases {
		name := lease.Subdomain + "." + domain
		kept = append(kept, "127.0.0.1 "+name, "::1 "+name)
	}
	kept = append(kept, relayHostsEnd)
	temporary, err := os.CreateTemp(filepath.Dir(file), ".distributed-hosts-*")
	if err != nil {
		return fmt.Errorf("stage guest hosts: %w", err)
	}
	defer func() { _ = os.Remove(temporary.Name()) }()
	if _, err := temporary.WriteString(strings.Join(kept, "\n") + "\n"); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write guest hosts: %w", err)
	}
	if err := temporary.Chmod(info.Mode().Perm()); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("set guest hosts mode: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close guest hosts staging file: %w", err)
	}
	if err := os.Rename(temporary.Name(), file); err != nil {
		return fmt.Errorf("replace guest hosts: %w", err)
	}
	return nil
}
