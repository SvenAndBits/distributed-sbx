package claudedesktop

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
)

// DefaultUser is the login user of a topic the helper has not connected to
// yet: the default sandbox image's user. connect learns the real one from the
// hub and caches it; the next sync writes it.
const DefaultUser = "agent"

// topicIDPattern is what a topic id may hold to become part of an OpenSSH Host
// alias and a command line: hubd's ids are "tpc_" and hex.
var topicIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// userPattern is a POSIX login name, safe as an OpenSSH User value.
var userPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,31}$`)

// Alias is the OpenSSH Host alias of a topic: the helper's prefix, the hub's
// short id and the topic id. It does not change when the topic is renamed.
func Alias(hubID, topicID string) string {
	return "dsbx-" + hubID + "-" + topicID
}

// EntryPrefix starts the id of every sshConfigs entry the helper owns for a
// hub (IDL 0110).
func EntryPrefix(hubID string) string {
	return "distributed-sbx/" + hubID + "/"
}

// EntryID is the id of a topic's sshConfigs entry.
func EntryID(hubID, topicID string) string {
	return EntryPrefix(hubID) + topicID
}

// renderSSHConfig is the helper's ssh_config: one Host block per topic, each
// reaching the topic through `<executable> connect`.
func renderSSHConfig(paths Paths, executable, hubID string, topics []Topic, users map[string]string) (string, error) {
	// Caller validation: the executable path becomes a ProxyCommand that
	// /bin/sh runs, and OpenSSH expands % tokens in it.
	if strings.ContainsAny(executable, "'%") || strings.ContainsFunc(executable, isControl) || !strings.HasPrefix(executable, "/") {
		return "", fmt.Errorf("the executable path %s must be absolute and contain no single quote or %%", executable)
	}
	identity, err := configPath(paths.Key())
	if err != nil {
		return "", err
	}
	knownHosts, err := configPath(paths.KnownHosts())
	if err != nil {
		return "", err
	}
	var out strings.Builder
	out.WriteString("# Written by distributed-claude-desktop sync; changes are overwritten.\n")
	for _, topic := range topics {
		user := users[topic.ID]
		if user == "" {
			user = DefaultUser
		}
		alias := Alias(hubID, topic.ID)
		fmt.Fprintf(&out, "\nHost %s\n", alias)
		fmt.Fprintf(&out, "  HostName %s\n", topic.ID)
		fmt.Fprintf(&out, "  User %s\n", user)
		// %r is the user ssh logs in as, so connect can tell a stale User
		// from the topic's.
		fmt.Fprintf(&out, "  ProxyCommand '%s' connect --user %%r %s\n", executable, topic.ID)
		fmt.Fprintf(&out, "  IdentityFile %s\n", identity)
		out.WriteString("  IdentitiesOnly yes\n")
		fmt.Fprintf(&out, "  UserKnownHostsFile %s\n", knownHosts)
		out.WriteString("  StrictHostKeyChecking yes\n")
		fmt.Fprintf(&out, "  HostKeyAlias %s\n", alias)
		out.WriteString("  ForwardAgent no\n")
		out.WriteString("  ServerAliveInterval 30\n")
	}
	return out.String(), nil
}

// loadUsers reads the login users connect cached, keeping only values that
// are safe in an OpenSSH configuration.
func loadUsers(paths Paths) (map[string]string, error) {
	users := map[string]string{}
	if err := readJSON(paths.Users(), &users); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for topic, user := range users {
		// Disk integrity: a hand-edited cache must not inject configuration.
		if !userPattern.MatchString(user) {
			delete(users, topic)
		}
	}
	return users, nil
}

// knownHostsLines is a topic's known_hosts lines, keyed by its alias, which
// the ssh_config names as HostKeyAlias.
func knownHostsLines(alias string, hostKeys []string) string {
	var out strings.Builder
	for _, key := range hostKeys {
		fmt.Fprintf(&out, "%s %s\n", alias, key)
	}
	return out.String()
}

// replaceKnownHosts replaces every line of alias in content with lines.
func replaceKnownHosts(content, alias, lines string) string {
	var out strings.Builder
	for _, line := range strings.SplitAfter(content, "\n") {
		if line == "" {
			continue
		}
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == alias {
			continue
		}
		out.WriteString(line)
		if !strings.HasSuffix(line, "\n") {
			out.WriteString("\n")
		}
	}
	out.WriteString(lines)
	return out.String()
}
