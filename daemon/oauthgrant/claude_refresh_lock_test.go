package oauthgrant

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestClaudeRefreshLockUsesBothNativeDirectories(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "claude")
	lock, err := acquireClaudeRefreshLock(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(directory, ".oauth_refresh.lock"), directory + ".lock"} {
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			t.Fatal("native lock directory missing")
		}
	}
	if _, err := acquireClaudeRefreshLock(directory); !errors.Is(err, errClaudeRefreshBusy) {
		t.Fatal("second native refresher was not excluded")
	}
	if err := lock.renew(); err != nil {
		t.Fatal(err)
	}
	if err := lock.check(); err != nil {
		t.Fatal(err)
	}
	if err := lock.close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(directory, ".oauth_refresh.lock"), directory + ".lock"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("native lock was not released")
		}
	}
}

func TestClaudeRefreshLockHonorsNativeContentionAndStaleness(t *testing.T) {
	for _, name := range []string{"current", "legacy"} {
		t.Run(name, func(t *testing.T) {
			directory := filepath.Join(t.TempDir(), "claude")
			if err := os.Mkdir(directory, 0o700); err != nil {
				t.Fatal(err)
			}
			path := directory + ".lock"
			if name == "current" {
				path = filepath.Join(directory, ".oauth_refresh.lock")
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := acquireClaudeRefreshLock(directory); !errors.Is(err, errClaudeRefreshBusy) {
				t.Fatal("native host lock was ignored")
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(directory, ".oauth_refresh.lock")); name == "legacy" && !os.IsNotExist(err) {
				t.Fatal("partial acquisition leaked the current lock")
			}
			old := time.Now().Add(-2 * claudeRefreshStale)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			lock, err := acquireClaudeRefreshLock(directory)
			if err != nil {
				t.Fatal(err)
			}
			after, err := os.Stat(path)
			if err != nil || os.SameFile(before, after) && after.ModTime().Equal(old) {
				t.Fatal("stale native lock was not acquired")
			}
			if err := lock.close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestClaudeRefreshLockUsesResolvedLegacyPath(t *testing.T) {
	root := t.TempDir()
	real, alias := filepath.Join(root, "real"), filepath.Join(root, "alias")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireClaudeRefreshLock(alias)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(real + ".lock"); err != nil {
		t.Fatal("legacy lock did not use native realpath")
	}
	if _, err := os.Stat(alias + ".lock"); !os.IsNotExist(err) {
		t.Fatal("created an unrelated alias lock")
	}
	if err := lock.close(); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeRefreshLockRefusesChangedOwnership(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "claude")
	lock, err := acquireClaudeRefreshLock(directory)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, ".oauth_refresh.lock")
	// A native replacement with a changed mtime must not be refreshed or removed
	// by a superseded lease. Change the real filesystem, not the lock's state.
	changed := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, changed, changed); err != nil {
		t.Fatal(err)
	}
	if err := lock.check(); err == nil {
		t.Fatal("changed lock ownership remained usable")
	}
	if err := finishNativeLease(ErrConflict, lock.close); err == nil || errors.Is(err, ErrConflict) {
		t.Fatal("compromised lease became an ordinary generation-conflict retry")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("compromised lease removed another holder's lock")
	}
}

func TestClaudeRefreshLockDoesNotDeleteNonDirectory(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "claude")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, ".oauth_refresh.lock")
	if err := os.WriteFile(path, []byte("preserved"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * claudeRefreshStale)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireClaudeRefreshLock(directory); !errors.Is(err, errClaudeRefreshBusy) {
		t.Fatal("non-directory lock was accepted")
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != "preserved" {
		t.Fatal("non-directory lock was deleted")
	}
}

func TestClaudeRefreshLeaseCompromiseClosesItsConnection(t *testing.T) {
	const observationTimeout = 5 * time.Second
	directory := filepath.Join(t.TempDir(), "claude")
	lease, err := acquireClaudeRefreshLock(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lease.close(); err == nil {
			t.Error("compromised lease cleanup lost its ownership failure")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), observationTimeout)
	defer cancel()
	var config net.ListenConfig
	listener, err := config.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	client, err := (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server, err := listener.Accept()
	if err != nil {
		if closeErr := client.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		t.Fatal(err)
	}
	for _, conn := range []net.Conn{client, server} {
		t.Cleanup(func() {
			if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				t.Error(err)
			}
		})
	}
	observed := make(chan error, 1)
	broker := &Broker{Notify: func(key, service string, err error) {
		if key != "grant-unavailable:claude/fixture" || service != "claude" {
			t.Error("compromise reported another credential condition")
		}
		observed <- err
	}}
	stopWatching := broker.watchNativeLease(ctx, server, lease, "claude/fixture", "claude")
	t.Cleanup(stopWatching)
	path := filepath.Join(directory, ".oauth_refresh.lock")
	changed := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, changed, changed); err != nil {
		t.Fatal(err)
	}
	// Exercise the same check the heartbeat performs without waiting for a tick.
	if err := lease.renew(); err == nil {
		t.Fatal("renewal accepted changed native lock ownership")
	}
	if err := client.SetReadDeadline(time.Now().Add(observationTimeout)); err != nil {
		t.Fatal(err)
	}
	var data [1]byte
	if _, err := client.Read(data[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("compromised broker lease was not closed: %v", err)
	}
	select {
	case err := <-observed:
		if err == nil {
			t.Fatal("compromise was reported as recovery")
		}
	case <-ctx.Done():
		t.Fatal("compromise did not publish its credential failure")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("compromised lease removed the replacement owner's directory")
	}
}

func TestClaudeRefreshLockCompromiseCannotRecoverInPlace(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "claude")
	lease, err := acquireClaudeRefreshLock(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lease.close(); err == nil {
			t.Error("compromised lease cleanup appeared healthy")
		}
	})
	path, previous := lease.dirs[0].path, lease.dirs[0].mtime
	changed := previous.Add(time.Hour)
	if err := os.Chtimes(path, changed, changed); err != nil {
		t.Fatal(err)
	}
	if err := lease.check(); err == nil {
		t.Fatal("ownership change did not compromise the lease")
	}
	select {
	case <-lease.compromised:
	default:
		t.Fatal("ownership failure did not signal compromise")
	}
	if err := os.Chtimes(path, previous, previous); err != nil {
		t.Fatal(err)
	}
	if err := lease.renew(); err == nil {
		t.Fatal("restoring the timestamp revived a compromised lease")
	}
	if err := lease.check(); err == nil {
		t.Fatal("repeated ownership checks revived a compromised lease")
	}
}
