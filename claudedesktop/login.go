package claudedesktop

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"
)

// Login opens a hub session with the hub password, stores it, generates the
// helper's SSH key when it has none and adds the Include block to
// ~/.ssh/config. A second login to the same hub replaces the session and
// closes the old one; a login to another hub needs a logout first, so that
// the first hub's entries are removed. password is asked only after every
// check that can refuse the login without it. warn receives problems that do
// not stop the login.
func Login(ctx context.Context, paths Paths, hub string, password func() (string, error), now time.Time, warn func(string)) (Credentials, error) {
	hub, err := HubURL(hub)
	if err != nil {
		return Credentials{}, err
	}
	// Caller validation: the unfinished logout's hub entries would stay.
	if _, err := os.Stat(paths.LoggingOut()); err == nil {
		return Credentials{}, errors.New("a logout did not finish: run distributed-claude-desktop logout first")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Credentials{}, fmt.Errorf("read %s: %w", paths.LoggingOut(), err)
	}
	previous, err := LoadCredentials(paths)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return Credentials{}, err
	case previous.Hub != hub:
		return Credentials{}, fmt.Errorf("logged in to %s: run distributed-claude-desktop logout first", previous.Hub)
	}
	secret, err := password()
	if err != nil {
		return Credentials{}, fmt.Errorf("read the hub password: %w", err)
	}
	// Caller validation: an empty password would only cost one of the hub's
	// rate-limited attempts.
	if secret == "" {
		return Credentials{}, errors.New("the hub password is required")
	}
	creds, err := newHubClient(hub, "").logIn(ctx, secret, now)
	if err != nil {
		return Credentials{}, err
	}
	if err := paths.ensureState(); err != nil {
		return Credentials{}, err
	}
	if err := writeJSON(paths.Credentials(), creds); err != nil {
		return Credentials{}, err
	}
	if previous.Token != "" {
		if err := newHubClient(previous.Hub, previous.Token).logOut(ctx); err != nil && !IsUnauthorized(err) {
			warn(fmt.Sprintf("Could not close the previous hub session, which stays open until %s: %v", previous.Expires.Format(time.RFC3339), err))
		}
	}
	if err := ensureKey(paths); err != nil {
		return Credentials{}, err
	}
	if err := addInclude(paths); err != nil {
		return Credentials{}, err
	}
	return creds, nil
}

// Logout closes the hub session and removes everything the helper wrote: its
// sshConfigs entries, the Include block (and ~/.ssh/config and ~/.ssh when
// login created them and they hold nothing else) and the state directory.
//
// It first moves the credentials aside under the state lock. A running sync
// writes only while it holds that lock and finds the credentials it started
// with, so once the move is done no sync tick writes an entry again, and the
// service keeps running, idle, until the next login. The state directory goes
// last, so a logout that stopped part way can be run again. A session the hub
// could not close is reported through warn; the rest of the logout goes on.
func Logout(ctx context.Context, paths Paths, warn func(string)) error {
	err := withStateLock(paths, func() error {
		return os.Rename(paths.Credentials(), paths.LoggingOut())
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) { // no state directory or no login: nothing to move
		return fmt.Errorf("end the login: %w", err)
	}
	creds, err := loadCredentialsFile(paths.LoggingOut())
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := newHubClient(creds.Hub, creds.Token).logOut(ctx); err != nil && !IsUnauthorized(err) {
			warn(fmt.Sprintf("Could not close the hub session, which stays open until %s: %v", creds.Expires.Format(time.RFC3339), err))
		}
		if _, err := writeSettings(paths, EntryPrefix(HubID(creds.Hub)), nil, nil); err != nil && !errors.Is(err, ErrNoClaudeDir) {
			return fmt.Errorf("remove the helper's entries from Claude Desktop's settings: %w", err)
		}
	}
	if err := removeInclude(paths); err != nil {
		return err
	}
	if err := os.RemoveAll(paths.State); err != nil {
		return fmt.Errorf("remove %s: %w", paths.State, err)
	}
	return nil
}

// Status is the helper's login and sync state.
type Status struct {
	Hub     string    `json:"hub"`
	Expires time.Time `json:"expires"`
	Expired bool      `json:"expired"`
	// Topics is how many sshConfigs entries the helper holds for the hub.
	Topics int `json:"topics"`
	// Include is whether ~/.ssh/config holds the helper's Include block.
	Include bool `json:"include"`
}

// ReadStatus reports the login and what the helper has written. A missing
// login is ErrNotLoggedIn.
func ReadStatus(paths Paths, now time.Time) (Status, error) {
	creds, err := loadLogin(paths)
	if err != nil {
		return Status{}, err
	}
	entries, err := readEntries(paths, EntryPrefix(HubID(creds.Hub)))
	if err != nil {
		return Status{}, err
	}
	include, err := IncludePresent(paths)
	if err != nil {
		return Status{}, err
	}
	return Status{Hub: creds.Hub, Expires: creds.Expires, Expired: !now.Before(creds.Expires), Topics: len(entries), Include: include}, nil
}
