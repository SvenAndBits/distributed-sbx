package api_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relay"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"golang.org/x/crypto/ssh"
)

func TestRelaySettings(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	var settings api.HubSettingsStatus
	h.call("GET", "/api/settings", nil, 200, &settings)
	if settings.Relay != (api.RelaySettingsStatus{}) {
		t.Fatalf("default relay settings = %+v", settings.Relay)
	}
	for _, configured := range []struct {
		manager *relay.Leases
		origin  string
	}{
		{nil, ""},
		{&relay.Leases{}, ""},
		{&relay.Leases{Config: relay.Config{Host: "relay.example", Scheme: "https"}}, "https://relay.example"},
		// The scheme's default port is left out, and any other port kept.
		{&relay.Leases{Config: relay.Config{Host: "relay.example:443", Scheme: "https"}}, "https://relay.example"},
		{&relay.Leases{Config: relay.Config{Host: "relay.example:8443", Scheme: "https"}}, "https://relay.example:8443"},
		{&relay.Leases{Config: relay.Config{Host: "relay.localhost:80", Scheme: "http"}}, "http://relay.localhost"},
	} {
		manager := configured.manager
		h.api.Relay = manager
		for _, want := range []bool{true, false} {
			var saved api.RelaySettingsStatus
			h.call("PUT", "/api/settings/relay", map[string]bool{"rewriteHost": want}, 200, &saved)
			expected := api.RelaySettingsStatus{
				Enabled:     manager != nil && manager.Config.Host != "",
				RewriteHost: want,
				Origin:      configured.origin,
			}
			h.call("GET", "/api/settings", nil, 200, &settings)
			if saved != expected || settings.Relay != expected {
				t.Fatalf("saved = %+v, read = %+v; want %+v", saved, settings.Relay, expected)
			}
		}
	}
	h.call("PUT", "/api/settings/relay", map[string]bool{"rewriteHost": true}, 200, nil)
	for _, body := range []string{`{}`, `{"rewriteHost":null}`, `{"rewriteHost":"false"}`, `{"rewriteHost":1}`} {
		h.call("PUT", "/api/settings/relay", json.RawMessage(body), 400, nil)
	}
	h.call("GET", "/api/settings", nil, 200, &settings)
	if !settings.Relay.RewriteHost {
		t.Fatal("invalid update changed the default")
	}
	r, err := http.NewRequestWithContext(t.Context(), "PUT", h.url+"/api/settings/relay", strings.NewReader(`{"rewriteHost":false}`))
	if err != nil {
		t.Fatal(err)
	}
	response, err := h.client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated update = %d", response.StatusCode)
	}
}

func TestPreviewCapSetting(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	var settings api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)
	if settings.PreviewCap != store.DefaultPreviewCap {
		t.Fatalf("default preview cap = %d", settings.PreviewCap)
	}
	for _, want := range []int64{store.MinPreviewCap, 64 << 20, store.MaxPreviewCap} {
		var got struct {
			Cap int64 `json:"cap"`
		}
		h.call(http.MethodPut, "/api/settings/preview-cap", map[string]int64{"cap": want}, http.StatusOK, &got)
		h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)
		if got.Cap != want || settings.PreviewCap != want {
			t.Fatalf("saved cap = %d, settings cap = %d; want %d", got.Cap, settings.PreviewCap, want)
		}
	}
	for _, body := range []string{`{}`, `{"cap":null}`, `{"cap":-1}`, `{"cap":0}`, `{"cap":1048575}`, `{"cap":536870913}`} {
		var problem auth.Problem
		h.call(http.MethodPut, "/api/settings/preview-cap", json.RawMessage(body), http.StatusBadRequest, &problem)
		if problem.Error != "Preview cap must be between 1 MiB and 512 MiB" {
			t.Fatalf("body %s: error = %q", body, problem.Error)
		}
	}
	for _, body := range []string{`{"cap":"32"}`, `{"cap":1048576.5}`, `{"cap":true}`, `{"cap":9223372036854775808}`} {
		h.call(http.MethodPut, "/api/settings/preview-cap", json.RawMessage(body), http.StatusBadRequest, nil)
	}
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)
	if settings.PreviewCap != store.MaxPreviewCap {
		t.Fatalf("invalid update changed cap: %d", settings.PreviewCap)
	}
	for range 2 {
		h.call(http.MethodDelete, "/api/settings/preview-cap", nil, http.StatusNoContent, nil)
	}
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)
	if settings.PreviewCap != store.DefaultPreviewCap {
		t.Fatalf("cleared preview cap = %d", settings.PreviewCap)
	}
}

func TestSandboxLoggingSetting(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	var got struct {
		Level protocol.SandboxLogLevel `json:"level"`
	}
	h.call(http.MethodPut, "/api/settings/sandbox-log-level", map[string]string{"level": "debug"}, http.StatusOK, &got)
	if got.Level != protocol.SandboxLogDebug {
		t.Fatalf("saved sandbox log level = %q, want debug", got.Level)
	}
	var settings api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)
	if settings.SandboxLogLevel != protocol.SandboxLogDebug {
		t.Fatalf("settings sandbox log level = %q, want debug", settings.SandboxLogLevel)
	}

	h.call(http.MethodPut, "/api/settings/sandbox-log-level", map[string]string{"level": "verbose"}, http.StatusBadRequest, nil)
	h.call(http.MethodDelete, "/api/settings/sandbox-log-level", nil, http.StatusNoContent, nil)
	level, err := h.store.SandboxLogLevel(t.Context())
	if err != nil || level != protocol.SandboxLogOff {
		t.Fatalf("cleared sandbox log level = %q, %v; want off, nil", level, err)
	}
}

