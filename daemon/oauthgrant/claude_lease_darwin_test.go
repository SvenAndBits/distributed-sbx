//go:build darwin && cgo

package oauthgrant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
)

// The barrier delays returning an actual native read, not a replacement payload.
type blockedNativeLeaseRead struct {
	claudecredentials.Keychain
	cancelled <-chan struct{}
	observed  chan error
	release   chan struct{}
}

func (k blockedNativeLeaseRead) ReadNative(profile claudecredentials.Profile) (claudecredentials.Item, error) {
	item, err := k.Keychain.ReadNative(profile)
	k.observed <- err
	select {
	case <-k.release:
		return item, err
	case <-k.cancelled:
		return claudecredentials.Item{}, context.Canceled
	}
}

func TestNativeClaudeKeychainLeaseCompromiseDuringRead(t *testing.T) {
	const fixtureEnv = "DISTRIBUTED_CLAUDE_LEASE_KEYCHAIN_FIXTURE"
	path := os.Getenv(fixtureEnv)
	if path == "" {
		path = filepath.Join(t.TempDir(), "Library", "Keychains", "lease.keychain-db")
		if err := grantKeychainFixture(path, true); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := grantKeychainFixture(path, false); err != nil {
				t.Error(err)
			}
		})
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeClaudeKeychainLeaseCompromiseDuringRead$")
		command.Env = append(os.Environ(), fixtureEnv+"="+path)
		output, err := command.CombinedOutput()
		if ctx.Err() != nil {
			t.Fatal("native lease fixture exceeded its deadline")
		}
		if err != nil {
			t.Fatalf("native lease fixture: %v: %s", err, output)
		}
		return
	}
	for _, heartbeat := range []bool{false, true} {
		name := "post-read ownership check"
		if heartbeat {
			name = "heartbeat compromise"
		}
		t.Run(name, func(t *testing.T) {
			const requestTimeout = 5 * time.Second
			ctx, cancel := context.WithTimeout(t.Context(), requestTimeout)
			defer cancel()
			keychain := claudecredentials.NewKeychain(path)
			profile := claudecredentials.Profile{Directory: filepath.Join(t.TempDir(), "profile"), Service: "distributed-lease-fixture", Account: "fixture"}
			payload := []byte(`{"claudeAiOauth":{"accessToken":"fixture-access","refreshToken":"fixture-refresh"},"unrelated":true}`)
			if err := grantKeychainWriteFixture(path, profile, payload); err != nil {
				t.Fatal(err)
			}
			store, _ := testStore(t, `{"claudeAiOauth":{"accessToken":"file-access","refreshToken":"file-refresh"}}`)
			source := store.sources["claude"]
			source.native = &nativeClaudeSource{keychain: keychain, profile: profile}
			grant, err := store.Load(ctx, "claude")
			if err != nil || grant.Access != "fixture-access" || grant.Refresh != "fixture-refresh" {
				t.Fatal("precondition: native grant was not readable")
			}
			blocked := blockedNativeLeaseRead{Keychain: keychain, cancelled: ctx.Done(), observed: make(chan error, 1), release: make(chan struct{})}
			unblock := sync.OnceFunc(func() { close(blocked.release) })
			defer unblock()
			source.native.keychain = blocked
			// Keep the owned socket path below Darwin's Unix socket path limit.
			directory, err := os.MkdirTemp("", "oauth-lease-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.RemoveAll(directory); err != nil {
					t.Error(err)
				}
			})
			socket := filepath.Join(directory, "grant.sock")
			broker, err := Listen(ctx, socket, store, testSentinels(t), testMinted(t))
			if err != nil {
				t.Fatal(err)
			}
			served := make(chan error, 1)
			go func() { served <- broker.Serve(ctx) }()
			t.Cleanup(func() {
				if err := broker.Close(); err != nil {
					t.Error(err)
				}
				if err := <-served; err != nil {
					t.Error(err)
				}
			})
			conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
					t.Error(err)
				}
			})
			if err := conn.SetDeadline(time.Now().Add(requestTimeout)); err != nil {
				t.Fatal(err)
			}
			if err := json.NewEncoder(conn).Encode(Request{Action: actionAcquire, GrantID: testGrant}); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-blocked.observed:
				if err != nil {
					t.Fatalf("precondition: blocked native read failed: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("broker did not enter the native read")
			}
			// The read barrier establishes that acquisition finished and prevents
			// release from racing this observation of the held lease.
			lease := source.native.lease
			lockPath := filepath.Join(profile.Directory, ".oauth_refresh.lock")
			changed := time.Now().Add(time.Hour)
			if err := os.Chtimes(lockPath, changed, changed); err != nil {
				t.Fatal(err)
			}
			if heartbeat {
				if err := lease.renew(); err == nil {
					t.Fatal("heartbeat accepted changed ownership")
				}
			}
			unblock()
			var response Response
			err = json.NewDecoder(conn).Decode(&response)
			if err != nil && !errors.Is(err, io.EOF) {
				t.Fatalf("lease failed without its expected rejection or EOF: %v", err)
			}
			if response.Access != "" || response.Refresh != "" || err == nil && response.Error != "grant_unavailable" {
				t.Fatal("compromised lease lent a credential grant")
			}
			source.mu.Lock()
			held := source.native.lease != nil
			source.mu.Unlock()
			if held {
				t.Fatal("broker retained its compromised lease")
			}
			if _, err := os.Stat(lockPath); err != nil {
				t.Fatal("cleanup removed the replacement lock owner's directory")
			}
			item, err := keychain.ReadNative(profile)
			if err != nil || string(item.Payload()) != string(payload) {
				t.Fatal("rejected lease changed the native credential")
			}
		})
	}
}
