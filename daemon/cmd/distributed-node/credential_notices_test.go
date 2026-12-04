package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestCredentialNoticesProducerProfileLifecycle(t *testing.T) {
	var notices []protocol.Notice
	reporter := newCredentialNotices(func(notice protocol.Notice) { notices = append(notices, notice) })
	var keys []string
	for _, env := range [][]string{{}, {"CLAUDE_CONFIG_DIR=/private/custom-profile"}} {
		profile, err := claudecredentials.ResolveProfile("/private/home", env, "fixture-user")
		if err != nil {
			t.Fatal(err)
		}
		identity := profile.Service + "/" + profile.Account
		keys = append(keys, "grant-unavailable:"+identity, "grant-write-failed:"+identity)
	}
	keys = append(keys, "grant-unavailable:other-provider", "grant-write-failed:other-provider")
	for _, key := range keys {
		if strings.Contains(key, "/private/") {
			t.Fatalf("notice key exposes a profile directory: %s", key)
		}
		for range 3 {
			reporter.report(protocol.Notice{Source: "oauth", Key: key, Cleared: true})
		}
	}
	if len(notices) != 0 {
		t.Fatal("first healthy observations published clears")
	}
	for i, key := range keys {
		for range 3 {
			reporter.report(protocol.Notice{Source: "oauth", Key: key, Detail: "storage unavailable"})
		}
		if len(notices) != i+1 || notices[i].Key != key || notices[i].Cleared {
			t.Fatalf("failure was not published once for %s: %+v", key, notices)
		}
	}
	for i, key := range keys {
		for range 3 {
			reporter.report(protocol.Notice{Source: "oauth", Key: key, Cleared: true})
		}
		if len(notices) != len(keys)+i+1 || notices[len(keys)+i].Key != key || !notices[len(keys)+i].Cleared {
			t.Fatalf("recovery cleared the wrong producer/profile: %+v", notices)
		}
		// Poll every unresolved condition again: another producer's recovery
		// must neither clear it nor make its next failure a new warning.
		for _, unresolved := range keys[i+1:] {
			reporter.report(protocol.Notice{Source: "oauth", Key: unresolved, Detail: "storage unavailable"})
		}
	}
	for _, key := range keys {
		reporter.report(protocol.Notice{Source: "oauth", Key: key, Detail: "locked again"})
	}
	if len(notices) != 3*len(keys) {
		t.Fatal("a new failure after recovery was suppressed")
	}
}

func TestCredentialNoticesConcurrentPolling(t *testing.T) {
	var notices []protocol.Notice
	reporter := newCredentialNotices(func(notice protocol.Notice) { notices = append(notices, notice) })
	for _, cleared := range []bool{false, true} {
		var workers sync.WaitGroup
		for range 16 {
			workers.Go(func() {
				reporter.report(protocol.Notice{Source: "oauth", Key: "grant-write-failed:claude", Cleared: cleared})
			})
		}
		workers.Wait()
	}
	if len(notices) != 2 || notices[0].Cleared || !notices[1].Cleared {
		t.Fatalf("concurrent polls = %+v", notices)
	}
}

func TestCredentialNoticesReplaySerializesRecovery(t *testing.T) {
	var notices []protocol.Notice
	var replaying bool
	entered, release := make(chan struct{}), make(chan struct{})
	reporter := newCredentialNotices(func(notice protocol.Notice) {
		if replaying && !notice.Cleared {
			close(entered)
			<-release
		}
		notices = append(notices, notice)
	})
	publish := func(active []protocol.Notice) {
		for _, notice := range active {
			reporter.announce(notice)
		}
	}
	reporter.grant("grant-write-failed:claude", "claude", os.ErrPermission)
	replaying = true
	replayed := make(chan struct{})
	go func() {
		defer close(replayed)
		reporter.replay(publish)
	}()
	<-entered
	started, recovered := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(recovered)
		close(started)
		reporter.grant("grant-write-failed:claude", "claude", nil)
	}()
	<-started
	close(release)
	<-replayed
	<-recovered
	if len(notices) != 3 || notices[1].Cleared || !notices[2].Cleared || notices[0].At != notices[1].At {
		t.Fatalf("replay/recovery order = %+v", notices)
	}
	reporter.replay(publish)
	if len(notices) != 3 {
		t.Fatal("replay resurrected a recovered condition")
	}
}