func TestSandboxInstrumentationSetting(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	var settings api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)
	if settings.SandboxInstrumentation {
		t.Fatal("sandbox instrumentation is on before anything turned it on")
	}

	for _, want := range []bool{true, false} {
		var got struct {
			Enabled bool `json:"enabled"`
		}
		h.call(http.MethodPut, "/api/settings/sandbox-instrumentation", map[string]bool{"enabled": want}, http.StatusOK, &got)
		if got.Enabled != want {
			t.Fatalf("saved sandbox instrumentation = %v, want %v", got.Enabled, want)
		}
		h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)
		if settings.SandboxInstrumentation != want {
			t.Fatalf("settings sandbox instrumentation = %v, want %v", settings.SandboxInstrumentation, want)
		}
	}
	h.call(http.MethodPut, "/api/settings/sandbox-instrumentation", json.RawMessage(`{"enabled":"yes"}`), http.StatusBadRequest, nil)

	// A body without the field is refused rather than read as off.
	h.call(http.MethodPut, "/api/settings/sandbox-instrumentation", map[string]bool{"enabled": true}, http.StatusOK, nil)
	h.call(http.MethodPut, "/api/settings/sandbox-instrumentation", json.RawMessage(`{}`), http.StatusBadRequest, nil)
	if on, err := h.store.SandboxInstrumentation(t.Context()); err != nil || !on {
		t.Fatalf("sandbox instrumentation after a body without the field = %v, %v; want on, nil", on, err)
	}
}

func TestShellSettingsAPIRoundTrip(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	shells := protocol.DefaultShellList()
	shells.Entries[4] = protocol.ShellEntry{
		Kind: protocol.ShellCustom, Enabled: true, Paths: []string{"/usr/bin/tmux"}, Args: []string{"new-session", "-A"},
	}
	h.call(http.MethodPut, "/api/settings/shells", shells, http.StatusOK, nil)

	// The shell list rides the one settings payload, nested beside the
	// sandbox identities.
	var status struct {
		Launch store.LaunchSettings `json:"launch"`
	}
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &status)
	if !reflect.DeepEqual(status.Launch.Shells, shells) {
		t.Fatalf("settings shells = %+v, want %+v", status.Launch.Shells, shells)
	}

	// The list is refused whole: sh switched off is the floor gone.
	shells.Entries[5].Enabled = false
	h.call(http.MethodPut, "/api/settings/shells", shells, http.StatusBadRequest, nil)
	h.call(http.MethodPut, "/api/settings/shells", map[string]any{}, http.StatusBadRequest, nil)
}

func newHubWithoutDEK(t *testing.T) *hub {
	t.Helper()

	return newHubWithoutDEKOn(t, storetest.New(t))
}

// newHubWithoutDEKOn is a hub without its encryption key on a database an
// earlier, keyed hub may have left secrets in.
func newHubWithoutDEKOn(t *testing.T, d storetest.Database) *hub {
	t.Helper()

	ctx := t.Context()
	db := d.Open(t)

	hashed, err := fixturePasswordHash()
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if err := db.SetOperatorPassword(ctx, hashed); err != nil {
		t.Fatalf("set password: %v", err)
	}
	config := auth.Config{Origins: []string{appOrigin}}
	way, err := auth.New(db, config)
	if err != nil {
		t.Fatalf("build auth: %v", err)
	}

	connected := &fleet{connected: map[string]nodes.Connected{}}
	when := &atomic.Pointer[time.Time]{}
	said := &sink{}
	hubAPI := &api.API{
		Store: db, Nodes: connected, Auth: way,
		Logger: slog.New(slog.NewTextHandler(said, nil)), Client: ownClient(t),
	}
	t.Cleanup(hubAPI.Stop)
	server := httptest.NewServer(config.CORS(hubAPI.Handler()))
	t.Cleanup(server.Close)

	h := &hub{
		t: t, url: server.URL, client: server.Client(), store: db, fleet: connected,
		when: when, api: hubAPI, said: said, database: d,
	}
	h.token, err = db.CreateOperatorSession(ctx, auth.SessionLifetime)
	if err != nil {
		t.Fatalf("create the operator session: %v", err)
	}

	return h
}

