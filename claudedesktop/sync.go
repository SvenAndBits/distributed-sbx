package claudedesktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"
)

// SyncInterval is how often sync reads the hub's topics.
const SyncInterval = 10 * time.Second

// Syncer keeps the helper's ssh_config and Claude Desktop's sshConfigs in
// step with the hub's topics. It runs as a service and never exits on its
// own: a service manager would restart it in a loop.
type Syncer struct {
	Paths Paths
	// Executable is the absolute path of this program, the ProxyCommand.
	Executable string
	Logger     *slog.Logger

	// refusedLogin is the credentials file the hub refused with 401; sync
	// does not ask the hub again until the file changes.
	refusedLogin []byte
	// reported is the last message logged per subject, so a lasting
	// problem is logged once.
	reported map[string]string
}

// Run syncs at once and then every SyncInterval until ctx ends.
func (s *Syncer) Run(ctx context.Context) error {
	ticker := time.NewTicker(SyncInterval)
	defer ticker.Stop()
	return s.run(ctx, ticker.C)
}

func (s *Syncer) run(ctx context.Context, tick <-chan time.Time) error {
	for {
		s.Once(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-tick:
		}
	}
}

// report logs message for subject when it differs from the last one; an
// empty message clears the subject.
func (s *Syncer) report(subject, message string) {
	if s.reported == nil {
		s.reported = map[string]string{}
	}
	if s.reported[subject] == message {
		return
	}
	s.reported[subject] = message
	if message != "" {
		s.Logger.Warn(message)
	}
}

// Once runs one sync. Problems are logged, not returned: the next sync tries
// again.
func (s *Syncer) Once(ctx context.Context) {
	raw, err := os.ReadFile(s.Paths.Credentials())
	if errors.Is(err, fs.ErrNotExist) {
		s.report("login", "Not logged in: waiting for distributed-claude-desktop login")
		return
	}
	if err != nil {
		s.report("login", fmt.Sprintf("Could not read the hub login: %v", err))
		return
	}
	if s.refusedLogin != nil && bytes.Equal(raw, s.refusedLogin) {
		return
	}
	s.refusedLogin = nil
	creds, err := LoadCredentials(s.Paths)
	if err != nil {
		s.report("login", fmt.Sprintf("Could not read the hub login: %v", err))
		return
	}
	s.report("login", "")
	topics, err := newHubClient(creds.Hub, creds.Token).topics(ctx)
	if IsUnauthorized(err) {
		s.refusedLogin = raw
		s.Logger.Warn("The hub refused the login: it has expired or was closed. Sync is paused until distributed-claude-desktop login", "hub", creds.Hub)
		return
	}
	if err != nil {
		s.report("hub", fmt.Sprintf("Could not list the hub's topics: %v", err))
		return
	}
	s.report("hub", "")
	topics = s.listable(topics)
	// The writes happen under the state lock and only while the login read
	// above is still in place: a logout moves it aside under the same lock
	// first, so a tick that raced the logout writes nothing it removes.
	err = withStateLock(s.Paths, func() error {
		current, err := os.ReadFile(s.Paths.Credentials())
		if err != nil || !bytes.Equal(current, raw) {
			return errLoginChanged
		}
		s.write(creds.Hub, topics)
		return nil
	})
	if err != nil && !errors.Is(err, errLoginChanged) && !errors.Is(err, fs.ErrNotExist) {
		s.report("lock", fmt.Sprintf("Could not lock the helper's state: %v", err))
	} else {
		s.report("lock", "")
	}
}

// errLoginChanged is a login replaced or removed during a sync; the next sync
// uses the new one.
var errLoginChanged = errors.New("the hub login changed during the sync")

// write writes the helper's ssh_config and its sshConfigs entries for topics.
func (s *Syncer) write(hub string, topics []Topic) {
	hubID := HubID(hub)
	if err := s.writeSSHConfig(hubID, topics); err != nil {
		s.report("ssh_config", fmt.Sprintf("Could not write the SSH configuration: %v", err))
	} else {
		s.report("ssh_config", "")
	}
	entries := make([]Entry, 0, len(topics))
	for _, topic := range topics {
		name := topic.Name
		if strings.TrimSpace(name) == "" {
			name = topic.ID
		}
		entries = append(entries, Entry{ID: EntryID(hubID, topic.ID), Name: name, SSHHost: Alias(hubID, topic.ID)})
	}
	wrote, err := writeSettings(s.Paths, EntryPrefix(hubID), entries, nil)
	switch {
	case errors.Is(err, ErrNoClaudeDir):
		s.report("settings", fmt.Sprintf("Skipped Claude Desktop's settings: %s does not exist", s.Paths.ClaudeDir()))
	case err != nil:
		s.report("settings", fmt.Sprintf("Could not update Claude Desktop's settings: %v", err))
	default:
		s.report("settings", "")
		if wrote {
			s.Logger.Info("Updated Claude Desktop's SSH hosts", "file", s.Paths.Settings(), "topics", len(entries))
		}
	}
}

// listable orders topics oldest first and drops any whose id cannot be an
// OpenSSH alias.
func (s *Syncer) listable(topics []Topic) []Topic {
	kept := make([]Topic, 0, len(topics))
	for _, topic := range topics {
		// Caller validation: the id goes into ssh_config and a command line.
		if !topicIDPattern.MatchString(topic.ID) {
			s.report("topic "+topic.ID, fmt.Sprintf("Skipped topic %q: its id cannot be an SSH host alias", topic.ID))
			continue
		}
		kept = append(kept, topic)
	}
	slices.SortFunc(kept, func(a, b Topic) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return kept
}

// writeSSHConfig writes the helper's ssh_config when it changed.
func (s *Syncer) writeSSHConfig(hubID string, topics []Topic) error {
	users, err := loadUsers(s.Paths)
	if err != nil {
		return err
	}
	config, err := renderSSHConfig(s.Paths, s.Executable, hubID, topics, users)
	if err != nil {
		return err
	}
	wrote, err := writeIfChanged(s.Paths.SSHConfig(), []byte(config), 0o600)
	if wrote {
		s.Logger.Info("Updated the SSH configuration", "file", s.Paths.SSHConfig(), "topics", len(topics))
	}
	return err
}
