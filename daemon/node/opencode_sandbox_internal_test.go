package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The hypervisor is unavailable to these units; credential stores, custody
// files and environment composition use their real production implementations.
type openCodeCleanupVM struct {
	scriptedGuest
	t               *testing.T
	sentinels       *oauthgrant.SentinelStore
	identity        string
	deleteErr       error
	sentinelFailure string
	live            bool
	launch          map[string]string
}

func (m *openCodeCleanupVM) Delete(_ context.Context, topic string, generation uint64) error {
	if protocol.TopicResourceIdentity(topic, generation) != m.identity {
		m.t.Fatal("deleted a different generation")
	}
	held, err := m.sentinels.Held(m.identity)
	if err != nil || len(held) == 0 {
		m.t.Fatalf("sentinels removed before shutdown: %v %v", held, err)
	}
	if m.deleteErr == nil {
		m.live = false
	}
	if m.sentinelFailure != "" {
		file := filepath.Join(m.sentinelFailure, oauthgrant.SentinelFileName)
		if err := os.Rename(file, file+".saved"); err != nil {
			m.t.Fatal(err)
		}
		if err := os.Mkdir(file, 0o700); err != nil {
			m.t.Fatal(err)
		}
	}
	return m.deleteErr
}

func (m *openCodeCleanupVM) Inventory(context.Context) ([]vm.TopicResources, error) {
	if !m.live {
		return nil, nil
	}
	return []vm.TopicResources{{Topic: "tpc_native_cleanup", Generation: 1, Sandbox: protocol.SandboxResourceIdentity("tpc_native_cleanup", 1)}}, nil
}

func (m *openCodeCleanupVM) GuestArgv(_ string, _ uint64, argv []string, _, _ string, env map[string]string) ([]string, bool) {
	m.launch = env
	return argv, true
}