// A GitHub rich enough to answer the two questions validating a per-repository
// token asks — who a token is, and what it can do against a repository — off
// recorded responses keyed by the token itself. No real GitHub is reached: the
// hub is pointed at this server, exactly as the other GitHub tests do it.
//
// The tokens and what each stands for:
//
//	classic_repo    classic PAT with the repo scope        → read, write, pr
//	classic_public  classic PAT with public_repo only      → read
//	classic_none    classic PAT with no useful scope        → nothing, but valid
//	fine_all        fine-grained, pull+push on the repo     → read, write, pr
//	fine_read       fine-grained, pull only on the repo     → read
//	fine_norepo     fine-grained with no grant for the repo → nothing, but valid
//	ghp_hub         the account-wide link this hub acts as
func newGithubForCredentials(t *testing.T, registeredKeys []string) *httptest.Server {
	t.Helper()

	const expiry = "2026-12-31 00:00:00 +0000"

	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")

		classic := ""
		switch token {
		case "classic_repo":
			classic = "repo, gist"
		case "classic_public":
			classic = "public_repo"
		case "classic_none":
			classic = ""
		case "fine_all", "fine_read", "fine_norepo", "ghp_hub":
			// Fine-grained tokens (and the account link) send no scope header.
		default:
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		if strings.HasPrefix(token, "classic") {
			w.Header().Set("X-OAuth-Scopes", classic)
		}
		w.Header().Set("Github-Authentication-Token-Expiration", expiry)
		write(t, w, map[string]string{"login": "an-operator"})
	})

	mux.HandleFunc("GET /repos/{owner}/{name}", func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")

		var pull, push bool
		switch token {
		case "fine_all":
			pull, push = true, true
		case "fine_read":
			pull, push = true, false
		case "fine_norepo":
			w.WriteHeader(http.StatusNotFound)

			return
		default:
			w.WriteHeader(http.StatusNotFound)

			return
		}

		write(t, w, map[string]any{
			"full_name":   r.PathValue("owner") + "/" + r.PathValue("name"),
			"permissions": map[string]bool{"pull": pull, "push": push, "admin": false},
		})
	})

	mux.HandleFunc("GET /users/an-operator/{kind}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("kind") != "keys" && r.PathValue("kind") != "ssh_signing_keys" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("public SSH lookup sent a token")
		}
		keys := make([]map[string]string, 0, len(registeredKeys))
		for _, key := range registeredKeys {
			keys = append(keys, map[string]string{"key": key})
		}
		write(t, w, keys)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server
}

type dhiRegistryStub struct {
	server *httptest.Server
	mu     sync.Mutex
	tags   []string
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func newDHIRegistry(t *testing.T) *dhiRegistryStub {
	t.Helper()

	stub := &dhiRegistryStub{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/sbx-templates/manifests/{tag}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer pull-token" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(
				`Bearer realm=%q,service="dhi.io",scope="repository:sbx-templates:pull"`,
				stub.server.URL+"/token",
			))
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		stub.mu.Lock()
		stub.tags = append(stub.tags, r.PathValue("tag"))
		stub.mu.Unlock()
		w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
		_, _ = w.Write([]byte(`{"schemaVersion":2}`))
	})
	mux.HandleFunc("GET /token", func(w http.ResponseWriter, r *http.Request) {
		username, token, ok := r.BasicAuth()
		if !ok || username != "docker-user" || token != "good-pat" ||
			r.URL.Query().Get("service") != "dhi.io" ||
			r.URL.Query().Get("scope") != "repository:sbx-templates:pull" {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		write(t, w, map[string]string{"token": "pull-token"})
	})
	stub.server = httptest.NewServer(mux)
	t.Cleanup(stub.server.Close)

	return stub
}

func (s *dhiRegistryStub) resolvedTags() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.tags)
}

// newSigningKey generates a real OpenSSH key fixture: its private half (what
// the operator pastes), its public half (what GitHub would report), and
// its fingerprint.
func newSigningKey(t *testing.T) (private, public, fingerprint string) {
	t.Helper()

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}

	block, err := ssh.MarshalPrivateKey(key, "comment is not committer identity")
	if err != nil {
		t.Fatalf("armor the private key: %v", err)
	}
	pub, err := ssh.NewPublicKey(key.Public())
	if err != nil {
		t.Fatalf("armor the public key: %v", err)
	}
	return string(pem.EncodeToMemory(block)), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), ssh.FingerprintSHA256(pub)
}

/* --------------------------------------------------- per-repo credentials -- */

func TestAClassicTokenWithRepoScopeCanDoEverything(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithubForCredentials(t, nil).URL)

	var status api.ProjectCredentialStatus
	h.call(http.MethodPut, h.projectPath("/api/project-credentials/", "acme/payments-api"),
		map[string]string{"token": "classic_repo"}, http.StatusOK, &status)

	if !status.Present || !status.Valid || !status.Read || !status.Write || !status.PR {
		t.Fatalf("status = %+v, want a token that can do everything", status)
	}
	if status.Login != "an-operator" || status.Last4 != "repo" {
		t.Fatalf("status = %+v, want the login and last four", status)
	}
	// GitHub sent the scope header, which is the only thing that says classic.
	if status.Kind != store.ProjectTokenClassic {
		t.Fatalf("kind = %q, want %q", status.Kind, store.ProjectTokenClassic)
	}
	if status.Expiry == "" {
		t.Error("expiry is empty, want what GitHub reported")
	}

	// And it survives the round trip through the database, which is where any
	// screen that comes to show it will read it from.
	var reread api.ProjectCredentialStatus
	h.call(http.MethodGet, h.projectPath("/api/project-credentials/", "acme/payments-api"), nil, http.StatusOK, &reread)
	if reread.Kind != store.ProjectTokenClassic {
		t.Fatalf("stored kind = %q, want %q", reread.Kind, store.ProjectTokenClassic)
	}
}

func TestAClassicTokenWithoutRepoScopeIsReadOnly(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithubForCredentials(t, nil).URL)

	var status api.ProjectCredentialStatus
	h.call(http.MethodPut, h.projectPath("/api/project-credentials/", "acme/payments-api"),
		map[string]string{"token": "classic_public"}, http.StatusOK, &status)

	if !status.Valid || !status.Read {
		t.Fatalf("status = %+v, want a valid token that can read", status)
	}
	if status.Write || status.PR {
		t.Fatalf("status = %+v, want no write or pr without the repo scope", status)
	}
}