// The real descriptor filesystem permits reads but refuses creating temporary
// files, even as root. Switching only the owned directory symlink back to an
// ordinary directory allows a real retry without changing the broker source.
func TestCredentialNoticesBrokerWriteRecovery(t *testing.T) {
	const requestTimeout = 5 * time.Second
	for _, leased := range []bool{false, true} {
		t.Run(fmt.Sprintf("leased=%t", leased), func(t *testing.T) {
			home := t.TempDir()
			body := []byte(`{"oauth":{"access":"fixture-access","refresh":"fixture-refresh"}}`)
			file := filepath.Join(home, "document")
			if err := os.WriteFile(file, body, 0o600); err != nil {
				t.Fatal(err)
			}
			fd, err := os.Open(file)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = fd.Close() })
			directory := filepath.Join(home, "authority")
			if err := os.Symlink("/dev/fd", directory); err != nil {
				t.Fatal(err)
			}
			filename := fmt.Sprint(fd.Fd())
			catalog := &sandbox.Catalog{Services: map[string]sandbox.Service{}}
			for _, service := range []string{"claude", "other"} {
				catalog.Services[service] = sandbox.Service{OAuth: &sandbox.OAuthService{Source: &sandbox.GrantFile{
					Path: filepath.Join(directory, filename), Object: "oauth", Access: "access", Refresh: "refresh",
				}}}
			}
			store, err := oauthgrant.NewStore(catalog, home, nil)
			if err != nil {
				t.Fatal(err)
			}
			sentinels, err := oauthgrant.NewSentinelStore(home)
			if err != nil {
				t.Fatal(err)
			}
			minted, err := oauthgrant.NewMintStore(home)
			if err != nil {
				t.Fatal(err)
			}
			// Keep the socket below macOS's Unix socket path length limit.
			socketDir, err := os.MkdirTemp("", "credential-notices-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
			socket := filepath.Join(socketDir, "broker.sock")
			broker, err := oauthgrant.Listen(t.Context(), socket, store, sentinels, minted)
			if err != nil {
				t.Fatal(err)
			}
			notices := make(chan protocol.Notice, 16)
			nextNotice := func() protocol.Notice {
				t.Helper()
				// The broker observes the operation before returning its response.
				select {
				case notice := <-notices:
					return notice
				default:
					t.Fatal("broker returned without the expected notice")
					return protocol.Notice{}
				}
			}
			reporter := newCredentialNotices(func(notice protocol.Notice) { notices <- notice })
			broker.Notify = reporter.grant
			done := make(chan error, 1)
			go func() { done <- broker.Serve(t.Context()) }()
			t.Cleanup(func() {
				if err := broker.Close(); err != nil {
					t.Error(err)
				}
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
			request := func(action, service string, generation uint64) oauthgrant.Response {
				t.Helper()
				conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close() //nolint:errcheck // response decode establishes completion
				if err := conn.SetDeadline(time.Now().Add(requestTimeout)); err != nil {
					t.Fatal(err)
				}
				encoder, decoder := json.NewEncoder(conn), json.NewDecoder(conn)
				exchange := func(req oauthgrant.Request) oauthgrant.Response {
					t.Helper()
					if err := encoder.Encode(req); err != nil {
						t.Fatal(err)
					}
					var response oauthgrant.Response
					if err := decoder.Decode(&response); err != nil {
						t.Fatal(err)
					}
					return response
				}
				grantID := "tpc_notice/" + service
				if leased && action == "commit" {
					response := exchange(oauthgrant.Request{Action: "acquire", GrantID: grantID})
					if response.Error != "" || response.Access == "" {
						t.Fatal("precondition: failed to acquire readable grant")
					}
				}
				return exchange(oauthgrant.Request{Action: action, GrantID: grantID, Generation: generation, Access: "rotated-access", Refresh: "rotated-refresh"})
			}
			quiet := func() {
				t.Helper()
				select {
				case notice := <-notices:
					t.Fatalf("unexpected notice: %+v", notice)
				default:
				}
			}
			loaded := request("load", "claude", 0)
			if loaded.Error != "" || loaded.Access != "fixture-access" || loaded.Generation == 0 {
				t.Fatal("precondition: descriptor credential is not readable")
			}
			quiet()
			for i := range 3 {
				failed := request("commit", "claude", loaded.Generation)
				if failed.Error != "grant_unavailable" {
					t.Fatalf("expected real write refusal: %+v", failed)
				}
				if i == 0 {
					notice := nextNotice()
					if notice.Key != "grant-write-failed:claude" || notice.Cleared || !strings.Contains(notice.Detail, "write oauth credential file") || notice.TopicID != "" {
						t.Fatalf("write notice = %+v", notice)
					}
					for _, secret := range []string{"fixture-access", "fixture-refresh", "rotated-access", "rotated-refresh"} {
						if strings.Contains(notice.Detail, secret) {
							t.Fatal("write notice exposed a credential")
						}
					}
				}
				for _, service := range []string{"claude", "other"} {
					if response := request("load", service, 0); response.Error != "" || response.Access != "fixture-access" {
						t.Fatal("write refusal prevented subsequent reads")
					}
				}
				quiet()
			}
			// A stale generation is a concurrency refusal, not storage recovery.
			if response := request("commit", "claude", loaded.Generation+1); !response.Conflict {
				t.Fatal("stale commit was not a conflict")
			}
			quiet()
			if err := os.Remove(directory); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(directory, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, filename), body, 0o600); err != nil {
				t.Fatal(err)
			}
			if response := request("commit", "other", loaded.Generation); response.OK == nil || !*response.OK {
				t.Fatalf("other service retry failed: %+v", response)
			}
			quiet()
			current := request("load", "claude", 0)
			if response := request("commit", "claude", current.Generation); response.OK == nil || !*response.OK {
				t.Fatalf("write retry failed: %+v", response)
			}
			if notice := nextNotice(); notice.Key != "grant-write-failed:claude" || !notice.Cleared || notice.Detail != "" {
				t.Fatalf("write recovery = %+v", notice)
			}
			if response := request("load", "claude", 0); response.Error != "" || response.Access != "rotated-access" {
				t.Fatal("successful commit was not persisted")
			}
			quiet()
			credentialPath := filepath.Join(directory, filename)
			if err := os.WriteFile(credentialPath, []byte("{invalid"), 0o600); err != nil {
				t.Fatal(err)
			}
			for i := range 3 {
				if response := request("load", "claude", 0); response.Error != "grant_unavailable" {
					t.Fatal("malformed document did not fail closed")
				}
				if i == 0 {
					if notice := nextNotice(); notice.Key != "grant-unavailable:claude" || notice.Cleared || !strings.Contains(notice.Detail, "malformed JSON") {
						t.Fatalf("read failure = %+v", notice)
					}
				}
				quiet()
			}
			if err := os.Remove(credentialPath); err != nil {
				t.Fatal(err)
			}
			if response := request("load", "claude", 0); response.Error != "" || response.Access != "" || response.Generation != 0 {
				t.Fatal("missing login was treated as broken access")
			}
			if notice := nextNotice(); notice.Key != "grant-unavailable:claude" || !notice.Cleared {
				t.Fatalf("read recovery = %+v", notice)
			}
			if response := request("load", "claude", 0); response.Error != "" {
				t.Fatal("missing login poll failed")
			}
			quiet()
		})
	}
}