func TestOpenCodeSandboxCustodyRetiresAfterShutdownAndSentinels(t *testing.T) {
	for _, path := range []string{"cancelled preparation", "exact cleanup"} {
		for _, failure := range []string{"", "shutdown", "sentinels", "custody", "omitted VM"} {
			if path == "cancelled preparation" && failure == "omitted VM" {
				continue
			}
			t.Run(path+"/"+failure, func(t *testing.T) {
				const topic = "tpc_native_cleanup"
				identity := protocol.TopicResourceIdentity(topic, 1)
				home := t.TempDir()
				claudeDir := filepath.Join(home, ".claude")
				if err := os.Mkdir(claudeDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(claudeDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"claude-access","refreshToken":"claude-refresh","expiresAt":100}}`), 0o600); err != nil {
					t.Fatal(err)
				}
				catalog, err := sandbox.DefaultCatalog()
				if err != nil {
					t.Fatal(err)
				}
				store, err := oauthgrant.NewStore(catalog, home, nil)
				if err != nil {
					t.Fatal(err)
				}
				database := filepath.Join(home, "native.db")
				db, err := sql.Open("sqlite", database)
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.ExecContext(t.Context(), `CREATE TABLE credential (id text PRIMARY KEY, integration_id text, label text NOT NULL, value text NOT NULL, connector_id text, method_id text, active integer, time_created integer NOT NULL, time_updated integer NOT NULL);
INSERT INTO credential VALUES ('account', 'anthropic', '', '{"type":"oauth","methodID":"claude-max","access":"native-access","refresh":"native-refresh","expires":100}', NULL, NULL, 1, 1, 1)`)
				if err := errors.Join(err, db.Close()); err != nil {
					t.Fatal(err)
				}
				binding, err := oauthgrant.SelectOpenCode(t.Context(), database, "anthropic", "claude-max")
				if err != nil {
					t.Fatal(err)
				}
				id := sandbox.GrantID(identity, "opencode-anthropic")
				newID := sandbox.GrantID(protocol.TopicResourceIdentity(topic, 2), "opencode-anthropic")
				for _, grantID := range []string{id, newID} {
					if err := store.BindOpenCode(grantID, binding, sandbox.TokenShapeOpaque, nil); err != nil {
						t.Fatal(err)
					}
				}
				before, err := store.Load(t.Context(), id)
				if err != nil || before.Access != "native-access" {
					t.Fatalf("binding: %+v %v", before, err)
				}
				sentinels, err := oauthgrant.NewSentinelStore(home)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := sentinels.For(identity, "opencode-anthropic", sandbox.TokenShapeOpaque, before); err != nil {
					t.Fatal(err)
				}
				custody := filepath.Join(home, "custody.json")
				if err := os.WriteFile(custody, []byte(`{"generation":1}`), 0o600); err != nil {
					t.Fatal(err)
				}
				retired := false
				manager := &openCodeCleanupVM{t: t, sentinels: sentinels, identity: identity, live: true}
				store.RetireOpenCodeCustody = func(resource string) error {
					if resource != identity || manager.live {
						t.Fatal("retirement before exact shutdown")
					}
					if held, err := sentinels.Held(identity); err != nil || len(held) != 0 {
						t.Fatalf("retirement before sentinel deletion: %v %v", held, err)
					}
					if failure == "custody" {
						return errors.New("custody write failed")
					}
					retired = true
					return os.Remove(custody)
				}
				n := &Node{prep: map[string]*sandboxPrep{}}
				n.UseSandbox(manager, catalog, nil, nil)
				n.UseSandboxOAuth(sentinels, "", store, nil)
				if failure == "shutdown" {
					manager.deleteErr = errors.New("shutdown failed")
				}
				if failure == "sentinels" {
					// A real filesystem failure, not an injected sentinel-store stub.
					manager.sentinelFailure = home
				}
				var cleanupErr error
				if path == "cancelled preparation" {
					cleanupErr = n.cleanupSandbox(t.Context(), topic, 1, manager, sentinels)
				} else {
					resources := protocol.TopicResources{VMs: []string{protocol.SandboxResourceIdentity(topic, 1)}, Sentinels: []string{identity}}
					if failure == "omitted VM" {
						resources.VMs = nil
					}
					ack, err := n.cleanupExactResources(t.Context(), topic, "op_cleanup", 1, 1, resources)
					cleanupErr = err
					if ack.Sentinels.Outcome == protocol.CleanupFailed {
						cleanupErr = errors.New(ack.Sentinels.Message)
					}
				}
				if (cleanupErr != nil) != (failure != "") || retired != (failure == "") {
					t.Fatalf("cleanup err %v retired %v", cleanupErr, retired)
				}
				_, loadErr := store.Load(t.Context(), id)
				if (loadErr != nil) != retired {
					t.Fatalf("registration retirement: %v", loadErr)
				}
				after, err := store.Load(t.Context(), newID)
				if err != nil || after != before {
					t.Fatalf("new generation or host row changed: %+v %v", after, err)
				}
				claude, err := store.Load(t.Context(), "anthropic")
				if err != nil || claude.Access != "claude-access" || claude.Refresh != "claude-refresh" {
					t.Fatalf("Claude credentials changed: %+v %v", claude, err)
				}
				if failure == "custody" {
					// Retry with absent sentinels must still retire custody and registrations.
					store.RetireOpenCodeCustody = func(resource string) error {
						if resource != identity || manager.live {
							t.Fatal("retry changed custody")
						}
						return os.Remove(custody)
					}
					result := n.cleanupOAuthAfterShutdown(t.Context(), topic, 1, []string{identity})
					if result.Outcome != protocol.CleanupAbsent {
						t.Fatalf("custody retry: %+v", result)
					}
					if _, err := store.Load(t.Context(), id); err == nil {
						t.Fatal("retry retained native registration")
					}
				}
			})
		}
	}
}

// launchDocument is the inline OpenCode document a guest launch received.
type launchDocument struct {
	Model     string `json:"model"`
	Providers map[string]struct {
		Settings struct {
			Transport   string  `json:"transport"`
			Temperature float64 `json:"temperature"`
		} `json:"settings"`
	} `json:"providers"`
	Plugins []struct {
		Package string `json:"package"`
	} `json:"plugins"`
}

// openCodeLaunchNode is a node with a ready generation 7 of tpc_env whose stamp
// declares opencode and selects openai and opencode-anthropic. brokered mints both services'
// sentinels for that generation, as preparation does for a brokered grant;
// without it the services were skipped (IDL 0111) and hold none.
func openCodeLaunchNode(t *testing.T, brokered bool) (*Node, *openCodeCleanupVM) {
	t.Helper()

	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	sentinels, err := oauthgrant.NewSentinelStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity := protocol.TopicResourceIdentity("tpc_env", 7)
	if brokered {
		for _, service := range []string{"openai", "opencode-anthropic"} {
			if _, err := sentinels.For(identity, service, catalog.Services[service].OAuth.SentinelShape(), oauthgrant.Grant{Access: "access", Refresh: "refresh"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Another generation's sentinels never count for this one.
	if _, err := sentinels.For(protocol.TopicResourceIdentity("tpc_env", 6), "openai", catalog.Services["openai"].OAuth.SentinelShape(), oauthgrant.Grant{Access: "access", Refresh: "refresh"}); err != nil {
		t.Fatal(err)
	}
	manager := &openCodeCleanupVM{}
	stamp := &protocol.EffectiveSandboxConfig{YAML: []byte("image: ghcr.io/acme/dev:1\nharnesses: [opencode]\nsecrets:\n  services: [openai, opencode-anthropic]\n")}
	n := &Node{prep: map[string]*sandboxPrep{"tpc_env": {status: prepReady, generation: 7, effective: stamp}}}
	n.UseSandbox(manager, catalog, nil, nil)
	n.UseSandboxOAuth(sentinels, "", nil, nil)
	return n, manager
}

// A topic whose OpenCode services were skipped launches with the project's
// inline document as written: no login plugin pinned and no transport forced,
// as in the global document its preparation wrote without those grants.
func TestOpenCodeGuestLaunchOfASkippedTopicPinsNothing(t *testing.T) {
	n, manager := openCodeLaunchNode(t, false)
	env := map[string]string{"HOME": t.TempDir(), "OPENCODE_CONFIG_CONTENT": `{"providers":{"openai":{"settings":{"transport":"websocket"}}}}`}
	if _, err := n.guestArgvIn("tpc_env", 7, []string{"opencode"}, "project", "", env); err != nil {
		t.Fatal(err)
	}
	var document launchDocument
	if err := json.Unmarshal([]byte(manager.launch["OPENCODE_CONFIG_CONTENT"]), &document); err != nil {
		t.Fatal(err)
	}
	if document.Providers["openai"].Settings.Transport != "websocket" {
		t.Fatalf("a skipped openai service forced transport: %+v", document)
	}
	if len(document.Plugins) != 0 {
		t.Fatalf("a skipped opencode-anthropic service pinned plugins: %+v", document.Plugins)
	}
}

// A topic that declares no opencode launches with the project's inline
// document byte for byte: the node prepares no OpenCode for it (ADR 0062).
func TestOpenCodeGuestLaunchWithoutDeclaredOpenCodeLeavesTheInlineDocument(t *testing.T) {
	n, manager := openCodeLaunchNode(t, true)
	n.prep["tpc_env"].effective = &protocol.EffectiveSandboxConfig{YAML: []byte("secrets:\n  services: [github]\n")}
	const inline = `{"providers":{"openai":{"settings":{"transport":"websocket"}}}}`
	env := map[string]string{"HOME": t.TempDir(), "OPENCODE_CONFIG_CONTENT": inline}
	if _, err := n.guestArgvIn("tpc_env", 7, []string{"opencode"}, "project", "", env); err != nil {
		t.Fatal(err)
	}
	if got := manager.launch["OPENCODE_CONFIG_CONTENT"]; got != inline {
		t.Fatalf("OPENCODE_CONFIG_CONTENT = %s, want the project's document unchanged", got)
	}
}

func TestOpenCodeGuestLaunchComposesAfterTheHubsGuestEnvironment(t *testing.T) {
	n, manager := openCodeLaunchNode(t, true)
	env := map[string]string{"HOME": t.TempDir(), "OPENCODE_CONFIG_CONTENT": `{"model":"openai/chosen","providers":{"openai":{"settings":{"transport":"websocket","temperature":0.3}},"other":{"settings":{"transport":"websocket"}}}}`}
	if _, err := n.guestArgvIn("tpc_env", 7, []string{"opencode"}, "project", "", env); err != nil {
		t.Fatal(err)
	}
	var document launchDocument
	if err := json.Unmarshal([]byte(manager.launch["OPENCODE_CONFIG_CONTENT"]), &document); err != nil {
		t.Fatal(err)
	}
	if document.Model != "openai/chosen" || document.Providers["openai"].Settings.Transport != "http" || document.Providers["openai"].Settings.Temperature != 0.3 || document.Providers["other"].Settings.Transport != "websocket" {
		t.Fatalf("inline composition: %+v", document)
	}
	if len(document.Plugins) != 1 || document.Plugins[0].Package != vm.OpenCodeGuestAuthPlugin {
		t.Fatalf("guest plugins: %+v", document.Plugins)
	}
	if strings.Contains(env["OPENCODE_CONFIG_CONTENT"], `"http"`) {
		t.Fatal("mutated caller environment")
	}
	manager.launch = nil
	env["OPENCODE_CONFIG_CONTENT"] = `{"providers":{"openai":false}}`
	if _, err := n.guestArgvIn("tpc_env", 7, []string{"opencode"}, "project", "", env); err == nil || manager.launch != nil {
		t.Fatal("invalid inline configuration reached guest launch")
	}
}

// A node with sandboxes switched off runs no VM, so a deleted topic's
// sentinels, minted while sandboxes were on, go without a shutdown to confirm.
func TestCleanupWithoutSandboxManagerDeletesSentinels(t *testing.T) {
	home := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(home)
	if err != nil {
		t.Fatal(err)
	}
	identity := protocol.TopicResourceIdentity("t_cleanup", 1)
	if _, err := sentinels.For(identity, "anthropic", sandbox.TokenShapeOpaque, oauthgrant.Grant{Access: "access", Refresh: "refresh"}); err != nil {
		t.Fatal(err)
	}
	if held, err := sentinels.Held(identity); err != nil || len(held) == 0 {
		t.Fatalf("precondition: sentinels not held: %v %v", held, err)
	}
	n := &Node{prep: map[string]*sandboxPrep{}}
	if err := n.cleanupSandbox(t.Context(), "t_cleanup", 1, nil, sentinels); err != nil {
		t.Fatal(err)
	}
	if held, err := sentinels.Held(identity); err != nil || len(held) != 0 {
		t.Fatalf("sentinels survived topic deletion: %v %v", held, err)
	}
}