func TestAClassicTokenWithNoUsefulScopeIsValidButPowerless(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithubForCredentials(t, nil).URL)

	var status api.ProjectCredentialStatus
	h.call(http.MethodPut, h.projectPath("/api/project-credentials/", "acme/payments-api"),
		map[string]string{"token": "classic_none"}, http.StatusOK, &status)

	if !status.Valid {
		t.Fatalf("status = %+v, want valid: the token authenticated", status)
	}
	if status.Read || status.Write || status.PR {
		t.Fatalf("status = %+v, want nothing: it carries no repo scope", status)
	}
}

func TestAFineGrainedTokenWithAllThreeIsFullyCapable(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithubForCredentials(t, nil).URL)

	var status api.ProjectCredentialStatus
	h.call(http.MethodPut, h.projectPath("/api/project-credentials/", "acme/payments-api"),
		map[string]string{"token": "fine_all"}, http.StatusOK, &status)

	if !status.Valid || !status.Read || !status.Write || !status.PR {
		t.Fatalf("status = %+v, want read, write and pr", status)
	}
	// No scope header came back, which is what makes it fine-grained.
	if status.Kind != store.ProjectTokenFineGrained {
		t.Fatalf("kind = %q, want %q", status.Kind, store.ProjectTokenFineGrained)
	}
}

func TestAFineGrainedReadOnlyTokenCannotWrite(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithubForCredentials(t, nil).URL)

	var status api.ProjectCredentialStatus
	h.call(http.MethodPut, h.projectPath("/api/project-credentials/", "acme/payments-api"),
		map[string]string{"token": "fine_read"}, http.StatusOK, &status)

	if !status.Valid || !status.Read {
		t.Fatalf("status = %+v, want a valid token that can read", status)
	}
	if status.Write || status.PR {
		t.Fatalf("status = %+v, want no write or pr from a read-only grant", status)
	}
}

func TestAFineGrainedTokenWithNoGrantForTheRepoCanDoNothing(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithubForCredentials(t, nil).URL)

	var status api.ProjectCredentialStatus
	h.call(http.MethodPut, h.projectPath("/api/project-credentials/", "acme/payments-api"),
		map[string]string{"token": "fine_norepo"}, http.StatusOK, &status)

	if !status.Valid {
		t.Fatalf("status = %+v, want a valid token: it authenticated", status)
	}
	if status.Read || status.Write || status.PR {
		t.Fatalf("status = %+v, want nothing: it has no grant for this repo", status)
	}
}

func TestATokenGithubRejectsIsNotStored(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithubForCredentials(t, nil).URL)

	h.call(http.MethodPut, h.projectPath("/api/project-credentials/", "acme/payments-api"),
		map[string]string{"token": "expired-or-bogus"}, http.StatusBadRequest, nil)

	var status api.ProjectCredentialStatus
	h.call(http.MethodGet, h.projectPath("/api/project-credentials/", "acme/payments-api"), nil, http.StatusOK, &status)
	if status.Present {
		t.Fatalf("status = %+v, want none: a rejected token is not kept", status)
	}
}

func TestTheStoredProjectTokenNeverComesBack(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithubForCredentials(t, nil).URL)
	h.call(http.MethodPut, h.projectPath("/api/project-credentials/", "acme/payments-api"),
		map[string]string{"token": "classic_repo"}, http.StatusOK, nil)

	response := h.raw(http.MethodGet, h.projectPath("/api/project-credentials/", "acme/payments-api"), nil)
	defer func() { _ = response.Body.Close() }()

	body := make([]byte, 0)
	buf := make([]byte, 4096)
	for {
		n, err := response.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			break
		}
	}
	if strings.Contains(string(body), "classic_repo") {
		t.Fatalf("the token came back: %s", body)
	}
}

func TestAProjectCredentialIsClearedAgain(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithubForCredentials(t, nil).URL)
	h.call(http.MethodPut, h.projectPath("/api/project-credentials/", "acme/payments-api"),
		map[string]string{"token": "classic_repo"}, http.StatusOK, nil)

	h.call(http.MethodDelete, h.projectPath("/api/project-credentials/", "acme/payments-api"), nil, http.StatusNoContent, nil)

	var status api.ProjectCredentialStatus
	h.call(http.MethodGet, h.projectPath("/api/project-credentials/", "acme/payments-api"), nil, http.StatusOK, &status)
	if status.Present {
		t.Fatalf("status = %+v, want none after clearing", status)
	}
}

func TestAProjectCredentialPathHasToNameARepository(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithubForCredentials(t, nil).URL)
	h.call(http.MethodPut, "/api/project-credentials/distributed",
		map[string]string{"token": "classic_repo"}, http.StatusBadRequest, nil)
}

/* --------------------------------------------------- registry credentials -- */

// besidesSandboxImageRegistry drops the ghcr.io pair every fixture hub stores
// so a sandboxed create can reach the image repository. None of the credential
// tests below is about that one, and each asserts the whole list.
func besidesSandboxImageRegistry(
	statuses []store.RegistryCredentialStatus,
) []store.RegistryCredentialStatus {
	kept := []store.RegistryCredentialStatus{}
	for _, status := range statuses {
		if status.Host != sandboxImageHost {
			kept = append(kept, status)
		}
	}

	return kept
}

// dhiHostOf is the stub registry's host, which is what the credential is
// keyed on when the hub's DHI origin points at the stub.
func dhiHostOf(serverURL string) string {
	return strings.TrimPrefix(serverURL, "http://")
}

func TestDHIRegistryCredentialValidatesBothDefaultsAndReturnsStatusOnly(t *testing.T) {
	t.Parallel()

	registry := newDHIRegistry(t)
	h := newHub(t, "")
	h.api.DHIRegistry = registry.server.URL

	host := dhiHostOf(registry.server.URL)
	var status store.RegistryCredentialStatus
	h.call(http.MethodPut, "/api/settings/registries/"+host, map[string]string{
		"username": "docker-user",
		"token":    "good-pat",
	}, http.StatusOK, &status)
	if status.Host != host || status.Username != "docker-user" {
		t.Fatalf("status = %+v, want the configured pair", status)
	}
	if got := registry.resolvedTags(); !slices.Equal(got, []string{"claude-code", "opencode"}) {
		t.Fatalf("resolved tags = %v, want both release defaults", got)
	}

	var settings api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)
	if stored := besidesSandboxImageRegistry(settings.Registries); len(stored) != 1 || stored[0] != status {
		t.Fatalf("settings registries = %+v, want %+v", stored, status)
	}

	response := h.raw(http.MethodGet, "/api/settings", nil)
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if strings.Contains(string(body), "good-pat") || strings.Contains(string(body), "pull-token") {
		t.Fatalf("settings exposed a registry token: %s", body)
	}
}

func TestRejectedDHIReplacementPreservesTheStoredPair(t *testing.T) {
	t.Parallel()

	registry := newDHIRegistry(t)
	h := newHub(t, "")
	h.api.DHIRegistry = registry.server.URL

	host := dhiHostOf(registry.server.URL)
	h.call(http.MethodPut, "/api/settings/registries/"+host, map[string]string{
		"username": "docker-user",
		"token":    "good-pat",
	}, http.StatusOK, nil)
	response := h.raw(http.MethodPut, "/api/settings/registries/"+host, map[string]string{
		"username": "replacement-user",
		"token":    "rejected-pat",
	})
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("rejected replacement status = %d, want 400", response.StatusCode)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read rejection: %v", err)
	}
	if strings.Contains(string(body), "replacement-user") || strings.Contains(string(body), "rejected-pat") {
		t.Fatalf("rejection exposed candidate credentials: %s", body)
	}

	statuses, err := h.store.RegistryCredentialStatuses(t.Context())
	stored := besidesSandboxImageRegistry(statuses)
	if err != nil || len(stored) != 1 || stored[0].Username != "docker-user" {
		t.Fatalf("preserved credential = %+v, err %v, want the original username", stored, err)
	}
}

func TestDHIRegistryCredentialRequiresBothFieldsAndCanBeDeleted(t *testing.T) {
	t.Parallel()

	registry := newDHIRegistry(t)
	h := newHub(t, "")
	h.api.DHIRegistry = registry.server.URL

	host := dhiHostOf(registry.server.URL)
	h.call(http.MethodPut, "/api/settings/registries/"+host, map[string]string{
		"username": "docker-user",
	}, http.StatusBadRequest, nil)
	h.call(http.MethodPut, "/api/settings/registries/"+host, map[string]string{
		"token": "good-pat",
	}, http.StatusBadRequest, nil)
	h.call(http.MethodPut, "/api/settings/registries/host with spaces", map[string]string{
		"username": "docker-user", "token": "good-pat",
	}, http.StatusBadRequest, nil)
	h.call(http.MethodPut, "/api/settings/registries/"+host, map[string]string{
		"username": "docker-user",
		"token":    "good-pat",
	}, http.StatusOK, nil)

	h.call(http.MethodDelete, "/api/settings/registries/"+host, nil, http.StatusNoContent, nil)
	var settings api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)
	if stored := besidesSandboxImageRegistry(settings.Registries); len(stored) != 0 {
		t.Fatalf("registries = %+v, want none after delete", stored)
	}
}

func TestDHIValidationRequiresTheCredentialToBeAuthenticated(t *testing.T) {
	t.Parallel()

	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(registry.Close)

	h := newHub(t, "")
	h.api.DHIRegistry = registry.URL
	h.call(http.MethodPut, "/api/settings/registries/"+dhiHostOf(registry.URL), map[string]string{
		"username": "docker-user",
		"token":    "credential-that-was-not-checked",
	}, http.StatusBadGateway, nil)

	statuses, err := h.store.RegistryCredentialStatuses(t.Context())
	if stored := besidesSandboxImageRegistry(statuses); err != nil || len(stored) != 0 {
		t.Fatalf("stored unvalidated credential: %v (statuses %+v)", err, stored)
	}
}

func TestDHIValidationBoundsTheWholeRegistryExchange(t *testing.T) {
	t.Parallel()

	// The round trip runs on the hub's handler goroutine, so the deadline
	// crosses back over a channel rather than a shared variable.
	deadlines := make(chan time.Duration, 1)
	h := newHub(t, "")
	h.api.Client = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		remaining := time.Duration(0)
		if deadline, ok := request.Context().Deadline(); ok {
			remaining = time.Until(deadline)
		}
		deadlines <- remaining

		return nil, io.EOF
	})}
	h.call(http.MethodPut, "/api/settings/registries/dhi.io", map[string]string{
		"username": "docker-user",
		"token":    "good-pat",
	}, http.StatusBadGateway, nil)

	if remaining := <-deadlines; remaining <= 0 || remaining > 30*time.Second {
		t.Fatalf("registry request deadline is %v away, want a deadline within 30s", remaining)
	}
}

func TestDHIValidationRejectsAnOversizedTokenResponse(t *testing.T) {
	t.Parallel()

	var registry *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/sbx-templates/manifests/{tag}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(
			`Bearer realm=%q,service="dhi.io",scope="repository:sbx-templates:pull"`,
			registry.URL+"/token",
		))
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("GET /token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"token":%q}`, strings.Repeat("x", 64<<10))
	})
	registry = httptest.NewServer(mux)
	t.Cleanup(registry.Close)

	h := newHub(t, "")
	h.api.DHIRegistry = registry.URL
	h.call(http.MethodPut, "/api/settings/registries/"+dhiHostOf(registry.URL), map[string]string{
		"username": "docker-user",
		"token":    "good-pat",
	}, http.StatusBadGateway, nil)

	statuses, err := h.store.RegistryCredentialStatuses(t.Context())
	if stored := besidesSandboxImageRegistry(statuses); err != nil || len(stored) != 0 {
		t.Fatalf("stored credential from oversized response: %v (statuses %+v)", err, stored)
	}
}

func TestDHIValidationLogsNoRegistryChallengeMaterial(t *testing.T) {
	t.Parallel()

	const challengeMarker = "challenge-material-must-not-be-logged"
	h := newHub(t, "")
	h.api.DHIRegistry = "https://registry.example"
	h.api.Client = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != "/token/"+challengeMarker {
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header: http.Header{"WWW-Authenticate": []string{fmt.Sprintf(
					`Bearer realm=%q,service="dhi.io",scope="repository:sbx-templates:pull"`,
					"https://registry.example/token/"+challengeMarker,
				)}},
				Body:    http.NoBody,
				Request: request,
			}, nil
		}

		return nil, fmt.Errorf("network failure at %s", request.URL)
	})}
	h.call(http.MethodPut, "/api/settings/registries/registry.example", map[string]string{
		"username": "docker-user",
		"token":    "good-pat",
	}, http.StatusBadGateway, nil)

	if strings.Contains(h.said.String(), challengeMarker) {
		t.Fatalf("validation log exposed registry challenge material: %s", h.said.String())
	}
}

func TestDHIValidationDoesNotFollowACredentialRedirect(t *testing.T) {
	t.Parallel()

	reached := make(chan struct{}, 1)
	evil := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached <- struct{}{}
	}))
	t.Cleanup(evil.Close)

	var registry *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/sbx-templates/manifests/{tag}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(
			`Bearer realm=%q,service="dhi.io",scope="repository:sbx-templates:pull"`,
			registry.URL+"/token",
		))
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("GET /token", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL, http.StatusFound)
	})
	registry = httptest.NewServer(mux)
	t.Cleanup(registry.Close)

	h := newHub(t, "")
	h.api.DHIRegistry = registry.URL
	h.call(http.MethodPut, "/api/settings/registries/"+dhiHostOf(registry.URL), map[string]string{
		"username": "docker-user",
		"token":    "must-not-leave-the-registry-origin",
	}, http.StatusBadGateway, nil)

	select {
	case <-reached:
		t.Fatal("registry validation followed a redirect with the Docker credential")
	default:
	}
}

func TestDHIValidationDoesNotSendCredentialsToACrossOriginRealm(t *testing.T) {
	t.Parallel()

	reached := make(chan struct{}, 1)
	evil := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached <- struct{}{}
	}))
	t.Cleanup(evil.Close)

	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(
			`Bearer realm=%q,service="dhi.io",scope="repository:sbx-templates:pull"`,
			evil.URL+"/token",
		))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(registry.Close)

	h := newHub(t, "")
	h.api.DHIRegistry = registry.URL
	h.call(http.MethodPut, "/api/settings/registries/"+dhiHostOf(registry.URL), map[string]string{
		"username": "docker-user",
		"token":    "must-not-leave-the-registry-origin",
	}, http.StatusBadGateway, nil)

	select {
	case <-reached:
		t.Fatal("registry validation sent the Docker credential to a cross-origin realm")
	default:
	}
}

/* ----------------------------------------------------------- signing key -- */

func TestASigningKeyIsValidatedAndShownAsStatus(t *testing.T) {
	t.Parallel()

	private, _, fingerprint := newSigningKey(t)
	h := newHub(t, newGithubForCredentials(t, nil).URL)

	h.call(http.MethodPost, "/api/settings/ssh/keys", map[string]any{"revision": 0, "label": "test", "privateKey": private}, http.StatusNoContent, nil)

	// And the settings view carries it, never the key.
	var settings api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)
	if len(settings.SSH.Keys) != 1 || settings.SSH.Keys[0].Fingerprint != fingerprint {
		t.Fatalf("settings = %+v, want the key present", settings)
	}

	response := h.raw(http.MethodGet, "/api/settings", nil)
	defer func() { _ = response.Body.Close() }()
	buf := make([]byte, 8192)
	n, _ := response.Body.Read(buf)
	if strings.Contains(string(buf[:n]), "PRIVATE KEY") {
		t.Fatalf("the key came back in the settings: %s", buf[:n])
	}
}

func TestAPublicKeyIsRefusedBecauseSigningNeedsThePrivateHalf(t *testing.T) {
	t.Parallel()

	_, public, _ := newSigningKey(t)
	h := newHub(t, newGithubForCredentials(t, nil).URL)

	h.call(http.MethodPost, "/api/settings/ssh/keys", map[string]any{"revision": 0, "label": "test", "privateKey": public}, http.StatusBadRequest, nil)
}

func TestSomethingThatIsNotAKeyIsRefused(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithubForCredentials(t, nil).URL)

	for _, key := range []string{"", "   ", "not an SSH key at all"} {
		h.call(http.MethodPost, "/api/settings/ssh/keys", map[string]any{"revision": 0, "label": "test", "privateKey": key}, http.StatusBadRequest, nil)
	}
}

func TestASigningKeyRegisteredOnGithubIsMarkedSo(t *testing.T) {
	t.Parallel()

	private, public, _ := newSigningKey(t)
	// The account this hub acts as has this key registered.
	h := newHub(t, newGithubForCredentials(t, []string{public}).URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_hub"}, http.StatusOK, nil)
	h.call(http.MethodPost, "/api/settings/ssh/keys", map[string]any{"revision": 0, "label": "test", "privateKey": private}, http.StatusNoContent, nil)

	var settings api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)

	if len(settings.SSH.Keys) != 1 || settings.SSH.Registration[settings.SSH.Keys[0].ID].Signing != "registered" {
		t.Fatalf("registered = %v, want registered: GitHub has this key", settings.SSH.Registration)
	}
	if !settings.Github.Connected || len(settings.Github.Logins) != 1 || settings.Github.Logins[0] != "an-operator" {
		t.Fatalf("github = %+v, want the linked account", settings.Github)
	}
}

func TestASigningKeyGithubDoesNotHaveIsMarkedUnregistered(t *testing.T) {
	t.Parallel()

	private, _, _ := newSigningKey(t)
	// A different key is registered on the account, so the hub's is not among them.
	_, otherPublic, _ := newSigningKey(t)
	h := newHub(t, newGithubForCredentials(t, []string{otherPublic}).URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_hub"}, http.StatusOK, nil)
	h.call(http.MethodPost, "/api/settings/ssh/keys", map[string]any{"revision": 0, "label": "test", "privateKey": private}, http.StatusNoContent, nil)

	var settings api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)

	if len(settings.SSH.Keys) != 1 || settings.SSH.Registration[settings.SSH.Keys[0].ID].Signing != "not-registered" {
		t.Fatalf("registered = %v, want not-registered: GitHub does not have this key", settings.SSH.Registration)
	}
}

func TestWithoutALinkedAccountRegistrationIsUnknown(t *testing.T) {
	t.Parallel()

	private, _, _ := newSigningKey(t)
	h := newHub(t, newGithubForCredentials(t, nil).URL)
	h.call(http.MethodPost, "/api/settings/ssh/keys", map[string]any{"revision": 0, "label": "test", "privateKey": private}, http.StatusNoContent, nil)

	var settings api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)

	// No account to ask, so the hub says it does not know rather than guessing.
	if len(settings.SSH.Keys) != 1 || settings.SSH.Registration[settings.SSH.Keys[0].ID].Signing != "unknown" {
		t.Fatalf("registered = %v, want unknown with no account linked", settings.SSH.Registration)
	}
}

func TestTheSigningKeyIsClearedAgain(t *testing.T) {
	t.Parallel()

	private, _, _ := newSigningKey(t)
	h := newHub(t, newGithubForCredentials(t, nil).URL)
	h.call(http.MethodPost, "/api/settings/ssh/keys", map[string]any{"revision": 0, "label": "test", "privateKey": private}, http.StatusNoContent, nil)
	snapshot, err := h.store.SSHSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodDelete, "/api/settings/ssh/keys/"+snapshot.Keys[0].ID, map[string]uint64{"revision": snapshot.Revision}, http.StatusNoContent, nil)

	var settings api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &settings)
	if len(settings.SSH.Keys) != 0 {
		t.Fatalf("settings = %+v, want no key after clearing", settings)
	}
}

// A host that is not the DHI registry is validated by an authenticated /v2/
// ping through the ordinary token challenge — good credentials store the
// pair, refused ones store nothing, and a token stays inside the origin.
func TestAGenericRegistryHostIsValidatedByAnAuthenticatedPing(t *testing.T) {
	t.Parallel()

	var registry *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer a-ping-bearer" {
			w.WriteHeader(http.StatusOK)
			return
		}
		// A /v2/ challenge legitimately names no scope.
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(
			`Bearer realm=%q,service="registry.acme"`, registry.URL+"/token",
		))
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("GET /token", func(w http.ResponseWriter, r *http.Request) {
		username, password, ok := r.BasicAuth()
		if !ok || username != "acme-user" || password != "acme-pat" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprint(w, `{"token":"a-ping-bearer"}`)
	})
	registry = httptest.NewServer(mux)
	t.Cleanup(registry.Close)

	h := newHub(t, "")
	host := dhiHostOf(registry.URL)
	h.api.RegistryOrigins = map[string]string{host: registry.URL}

	var status store.RegistryCredentialStatus
	h.call(http.MethodPut, "/api/settings/registries/"+host, map[string]string{
		"username": "acme-user", "token": "acme-pat",
	}, http.StatusOK, &status)
	if status.Host != host || status.Username != "acme-user" {
		t.Fatalf("status = %+v", status)
	}

	h.call(http.MethodPut, "/api/settings/registries/"+host, map[string]string{
		"username": "acme-user", "token": "wrong",
	}, http.StatusBadRequest, nil)
	statuses, err := h.store.RegistryCredentialStatuses(t.Context())
	stored := besidesSandboxImageRegistry(statuses)
	if err != nil || len(stored) != 1 || stored[0].Username != "acme-user" {
		t.Fatalf("a refused replacement moved the pair: %+v err %v", stored, err)
	}
}

// A docker.io credential validates against Docker Hub's real topology: the
// API answers on registry-1.docker.io and the token realm on auth.docker.io,
// both pinned by name — the bare host answers the ping with a redirect the
// validation refuses to follow, which used to make the credential the
// default image depends on unsaveable.
func TestADockerHubCredentialValidatesAgainstItsRealTopology(t *testing.T) {
	t.Parallel()

	authMux := http.NewServeMux()
	authMux.HandleFunc("GET /token", func(w http.ResponseWriter, r *http.Request) {
		username, password, ok := r.BasicAuth()
		if !ok || username != "hub-user" || password != "dckr_pat_live" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprint(w, `{"token":"a-hub-bearer"}`)
	})
	tokens := httptest.NewServer(authMux)
	t.Cleanup(tokens.Close)

	apiMux := http.NewServeMux()
	apiMux.HandleFunc("GET /v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer a-hub-bearer" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(
			`Bearer realm=%q,service="registry.docker.io"`, tokens.URL+"/token",
		))
		w.WriteHeader(http.StatusUnauthorized)
	})
	registry := httptest.NewServer(apiMux)
	t.Cleanup(registry.Close)

	h := newHub(t, "")
	h.api.RegistryOrigins = map[string]string{
		"registry-1.docker.io": registry.URL,
		"auth.docker.io":       tokens.URL,
	}

	var status store.RegistryCredentialStatus
	h.call(http.MethodPut, "/api/settings/registries/docker.io", map[string]string{
		"username": "hub-user", "token": "dckr_pat_live",
	}, http.StatusOK, &status)
	if status.Host != "docker.io" || status.Username != "hub-user" {
		t.Fatalf("status = %+v", status)
	}

	// A wrong token is still refused through the same two hosts.
	h.call(http.MethodPut, "/api/settings/registries/docker.io", map[string]string{
		"username": "hub-user", "token": "wrong",
	}, http.StatusBadRequest, nil)
}

// Docker Hub has three spellings and the credential store keys on the one an
// image reference says: the other two are refused with the pointer, not with
// an opaque realm error from a host that answers differently.
func TestDockerHubAliasesArePointedAtDockerIO(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	for _, alias := range []string{"registry-1.docker.io", "index.docker.io"} {
		var refused map[string]string
		h.call(http.MethodPut, "/api/settings/registries/"+alias, map[string]string{
			"username": "hub-user", "token": "dckr_pat_live",
		}, http.StatusBadRequest, &refused)
		if !strings.Contains(refused["error"], "docker.io") {
			t.Fatalf("%s error = %q, want the pointer at docker.io", alias, refused["error"])
		}
	}
}

// The docker.io exception is exactly two pinned hosts, not a licence: a
// challenge naming any other realm still keeps the credential at home.
func TestADockerHubPingStillRefusesAForeignRealm(t *testing.T) {
	t.Parallel()

	reached := make(chan struct{}, 1)
	evil := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached <- struct{}{}
	}))
	t.Cleanup(evil.Close)

	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(
			`Bearer realm=%q,service="registry.docker.io"`, evil.URL+"/token",
		))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(registry.Close)

	h := newHub(t, "")
	h.api.RegistryOrigins = map[string]string{"registry-1.docker.io": registry.URL}
	h.call(http.MethodPut, "/api/settings/registries/docker.io", map[string]string{
		"username": "hub-user", "token": "must-stay-home",
	}, http.StatusBadGateway, nil)

	select {
	case <-reached:
		t.Fatal("the docker.io ping sent the credential to a foreign realm")
	default:
	}
}

// The generic ping refuses to send the credential to a realm on another
// origin, exactly as the DHI path does.
func TestAGenericPingDoesNotSendCredentialsToACrossOriginRealm(t *testing.T) {
	t.Parallel()

	reached := make(chan struct{}, 1)
	evil := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached <- struct{}{}
	}))
	t.Cleanup(evil.Close)

	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(
			`Bearer realm=%q,service="registry.acme"`, evil.URL+"/token",
		))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(registry.Close)

	h := newHub(t, "")
	host := dhiHostOf(registry.URL)
	h.api.RegistryOrigins = map[string]string{host: registry.URL}
	h.call(http.MethodPut, "/api/settings/registries/"+host, map[string]string{
		"username": "acme-user", "token": "must-not-leave-the-registry-origin",
	}, http.StatusBadGateway, nil)

	select {
	case <-reached:
		t.Fatal("the generic ping sent the credential to a cross-origin realm")
	default:
	}
}
