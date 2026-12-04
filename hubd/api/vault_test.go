package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
	"go.yaml.in/yaml/v4"
)

// These integration tests exercise the operator and tunnel-identity HTTP surfaces
// against real SQLite. A daemon/VM e2e is not needed to prove hub approval,
// issuance and persistence: the node file response and Google are the boundaries.
const (
	vaultClientSecret = "vault-client-secret-fixture"
	vaultRefreshToken = "vault-refresh-fixture"
	vaultSourceToken  = "vault-source-access-fixture"
	vaultDerivedToken = "vault-derived-access-fixture"
	vaultStaticToken  = "vault-static-registry-fixture"
)

func vaultAPISelection() vault.Selection {
	return vault.Selection{
		Enabled: true,
		Profiles: []vault.ProfileSelection{{
			Name: "dev",
			Profile: vault.Profile{
				GCP: vault.GCPIdentity{
					ServiceAccount: "developer@sample-project.iam.gserviceaccount.com", DefaultProject: "sample-project",
				},
				Network: vault.Network{Allow: []string{"storage.googleapis.com", "iam.googleapis.com"}},
			},
		}},
		Registries: []vault.Registry{{
			Host: "us-docker.pkg.dev",
			GCP:  vault.GCPIdentity{ServiceAccount: "builder@sample-project.iam.gserviceaccount.com"},
		}},
	}
}

func vaultAPIConfig(t *testing.T, selection vault.Selection) []byte {
	t.Helper()
	config := struct {
		Integrations vault.Config `yaml:"integrations"`
		Secrets      struct {
			Allow map[string][]string `yaml:"allow,omitempty"`
		} `yaml:"secrets,omitempty"`
	}{Integrations: vault.Config{Profiles: make(map[string]vault.Profile), Registries: selection.Registries}}
	for _, profile := range selection.Profiles {
		config.Integrations.Profiles[profile.Name] = profile.Profile
	}
	for _, secret := range selection.Secrets {
		config.Integrations.Secrets = append(config.Integrations.Secrets, vault.Secret{Name: secret.Name, GCP: secret.GCP})
		if config.Secrets.Allow == nil {
			config.Secrets.Allow = make(map[string][]string)
		}
		config.Secrets.Allow[secret.Name] = []string{"europe-npm.pkg.dev:443"}
	}
	raw, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func vaultAPINode(t *testing.T, h *hub, selection vault.Selection) (string, func(vault.Selection)) {
	t.Helper()
	var file atomic.Pointer[protocol.SandboxFile]
	set := func(selection vault.Selection) {
		file.Store(&protocol.SandboxFile{Present: true, Bytes: vaultAPIConfig(t, selection)})
	}
	set(selection)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /topics/{topicId}/sandbox-file", func(w http.ResponseWriter, _ *http.Request) {
		write(t, w, file.Load())
	})
	mux.HandleFunc("POST /topic-lifecycle", func(w http.ResponseWriter, r *http.Request) {
		var command protocol.LifecycleCommand
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		write(t, w, protocol.LifecycleCommandAccepted{TopicID: command.TopicID, OperationID: command.OperationID})
	})
	node := h.online("owner", mux)
	return node.record.ID, set
}

func vaultAPIRequest(t *testing.T, method, endpoint string, body []byte, bearer string) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatal("construct vault request")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", appOrigin)
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	return request
}

// Never print response bodies: a failing credential-redaction assertion must not
// itself disclose the credential it caught.
func vaultAPIBody(t *testing.T, response *http.Response, want int) []byte {
	t.Helper()
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Error("close vault response")
		}
	}()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal("read vault response")
	}
	vaultNoSourceCredentials(t, string(body))
	if response.StatusCode != want {
		t.Fatalf("vault HTTP status = %d, want %d", response.StatusCode, want)
	}
	return body
}

func vaultAPIDo(t *testing.T, client *http.Client, request *http.Request, want int) []byte {
	t.Helper()
	response, err := client.Do(request)
	if err != nil {
		t.Fatal("send vault request")
	}
	return vaultAPIBody(t, response, want)
}

type vaultAPIResult struct {
	status int
	body   []byte
	err    error
}

// Read and close in the goroutine, including when the test exits on a failed
// synchronization precondition. The request context bounds the HTTP operation.
func vaultAPIAsync(client *http.Client, request *http.Request) <-chan vaultAPIResult {
	finished := make(chan vaultAPIResult, 1)
	go func() {
		response, err := client.Do(request)
		if err != nil {
			finished <- vaultAPIResult{err: err}
			return
		}
		body, readErr := io.ReadAll(response.Body)
		closeErr := response.Body.Close()
		finished <- vaultAPIResult{status: response.StatusCode, body: body, err: errors.Join(readErr, closeErr)}
	}()
	return finished
}

func vaultAPIAwait(t *testing.T, ctx context.Context, finished <-chan vaultAPIResult, want int) []byte {
	t.Helper()
	select {
	case got := <-finished:
		if got.err != nil {
			t.Fatal("asynchronous vault request failed")
		}
		vaultNoSourceCredentials(t, string(got.body))
		if got.status != want {
			t.Fatalf("asynchronous vault HTTP status = %d, want %d", got.status, want)
		}
		return got.body
	case <-ctx.Done():
		t.Fatal("asynchronous vault request did not finish")
		return nil
	}
}

func vaultNoDeliveredCredential(t *testing.T, body []byte) {
	t.Helper()
	vaultNoSourceCredentials(t, string(body))
	if strings.Contains(string(body), vaultDerivedToken) || strings.Contains(string(body), vaultStaticToken) {
		t.Fatal("denied issuance delivered a credential")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal("decode denied issuance response")
	}
	for _, field := range []string{"token", "accessToken", "access_token", "refresh_token", "clientSecret"} {
		if _, present := fields[field]; present {
			t.Fatal("denied issuance returned a credential field")
		}
	}
}

func vaultNoSourceCredentials(t *testing.T, text string) {
	t.Helper()
	for _, credential := range []string{vaultClientSecret, vaultRefreshToken, vaultSourceToken} {
		if strings.Contains(text, credential) {
			t.Error("source credential appeared outside the Google boundary")
		}
	}
}

func vaultAPIStatus(t *testing.T, h *hub, topic string) vault.Status {
	t.Helper()
	body := vaultAPIBody(t, h.raw(http.MethodGet, "/api/topics/"+topic+"/vault", nil), http.StatusOK)
	var status vault.Status
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatal("decode vault status")
	}
	if strings.Contains(string(body), vaultDerivedToken) || strings.Contains(string(body), vaultStaticToken) {
		t.Fatal("operator status returned a credential")
	}
	return status
}

func vaultAPIReplace(t *testing.T, h *hub, topic string, revision int64, selection vault.Selection, want int) vault.Status {
	t.Helper()
	body := vaultAPIBody(t, h.raw(http.MethodPut, "/api/topics/"+topic+"/vault", struct {
		Revision  int64           `json:"revision"`
		Selection vault.Selection `json:"selection"`
	}{revision, selection}), want)
	var status vault.Status
	if want == http.StatusOK {
		if err := json.Unmarshal(body, &status); err != nil {
			t.Fatal("decode replaced vault status")
		}
	}
	return status
}

func vaultAPIGrant(t *testing.T, status vault.Status, kind string) vault.Grant {
	t.Helper()
	for _, grant := range status.Grants {
		if grant.Kind == kind && !grant.Retired {
			return grant
		}
	}
	t.Fatalf("missing current %s grant", kind)
	return vault.Grant{}
}

func vaultAPITopic(t *testing.T, h *hub, node, topic string) {
	t.Helper()
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: topic, NodeID: node, Name: topic, ProjectID: h.projectID(t, "owner/vault"),
	}); err != nil {
		t.Fatalf("create fixture topic: %v", err)
	}
}

func vaultAPIMintRequest(t *testing.T, server *httptest.Server, topic, grant string, epoch uint64) *http.Request {
	t.Helper()
	return vaultAPIRequest(t, http.MethodPost, server.URL+"/vault-token", mustJSON(t, struct {
		TopicID     string `json:"topicId"`
		GrantID     string `json:"grantId"`
		AccessEpoch uint64 `json:"accessEpoch"`
	}{topic, grant, epoch}), "")
}

type vaultGoogleBoundary struct {
	account  string
	lifetime string
	expiry   time.Time
	mints    atomic.Int32
	fail     atomic.Bool
	entered  chan struct{}
	release  chan struct{}
}

// Use an independent Google HTTP boundary: build issuance must request 3600s,
// and its response must carry that actual expiry rather than the agent lifetime.
func withVaultGoogle(t *testing.T, h *hub, boundary *vaultGoogleBoundary) {
	t.Helper()
	configured, err := h.store.ConfigureGoogle(t.Context(), "vault-client-fixture", vaultClientSecret)
	if err != nil {
		t.Fatal("configure source credentials")
	}
	connected, err := h.store.AuthorizeGoogle(t.Context(), configured.Revision, "operator-subject", "operator@example.test", vaultRefreshToken)
	if err != nil || !connected.Connected {
		t.Fatal("authorize source credentials")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			if err := r.ParseForm(); err != nil {
				t.Error("decode Google refresh request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.Method != http.MethodPost || r.PostForm.Get("grant_type") != "refresh_token" ||
				r.PostForm.Get("client_id") != "vault-client-fixture" ||
				r.PostForm.Get("client_secret") != vaultClientSecret || r.PostForm.Get("refresh_token") != vaultRefreshToken {
				t.Error("Google refresh did not use the stored source authorization")
			}
			if err := json.NewEncoder(w).Encode(gcp.OAuthGrant{AccessToken: vaultSourceToken, ExpiresIn: 3600, TokenType: "Bearer"}); err != nil {
				t.Error("write Google refresh response")
			}
		default:
			boundary.mints.Add(1)
			if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/-/serviceAccounts/"+boundary.account+":generateAccessToken" ||
				r.Header.Get("Authorization") != "Bearer "+vaultSourceToken {
				t.Error("Google impersonation did not use the pinned account and source authorization")
			}
			var asked struct {
				Scope    []string `json:"scope"`
				Lifetime string   `json:"lifetime"`
			}
			if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
				t.Error("decode Google impersonation request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if asked.Lifetime != boundary.lifetime || !slices.Equal(asked.Scope, []string{gcp.CloudScope}) {
				t.Errorf("impersonation lifetime = %q, want %q; scope matches = %v", asked.Lifetime, boundary.lifetime, slices.Equal(asked.Scope, []string{gcp.CloudScope}))
			}
			if boundary.entered != nil {
				select {
				case boundary.entered <- struct{}{}:
				case <-r.Context().Done():
					return
				}
				select {
				case <-boundary.release:
				case <-r.Context().Done():
					return
				}
			}
			if boundary.fail.Load() {
				w.WriteHeader(http.StatusForbidden)
				if err := json.NewEncoder(w).Encode(map[string]string{"error": vaultSourceToken}); err != nil {
					t.Error("write Google failure response")
				}
				return
			}
			if err := json.NewEncoder(w).Encode(gcp.Token{AccessToken: vaultDerivedToken, ExpiresAt: boundary.expiry}); err != nil {
				t.Error("write Google impersonation response")
			}
		}
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal("parse Google boundary URL")
	}
	h.api.GoogleHTTP = &http.Client{Transport: googleAPITransport{endpoint: endpoint, base: server.Client().Transport}}
	t.Cleanup(func() { vaultNoSourceCredentials(t, h.said.String()) })
}

func TestTopicVaultOperatorAuthenticationAndCompleteSnapshots(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node, _ := vaultAPINode(t, h, vaultAPISelection())
	vaultAPITopic(t, h, node, "top_vault")
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		body := []byte(`{"revision":0,"selection":{"enabled":true}}`)
		vaultAPIDo(t, h.client, vaultAPIRequest(t, method, h.url+"/api/topics/top_vault/vault", body, ""), http.StatusUnauthorized)
		vaultAPIBody(t, h.raw(method, "/api/topics/top_missing/vault", json.RawMessage(body)), http.StatusNotFound)
	}
	initial := vaultAPIStatus(t, h, "top_vault")
	if initial.Revision != 0 || initial.AccessEpoch != 0 || initial.Enabled || initial.Archived || initial.NetworkPending || initial.Grants == nil || len(initial.Grants) != 0 {
		t.Fatal("unapproved sandbox did not return explicit empty revision-zero status")
	}
	selection := vaultAPISelection()
	status := vaultAPIReplace(t, h, "top_vault", 0, selection, http.StatusOK)
	agent := vaultAPIGrant(t, status, vault.AgentGrant)
	build := vaultAPIGrant(t, status, vault.BuildGrant)
	if status.Revision != 1 || !status.Enabled || !status.NetworkPending || len(status.Grants) != 2 || agent.ID == "" || build.ID == "" || agent.ID == build.ID ||
		agent.GCP.ServiceAccount != selection.Profiles[0].Profile.GCP.ServiceAccount || agent.GCP.DefaultProject != "sample-project" ||
		!slices.Equal(agent.Network.Allow, []string{"iam.googleapis.com", "storage.googleapis.com"}) || build.Host != "us-docker.pkg.dev" {
		t.Fatal("approval did not return the complete pinned runtime snapshots")
	}
	selection.Profiles[0].Profile.GCP.ServiceAccount = "changed@sample-project.iam.gserviceaccount.com"
	if got := vaultAPIStatus(t, h, "top_vault"); !reflect.DeepEqual(got, status) {
		t.Fatal("source selection mutation changed saved approval")
	}
	vaultAPIReplace(t, h, "top_vault", 0, vault.Selection{}, http.StatusConflict)
	invalid := vaultAPISelection()
	invalid.Profiles[0].Profile.GCP.ServiceAccount = "human@example.test"
	vaultAPIReplace(t, h, "top_vault", status.Revision, invalid, http.StatusBadRequest)
	if got := vaultAPIStatus(t, h, "top_vault"); !reflect.DeepEqual(got, status) {
		t.Fatal("rejected edit changed approval")
	}
	selection = vaultAPISelection()
	selection.Profiles[0].Profile.GCP.Create = true
	selection.Profiles[0].Profile.Terraform.Output = "provisioning-only.tf"
	status = vaultAPIReplace(t, h, "top_vault", status.Revision, selection, http.StatusOK)
	if status.Revision != 2 || !reflect.DeepEqual(vaultAPIGrant(t, status, vault.AgentGrant), agent) {
		t.Fatal("equivalent snapshot did not advance revision while retaining runtime identity")
	}
	selection.Enabled = false
	status = vaultAPIReplace(t, h, "top_vault", status.Revision, selection, http.StatusOK)
	if status.Enabled || len(status.Grants) != 2 || vaultAPIGrant(t, status, vault.AgentGrant).ID != agent.ID {
		t.Fatal("master switch lost pinned selections")
	}
	status = vaultAPIReplace(t, h, "top_vault", status.Revision, vault.Selection{}, http.StatusOK)
	if status.Revision != 4 || status.Enabled || len(status.Grants) != 0 {
		t.Fatal("empty complete replacement retained an unissued approval")
	}
}

func TestTopicVaultCreationApprovalsAndReplay(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node, _ := vaultAPINode(t, h, vaultAPISelection())
	// Assert at the SQL boundary that preparation never exists before approvals.
	db := h.database.Raw(t)
	if _, err := db.ExecContext(t.Context(), `CREATE TRIGGER require_vault_before_operation BEFORE INSERT ON topic_operations BEGIN
		SELECT CASE WHEN (SELECT COUNT(*) FROM topic_vault WHERE topic_id = NEW.topic_id AND enabled = 1 AND revision = 1) <> 1
		OR (SELECT COUNT(*) FROM topic_vault_grants WHERE topic_id = NEW.topic_id AND retired = 0) <> 2
		THEN RAISE(ABORT, 'operation preceded approvals') END;
	END`); err != nil {
		t.Fatal(err)
	}
	request := api.CreateTopicRequest{
		RequestID: "req_vault", NodeID: node, Name: "cloud work", ProjectID: h.projectID(t, "acme/widgets"),
		Dir: "/work/widgets", Vault: vaultAPISelection(),
	}
	undeclared := request
	undeclared.Vault = vaultAPISelection()
	undeclared.Vault.Profiles[0].Name = "undeclared"
	if body := vaultAPIBody(t, h.raw(http.MethodPost, "/api/topics", undeclared), http.StatusBadRequest); !strings.Contains(string(body), "undeclared") {
		t.Fatalf("expected the refused profile name, got %s", body)
	}
	if _, found, err := h.store.TopicByCreateRequest(t.Context(), request.RequestID); found || err != nil {
		t.Fatalf("rejected creation was recorded: found=%t, err=%v", found, err)
	}
	var first protocol.TopicCreateAccepted
	if err := json.Unmarshal(vaultAPIBody(t, h.raw(http.MethodPost, "/api/topics", request), http.StatusAccepted), &first); err != nil {
		t.Fatal("decode created topic")
	}
	if first.Topic.ID == "" || first.Lifecycle.Operation == nil || first.Lifecycle.Operation.ID == "" {
		t.Fatal("creation did not return a topic and initial operation")
	}
	status := vaultAPIStatus(t, h, first.Topic.ID)
	if status.Revision != 1 || !status.Enabled || len(status.Grants) != 2 {
		t.Fatal("creation omitted initial approvals")
	}
	h.fleet.Disconnect(node)
	// Normalized runtime equivalence is an exact replay, including after edits.
	request.Vault.Profiles[0].Profile.Network.Allow = []string{"IAM.GOOGLEAPIS.COM", "storage.googleapis.com", "iam.googleapis.com"}
	request.Vault.Profiles[0].Profile.GCP.Create = true
	for _, withdraw := range []bool{false, true} {
		if withdraw {
			status = vaultAPIReplace(t, h, first.Topic.ID, status.Revision, vault.Selection{}, http.StatusOK)
		}
		var replay protocol.TopicCreateAccepted
		if err := json.Unmarshal(vaultAPIBody(t, h.raw(http.MethodPost, "/api/topics", request), http.StatusAccepted), &replay); err != nil {
			t.Fatal("decode creation replay")
		}
		if replay.Topic.ID != first.Topic.ID || replay.Lifecycle.Operation == nil || replay.Lifecycle.Operation.ID != first.Lifecycle.Operation.ID ||
			!reflect.DeepEqual(vaultAPIStatus(t, h, first.Topic.ID), status) {
			t.Fatal("creation replay duplicated preparation or restored edited approvals")
		}
	}
	request.Vault.Profiles[0].Profile.GCP.DefaultProject = "another-project"
	vaultAPIBody(t, h.raw(http.MethodPost, "/api/topics", request), http.StatusConflict)
	topics, err := h.store.Topics(t.Context())
	if err != nil || len(topics) != 1 {
		t.Fatal("replayed or conflicting creation added a topic")
	}
	var operations int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM topic_operations").Scan(&operations); err != nil || operations != 1 {
		t.Fatalf("replayed creation changed the stored preparation: count=%d, err=%v", operations, err)
	}
	if got := vaultAPIStatus(t, h, first.Topic.ID); !reflect.DeepEqual(got, status) {
		t.Fatal("conflicting creation changed approvals")
	}
}

func TestTopicVaultCreationReplayCannotRecoverADeletedTopic(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		replacement bool
	}{
		{name: "missing"},
		{name: "replaced", replacement: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHub(t, "")
			node := h.enroll("offline")
			original := store.Topic{
				ID: "original", NodeID: node.ID, CreateRequestID: "req_vault_replay", Name: "cloud work",
				NameSource: store.NameUser, ProjectID: h.projectID(t, "acme/widgets"), Dir: "/work/widgets", ImageTag: fixtureCurrentImage, Vault: vaultAPISelection(),
			}
			ctx := t.Context()
			if _, err := h.store.CreateTopicLifecycle(ctx, original, "prepare-original", store.ExecutionProfile{}); err != nil {
				t.Fatal(err)
			}
			replacement := original
			replacement.ID = "replacement"

			// The handler reads its clock after classifying the request as a
			// retry, immediately before calling CreateTopicLifecycle.
			now := h.api.Now
			var race sync.Once
			h.api.Now = func() time.Time {
				race.Do(func() {
					if deleted, err := h.store.ForgetTopic(ctx, original.ID, node.ID); err != nil || !deleted {
						t.Errorf("delete committed topic: deleted=%t, err=%v", deleted, err)
					}
					if tc.replacement {
						if _, err := h.store.CreateTopicLifecycle(ctx, replacement, "prepare-replacement", store.ExecutionProfile{}); err != nil {
							t.Errorf("create replacement topic: %v", err)
						}
					}
				})
				return now()
			}

			var problem auth.Problem
			h.call(http.MethodPost, "/api/topics", api.CreateTopicRequest{
				RequestID: original.CreateRequestID, NodeID: node.ID, Name: original.Name, ProjectID: original.ProjectID,
				Dir: original.Dir, Vault: original.Vault,
			}, http.StatusConflict, &problem)
			if !strings.Contains(problem.Error, store.ErrCreateRequestConflict.Error()) {
				t.Fatalf("expected create request conflict, got %q", problem.Error)
			}
			committed, found, err := h.store.TopicByCreateRequest(ctx, original.CreateRequestID)
			if err != nil || found != tc.replacement || found && committed.ID != replacement.ID {
				t.Fatalf("unexpected topic after retry: id=%q, found=%t, err=%v", committed.ID, found, err)
			}
		})
	}
}

func TestTopicVaultCreationFailureIsAtomic(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"invalid", "second-grant", "operation"} {
		t.Run(failure, func(t *testing.T) {
			h := newHub(t, "")
			node, _ := vaultAPINode(t, h, vaultAPISelection())
			request := api.CreateTopicRequest{
				RequestID: "req_rejected", NodeID: node, Name: "rejected",
				ProjectID: h.projectID(t, "acme/widgets"), Dir: "/work/widgets", Vault: vaultAPISelection(),
			}
			db := h.database.Raw(t)
			want := http.StatusBadRequest
			var err error
			switch failure {
			case "invalid":
				request.Vault.Profiles[0].Profile.GCP.ServiceAccount = "human@example.test"
			case "second-grant":
				want = http.StatusInternalServerError
				_, err = db.ExecContext(t.Context(), `CREATE TRIGGER reject_build_grant BEFORE INSERT ON topic_vault_grants
					WHEN NEW.kind = 'build' BEGIN SELECT RAISE(ABORT, 'approval write failed'); END`)
			case "operation":
				want = http.StatusInternalServerError
				_, err = db.ExecContext(t.Context(), `CREATE TRIGGER reject_operation BEFORE INSERT ON topic_operations
					BEGIN SELECT RAISE(ABORT, 'operation write failed'); END`)
			}
			if err != nil {
				t.Fatal(err)
			}
			vaultAPIBody(t, h.raw(http.MethodPost, "/api/topics", request), want)
			for _, table := range []string{"topics", "topic_vault", "topic_vault_grants", "topic_lifecycles", "topic_operations"} {
				var count int
				if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count != 0 {
					t.Fatalf("rejected creation retained rows in %s: count %d, err %v", table, count, err)
				}
			}
		})
	}
}

func TestTopicVaultCreateRequiresCheckoutOnlyForGrants(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	request := api.CreateTopicRequest{
		RequestID: "req_away", NodeID: h.enroll("away").ID, ProjectID: h.projectID(t, "acme/widgets"), Dir: "/work/widgets", Vault: vaultAPISelection(),
	}
	var problem auth.Problem
	h.call(http.MethodPost, "/api/topics", request, http.StatusConflict, &problem)
	if !strings.Contains(problem.Error, "not connected") || !strings.Contains(problem.Error, "Probe the project with cloning enabled") {
		t.Fatalf("create refusal does not explain how to get the configuration: %+v", problem)
	}
	if _, exists, err := h.store.TopicByCreateRequest(t.Context(), request.RequestID); exists || err != nil {
		t.Fatalf("offline creation with grants was stored: exists=%t, err=%v", exists, err)
	}
	request.Vault = vault.Selection{Enabled: true}
	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", request, http.StatusAccepted, &accepted)
	if status := vaultAPIStatus(t, h, accepted.Topic.ID); !status.Enabled || len(status.Grants) != 0 {
		t.Fatalf("enabled-only create did not record an empty selection: %+v", status)
	}
}

func TestTopicVaultReplaceChecksNewIdentityNotCarriedForward(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	selection := vaultAPISelection()
	node, setConfig := vaultAPINode(t, h, selection)
	const topic = "top_vault"
	vaultAPITopic(t, h, node, topic)
	initial := vaultAPIReplace(t, h, topic, 0, selection, http.StatusOK)
	agent := vaultAPIGrant(t, initial, vault.AgentGrant)
	if err := h.store.RecordVaultIssuedExpiry(t.Context(), topic, agent.ID, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	declared := vaultAPISelection()
	declared.Profiles[0].Name = "new-profile"
	setConfig(declared) // The original profile no longer appears in the checkout.
	selection.Profiles[0].Profile.GCP.Create = true
	selection.Profiles[0].Profile.Network.Allow = []string{"IAM.GOOGLEAPIS.COM", "storage.googleapis.com", "iam.googleapis.com"}
	selection.Profiles = append(selection.Profiles, declared.Profiles[0])
	current := vaultAPIReplace(t, h, topic, initial.Revision, selection, http.StatusOK)
	if got := vaultAPIGrant(t, current, vault.AgentGrant); got.ID != agent.ID {
		t.Fatalf("carried-forward grant got a different ID: %+v", got)
	}

	// Reusing a name without the same effective identity requires validation.
	selection.Profiles[0].Profile.GCP.DefaultProject = "other-project"
	vaultAPIReplace(t, h, topic, current.Revision, selection, http.StatusBadRequest)
	selection.Profiles[0].Profile.GCP.DefaultProject = "sample-project"
	if got := vaultAPIStatus(t, h, topic); !reflect.DeepEqual(got, current) {
		t.Fatal("rejected replacement changed the approved snapshot")
	}

	retired := vaultAPIReplace(t, h, topic, current.Revision, declared, http.StatusOK)
	if !slices.ContainsFunc(retired.Grants, func(grant vault.Grant) bool { return grant.ID == agent.ID && grant.Retired }) {
		t.Fatal("test needs retired issuance evidence to exercise re-addition")
	}
	vaultAPIReplace(t, h, topic, retired.Revision, selection, http.StatusBadRequest)
	if got := vaultAPIStatus(t, h, topic); !reflect.DeepEqual(got, retired) {
		t.Fatal("rejected re-addition changed the approved snapshot")
	}
	h.fleet.Disconnect(node)
	declared.Enabled = false
	offline := vaultAPIReplace(t, h, topic, retired.Revision, declared, http.StatusOK)
	vaultAPIReplace(t, h, topic, offline.Revision, selection, http.StatusBadGateway)
	if got := vaultAPIStatus(t, h, topic); got.Enabled || !reflect.DeepEqual(got, offline) {
		t.Fatal("offline edit added grants or changed the approved snapshot")
	}
}

func TestTopicVaultReplaceAcceptsProbeIntegrations(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	const project, topic, dir = "owner/vault", "top_vault", "/work/vault"
	projectID := h.projectID(t, project)
	checkout := vaultAPISelection()
	checkout.Registries = nil
	checkout.Secrets = []vault.SecretSelection{{Name: "NPM_TOKEN", GCP: vault.GCPIdentity{
		ServiceAccount: "minter@sample-project.iam.gserviceaccount.com",
	}}}
	file := vaultAPIConfig(t, checkout)
	hubLayer := vaultAPISelection()
	hubLayer.Profiles = nil
	if _, err := h.store.PutProjectConfig(t.Context(), projectID, store.ProjectConfig{YAML: string(vaultAPIConfig(t, hubLayer))}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /topics/{topicId}/sandbox-file", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("dir") != dir || requestedProject(r).Namespace != project {
			t.Errorf("wrong project checkout: %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		write(t, w, protocol.SandboxFile{Present: true, Bytes: file})
	})
	mux.HandleFunc("POST /sandbox-probes", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Stamp *protocol.EffectiveSandboxConfig `json:"effectiveSandboxConfig"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if request.Stamp == nil {
			write(t, w, map[string]string{"dir": dir})
			return
		}
		cfg, err := sandbox.Decode(request.Stamp.YAML) // The node's stamped-probe decoder.
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		write(t, w, struct {
			Integrations  vault.Config `json:"integrations"`
			RegistryHosts []string     `json:"registryHosts"`
		}{cfg.Integrations, []string{"us-docker.pkg.dev", "undeclared.example.com"}})
	})
	node := h.online("owner", mux)
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: topic, NodeID: node.record.ID, Name: topic, ProjectID: projectID, Dir: dir,
	}); err != nil {
		t.Fatal(err)
	}
	var probe struct {
		Integrations  vault.Config `json:"integrations"`
		RegistryHosts []string     `json:"registryHosts"`
	}
	h.call(http.MethodPost, "/api/nodes/"+node.record.ID+"/sandbox-probes", map[string]int64{"projectId": projectID}, http.StatusOK, &probe)
	cfg := probe.Integrations
	if len(cfg.Profiles) != 1 || len(cfg.Registries) != 1 || len(cfg.Secrets) != 1 || len(cfg.Secrets[0].Hosts) != 0 {
		t.Fatalf("probe did not compose both layers with probe-shaped secrets: %+v", cfg)
	}
	selection := vault.Selection{
		Enabled: true, Registries: cfg.Registries,
		Profiles: []vault.ProfileSelection{{Name: "dev", Profile: cfg.Profiles["dev"]}},
		Secrets:  []vault.SecretSelection{{Name: cfg.Secrets[0].Name, GCP: cfg.Secrets[0].GCP, Hosts: cfg.Secrets[0].Hosts}},
	}
	// A detected host alone would not declare another registry integration.
	undeclared := selection
	undeclared.Registries = []vault.Registry{{Host: "undeclared.example.com", GCP: cfg.Registries[0].GCP}}
	if !slices.Contains(probe.RegistryHosts, undeclared.Registries[0].Host) {
		t.Fatal("the undeclared registry must appear in the probe's detected hosts")
	}
	vaultAPIReplace(t, h, topic, 0, undeclared, http.StatusBadRequest)
	// secrets.allow contributes to network policy, not to the probe's snapshot shape.
	selection.Secrets[0].Hosts = []string{"europe-npm.pkg.dev:443"}
	vaultAPIReplace(t, h, topic, 0, selection, http.StatusBadRequest)
	selection.Secrets[0].Hosts = cfg.Secrets[0].Hosts
	status := vaultAPIReplace(t, h, topic, 0, selection, http.StatusOK)
	if status.Revision != 1 || len(status.Grants) != 3 || len(vaultAPIGrant(t, status, vault.SecretGrant).Network.Allow) != 0 {
		t.Fatalf("probe selection was not stored unchanged: %+v", status)
	}
}

func TestTopicVaultReplaceRevisionFencesConfigurationRead(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	selection := vaultAPISelection()
	file := vaultAPIConfig(t, selection)
	entered, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /topics/top_vault/sandbox-file", func(w http.ResponseWriter, r *http.Request) {
		if reads.Add(1) == 1 {
			close(entered)
		}
		select {
		case <-release:
			write(t, w, protocol.SandboxFile{Present: true, Bytes: file})
		case <-r.Context().Done():
		}
	})
	node := h.online("owner", mux)
	vaultAPITopic(t, h, node.record.ID, "top_vault")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	endpoint := h.url + "/api/topics/top_vault/vault"
	ask := func(revision int64, selection vault.Selection) *http.Request {
		body := mustJSON(t, struct {
			Revision  int64           `json:"revision"`
			Selection vault.Selection `json:"selection"`
		}{revision, selection})
		request, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", appOrigin)
		request.Header.Set("Authorization", "Bearer "+h.token)
		return request
	}
	pending := vaultAPIAsync(h.client, ask(0, selection))
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("new approval did not reach the configuration read")
	}
	// This write must complete while node I/O is held, not behind googleMu.
	vaultAPIDo(t, h.client, ask(0, vault.Selection{Enabled: true}), http.StatusOK)
	vaultAPIDo(t, h.client, ask(0, selection), http.StatusConflict)
	for _, revision := range []int64{-1, math.MaxInt64} {
		vaultAPIDo(t, h.client, ask(revision, selection), http.StatusBadRequest)
	}
	close(release)
	vaultAPIAwait(t, ctx, pending, http.StatusConflict)
	if got := vaultAPIStatus(t, h, "top_vault"); got.Revision != 1 || !got.Enabled || len(got.Grants) != 0 || reads.Load() != 1 {
		t.Fatalf("rejected replacement read configuration or changed the winning snapshot: %+v, reads=%d", got, reads.Load())
	}
}

func TestNodeVaultOwnershipImmutableIDsAndEpoch(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node, setConfig := vaultAPINode(t, h, vaultAPISelection())
	vaultAPITopic(t, h, node, "top_vault")
	vaultAPITopic(t, h, node, "top_other")
	selection := vaultAPISelection()
	status := vaultAPIReplace(t, h, "top_vault", 0, selection, http.StatusOK)
	agent := vaultAPIGrant(t, status, vault.AgentGrant)
	boundary := &vaultGoogleBoundary{
		account: agent.GCP.ServiceAccount, lifetime: "900s", expiry: time.Now().Add(gcp.RuntimeLifetime).Truncate(time.Millisecond),
	}
	withVaultGoogle(t, h, boundary)
	owner := h.reports(node)
	offTunnel := httptest.NewServer(h.api.Reports())
	t.Cleanup(offTunnel.Close)
	for _, access := range []struct {
		server *httptest.Server
		topic  string
		want   int
	}{
		{offTunnel, "top_vault", http.StatusForbidden},
		{h.reports("another-node"), "top_vault", http.StatusNotFound},
		{owner, "missing", http.StatusNotFound},
	} {
		vaultAPIDo(t, h.client, vaultAPIRequest(t, http.MethodGet, access.server.URL+"/vault-profiles?topic="+access.topic, nil, ""), access.want)
		vaultAPIDo(t, h.client, vaultAPIMintRequest(t, access.server, access.topic, agent.ID, 0), access.want)
	}
	var profiles vault.Status
	body := vaultAPIDo(t, h.client, vaultAPIRequest(t, http.MethodGet, owner.URL+"/vault-profiles?topic=top_vault", nil, ""), http.StatusOK)
	if err := json.Unmarshal(body, &profiles); err != nil || !reflect.DeepEqual(profiles, status) {
		t.Fatal("owning node did not receive pinned profiles and access epoch")
	}
	for _, grant := range []string{agent.Name, "vgr_unknown", vaultAPIGrant(t, status, vault.BuildGrant).ID} {
		vaultAPIDo(t, h.client, vaultAPIMintRequest(t, owner, "top_vault", grant, 0), http.StatusNotFound)
	}
	vaultAPIDo(t, h.client, vaultAPIMintRequest(t, owner, "top_other", agent.ID, 0), http.StatusNotFound)
	vaultAPIDo(t, h.client, vaultAPIMintRequest(t, owner, "top_vault", agent.ID, 1), http.StatusNotFound)
	vaultAPIDo(t, h.client, vaultAPIMintRequest(t, owner, "top_vault", agent.ID, uint64(math.MaxInt64)+1), http.StatusBadRequest)
	if boundary.mints.Load() != 0 {
		t.Fatal("denied request reached Google")
	}
	// Epoch zero is a real initial epoch, not a missing-authorization sentinel.
	var token gcp.Token
	response, err := h.client.Do(vaultAPIMintRequest(t, owner, "top_vault", agent.ID, 0))
	if err != nil {
		t.Fatal("mint initial token")
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Error("derived credential response is cacheable")
	}
	if err := json.Unmarshal(vaultAPIBody(t, response, http.StatusOK), &token); err != nil || token.AccessToken != vaultDerivedToken || !token.ExpiresAt.Equal(boundary.expiry) {
		t.Fatal("node did not receive the derived Google token and actual expiry")
	}
	status = vaultAPIStatus(t, h, "top_vault")
	if status.Revision != 1 || status.AccessEpoch != 0 || vaultAPIGrant(t, status, vault.AgentGrant).IssuedUntil != store.Stamp(boundary.expiry) {
		t.Fatal("issuance did not record expiry without editing approval revision/epoch")
	}
	// The master switch stops issuance without disturbing what is selected.
	selection = vaultAPISelection()
	selection.Enabled = false
	status = vaultAPIReplace(t, h, "top_vault", status.Revision, selection, http.StatusOK)
	vaultAPIDo(t, h.client, vaultAPIMintRequest(t, owner, "top_vault", agent.ID, 0), http.StatusNotFound)
	status = vaultAPIReplace(t, h, "top_vault", status.Revision, vaultAPISelection(), http.StatusOK)
	if vaultAPIGrant(t, status, vault.AgentGrant).ID != agent.ID {
		t.Fatal("a master switch change replaced an immutable identity")
	}
	viewPath := "/api/topic-views/" + node + "/top_vault"
	for range 2 {
		vaultAPIBody(t, h.raw(http.MethodPut, viewPath, map[string]bool{"archived": true}), http.StatusOK)
		archived := vaultAPIStatus(t, h, "top_vault")
		if !archived.Archived || archived.AccessEpoch != 1 || archived.Revision != status.Revision || !reflect.DeepEqual(archived.Grants, status.Grants) {
			t.Fatal("archive did not preserve approval and advance epoch exactly once")
		}
		vaultAPIDo(t, h.client, vaultAPIMintRequest(t, owner, "top_vault", agent.ID, 1), http.StatusNotFound)
	}
	vaultAPIBody(t, h.raw(http.MethodPut, viewPath, map[string]bool{"archived": false}), http.StatusOK)
	status = vaultAPIStatus(t, h, "top_vault")
	if status.Archived || status.AccessEpoch != 1 {
		t.Fatal("unarchive reset the epoch fence")
	}
	vaultAPIDo(t, h.client, vaultAPIMintRequest(t, owner, "top_vault", agent.ID, 0), http.StatusNotFound)
	if boundary.mints.Load() != 1 {
		t.Fatal("disabled, archived or stale-epoch request minted a token")
	}
	vaultAPIDo(t, h.client, vaultAPIMintRequest(t, owner, "top_vault", agent.ID, 1), http.StatusOK)
	selection = vaultAPISelection()
	selection.Profiles[0].Profile.GCP.DefaultProject = "another-project"
	setConfig(selection)
	status = vaultAPIReplace(t, h, "top_vault", status.Revision, selection, http.StatusOK)
	if vaultAPIGrant(t, status, vault.AgentGrant).ID == agent.ID {
		t.Fatal("runtime snapshot change retargeted the old grant ID")
	}
	retained := false
	for _, grant := range status.Grants {
		if grant.ID == agent.ID {
			retained = grant.Retired && grant.IssuedUntil == store.Stamp(boundary.expiry)
		}
	}
	if !retained {
		t.Fatal("replacement lost unexpired retired issuance evidence")
	}
	vaultAPIDo(t, h.client, vaultAPIMintRequest(t, owner, "top_vault", agent.ID, 1), http.StatusNotFound)
	if boundary.mints.Load() != 2 {
		t.Fatal("retired grant reached Google")
	}
}

func vaultAPIRegistryRequest(t *testing.T, server *httptest.Server, topic, host, operation string, require bool) *http.Request {
	t.Helper()
	query := url.Values{"topic": {topic}, "host": {host}}
	if operation != "" {
		query.Set("operationId", operation)
	}
	if require {
		query.Set("requireVault", "true")
	}
	return vaultAPIRequest(t, http.MethodGet, server.URL+"/registry-credential?"+query.Encode(), nil, "")
}

func vaultAPIPreparing(t *testing.T, h *hub, node string) store.LifecycleSnapshot {
	t.Helper()
	snapshot, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{
		ID: "top_build", NodeID: node, Name: "build", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Vault: vaultAPISelection(),
	}, "op_initial", store.ExecutionProfile{})
	if err != nil || snapshot.Op == nil || snapshot.Op.Status != lifecycle.StatusAccepted {
		t.Fatalf("create active preparation: %v", err)
	}
	return snapshot
}

func vaultAPIReady(t *testing.T, h *hub, snapshot store.LifecycleSnapshot) store.LifecycleSnapshot {
	t.Helper()
	ready, err := h.store.ApplyLifecycleProgress(t.Context(), snapshot.TopicID, lifecycle.Progress{
		OperationID: snapshot.Op.ID, Generation: snapshot.Generation, Daemon: "ins_fixture", Seq: 1, Status: lifecycle.StatusSucceeded,
	}, "ins_fixture")
	if err != nil || ready.Op == nil || ready.Op.Status != lifecycle.StatusSucceeded {
		t.Fatalf("finish preparation: %v", err)
	}
	return ready
}

func TestVaultRegistryCloudMappingRequiresExactActiveOperation(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node, _ := vaultAPINode(t, h, vaultAPISelection())
	initial := vaultAPIPreparing(t, h, node)
	status := vaultAPIStatus(t, h, initial.TopicID)
	build := vaultAPIGrant(t, status, vault.BuildGrant)
	boundary := &vaultGoogleBoundary{account: build.GCP.ServiceAccount, lifetime: "3600s", expiry: time.Now().Add(time.Hour).Truncate(time.Millisecond)}
	withVaultGoogle(t, h, boundary)
	for _, host := range []string{build.Host, "static.example.com"} {
		if _, err := h.store.SetRegistryCredential(t.Context(), host, "static-user", vaultStaticToken); err != nil {
			t.Fatal("store static registry credential")
		}
	}
	owner := h.reports(node)
	vaultAPITopic(t, h, node, "top_no_lifecycle")
	vaultAPIReplace(t, h, "top_no_lifecycle", 0, vaultAPISelection(), http.StatusOK)
	vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, owner, "top_no_lifecycle", build.Host, initial.Op.ID, true), http.StatusForbidden)
	for _, operation := range []string{"", "op_unknown"} {
		vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, owner, initial.TopicID, build.Host, operation, false), http.StatusForbidden)
	}
	vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, h.reports("another-node"), initial.TopicID, build.Host, initial.Op.ID, true), http.StatusNotFound)
	ready := vaultAPIReady(t, h, initial)
	vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, owner, initial.TopicID, build.Host, initial.Op.ID, true), http.StatusForbidden)
	restarted, err := h.store.IntendLifecycle(t.Context(), initial.TopicID, lifecycle.KindRestart, "op_restart", ready.Revision)
	if err != nil || restarted.Op == nil || restarted.Generation != initial.Generation || restarted.Op.Status != lifecycle.StatusAccepted {
		t.Fatalf("start same-generation replacement operation: %v", err)
	}
	vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, owner, initial.TopicID, build.Host, initial.Op.ID, true), http.StatusForbidden)
	if boundary.mints.Load() != 0 {
		t.Fatal("missing, stale, finished or foreign operation minted cloud credentials")
	}
	// Build authority is independent of the agent master switch, and wins even
	// when the request does not insist on cloud and a static credential exists.
	selection := vaultAPISelection()
	selection.Enabled = false
	status = vaultAPIReplace(t, h, initial.TopicID, status.Revision, selection, http.StatusOK)
	response, err := h.client.Do(vaultAPIRegistryRequest(t, owner, initial.TopicID, strings.ToUpper(build.Host), restarted.Op.ID, false))
	if err != nil {
		t.Fatal("fetch approved registry credential")
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Error("cloud registry response is cacheable")
	}
	body := vaultAPIBody(t, response, http.StatusOK)
	type registryCredential struct {
		Username  string    `json:"username"`
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expiresAt"`
	}
	var credential registryCredential
	if err := json.Unmarshal(body, &credential); err != nil || credential.Username != "oauth2accesstoken" || credential.Token != vaultDerivedToken || !credential.ExpiresAt.Equal(boundary.expiry) || strings.Contains(string(body), vaultStaticToken) {
		t.Fatal("cloud mapping did not return derived registry credentials with expiresAt")
	}
	status = vaultAPIStatus(t, h, initial.TopicID)
	if vaultAPIGrant(t, status, vault.BuildGrant).IssuedUntil != store.Stamp(boundary.expiry) {
		t.Fatal("build token's actual expiry was not recorded")
	}
	running, err := h.store.ApplyLifecycleProgress(t.Context(), initial.TopicID, lifecycle.Progress{
		OperationID: restarted.Op.ID, Generation: restarted.Generation, Daemon: "ins_fixture", Seq: 1, Status: lifecycle.StatusRunning,
	}, "ins_fixture")
	if err != nil || running.Op == nil || running.Op.Status != lifecycle.StatusRunning {
		t.Fatalf("mark build running: %v", err)
	}
	vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, owner, initial.TopicID, build.Host, restarted.Op.ID, true), http.StatusOK)
	boundary.fail.Store(true)
	body = vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, owner, initial.TopicID, build.Host, restarted.Op.ID, false), http.StatusConflict)
	if strings.Contains(string(body), vaultStaticToken) || strings.Contains(string(body), vaultDerivedToken) {
		t.Fatal("Google failure fell back to a credential")
	}
	if boundary.mints.Load() != 3 {
		t.Fatal("mapped requests did not exclusively reach Google")
	}
	vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, owner, initial.TopicID, "static.example.com", restarted.Op.ID, true), http.StatusForbidden)
	for _, host := range []string{"child." + build.Host, build.Host + ":443"} {
		vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, owner, initial.TopicID, host, restarted.Op.ID, true), http.StatusForbidden)
	}
	body = vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, owner, initial.TopicID, "static.example.com", "", false), http.StatusOK)
	credential = registryCredential{}
	if err := json.Unmarshal(body, &credential); err != nil || credential.Username != "static-user" || credential.Token != vaultStaticToken || !credential.ExpiresAt.IsZero() {
		t.Fatal("unmapped static registry no longer works independently of Google")
	}
	viewPath := "/api/topic-views/" + node + "/" + initial.TopicID
	vaultAPIBody(t, h.raw(http.MethodPut, viewPath, map[string]bool{"archived": true}), http.StatusOK)
	vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, owner, initial.TopicID, build.Host, restarted.Op.ID, false), http.StatusNotFound)
	vaultAPIBody(t, h.raw(http.MethodPut, viewPath, map[string]bool{"archived": false}), http.StatusOK)
	selection.Registries = nil
	status = vaultAPIReplace(t, h, initial.TopicID, status.Revision, selection, http.StatusOK)
	vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, owner, initial.TopicID, build.Host, restarted.Op.ID, true), http.StatusForbidden)
	if boundary.mints.Load() != 3 || vaultAPIStatus(t, h, initial.TopicID).Revision != status.Revision {
		t.Fatal("unapproved registry request minted or edited approvals")
	}
}

func TestVaultNetworkAppliedValidatesIdentityAndTracksPending(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node, setConfig := vaultAPINode(t, h, vaultAPISelection())
	initial := vaultAPIPreparing(t, h, node)
	owner := h.reports(node)
	offTunnel := httptest.NewServer(h.api.Reports())
	t.Cleanup(offTunnel.Close)
	type observation struct {
		TopicID     string   `json:"topicId"`
		Generation  uint64   `json:"generation"`
		OperationID string   `json:"operationId"`
		Incarnation string   `json:"incarnation"`
		Hosts       []string `json:"hosts"`
	}
	whole := observation{initial.TopicID, initial.Generation, initial.Op.ID, "vmi_first", []string{"IAM.GOOGLEAPIS.COM", "storage.googleapis.com", "iam.googleapis.com"}}
	before := vaultAPIStatus(t, h, initial.TopicID)
	if !before.NetworkPending {
		t.Fatal("nonempty desired policy without applied evidence is not pending")
	}
	for _, invalid := range []string{"off-tunnel", "other-node", "old-generation", "future-generation", "wrong-operation", "missing-operation", "missing-incarnation", "overflow", "invalid-host"} {
		asked := whole
		server, want := owner, http.StatusNotFound
		switch invalid {
		case "off-tunnel":
			server, want = offTunnel, http.StatusForbidden
		case "other-node":
			server = h.reports("another-node")
		case "old-generation":
			asked.Generation--
		case "future-generation":
			asked.Generation++
		case "wrong-operation":
			asked.OperationID = "op_unknown"
		case "missing-operation":
			asked.OperationID, want = "", http.StatusBadRequest
		case "missing-incarnation":
			asked.Incarnation, want = "", http.StatusBadRequest
		case "overflow":
			asked.Generation, want = uint64(math.MaxInt64)+1, http.StatusBadRequest
		case "invalid-host":
			asked.Hosts, want = []string{"public"}, http.StatusBadRequest
		}
		vaultAPIDo(t, h.client, vaultAPIRequest(t, http.MethodPost, server.URL+"/vault-network-applied", mustJSON(t, asked), ""), want)
		if got := vaultAPIStatus(t, h, initial.TopicID); !reflect.DeepEqual(got, before) {
			t.Fatalf("%s report changed vault status", invalid)
		}
	}
	for range 2 {
		vaultAPIDo(t, h.client, vaultAPIRequest(t, http.MethodPost, owner.URL+"/vault-network-applied", mustJSON(t, whole), ""), http.StatusNoContent)
	}
	after := vaultAPIStatus(t, h, initial.TopicID)
	before.NetworkPending = false
	if !reflect.DeepEqual(after, before) {
		t.Fatal("applied report did not clear pending without altering approvals")
	}
	for _, change := range []string{"incarnation", "hosts"} {
		asked := whole
		if change == "incarnation" {
			asked.Incarnation = "vmi_unknown"
		} else {
			asked.Hosts = []string{"unverified.example.com"}
		}
		vaultAPIDo(t, h.client, vaultAPIRequest(t, http.MethodPost, owner.URL+"/vault-network-applied", mustJSON(t, asked), ""), http.StatusNotFound)
		vaultAPIDo(t, h.client, vaultAPIRequest(t, http.MethodPost, owner.URL+"/vault-network-applied", mustJSON(t, whole), ""), http.StatusNoContent)
		if got := vaultAPIStatus(t, h, initial.TopicID); !reflect.DeepEqual(got, after) {
			t.Fatal("conflicting observation changed the accepted network policy")
		}
	}
	selection := vaultAPISelection()
	selection.Profiles[0].Profile.Network.Allow = []string{"compute.googleapis.com"}
	setConfig(selection)
	after = vaultAPIReplace(t, h, initial.TopicID, after.Revision, selection, http.StatusOK)
	if !after.NetworkPending {
		t.Fatal("changed desired network was claimed applied")
	}
	ready := vaultAPIReady(t, h, initial)
	restarted, err := h.store.IntendLifecycle(t.Context(), initial.TopicID, lifecycle.KindRestart, "op_network_restart", ready.Revision)
	if err != nil || restarted.Op == nil || restarted.Generation != initial.Generation {
		t.Fatalf("start same-generation network operation: %v", err)
	}
	current := observation{initial.TopicID, restarted.Generation, restarted.Op.ID, "vmi_current", selection.Profiles[0].Profile.Network.Allow}
	vaultAPIDo(t, h.client, vaultAPIRequest(t, http.MethodPost, owner.URL+"/vault-network-applied", mustJSON(t, current), ""), http.StatusNoContent)
	vaultAPIDo(t, h.client, vaultAPIRequest(t, http.MethodPost, owner.URL+"/vault-network-applied", mustJSON(t, whole), ""), http.StatusNotFound)
	if got := vaultAPIStatus(t, h, initial.TopicID); got.NetworkPending || got.Revision != after.Revision {
		t.Fatal("stale operation replaced the current applied contribution")
	}
	selection.Enabled = false
	after = vaultAPIReplace(t, h, initial.TopicID, after.Revision, selection, http.StatusOK)
	if !after.NetworkPending {
		t.Fatal("master disable concealed a still-applied vault contribution")
	}
}

func TestVaultBuildWithholdsMintWhenOriginalOperationChanges(t *testing.T) {
	t.Parallel()
	for _, transition := range []string{"completed", "failed", "replaced"} {
		t.Run(transition, func(t *testing.T) {
			h := newHub(t, "")
			node := h.enroll("owner").ID
			initial := vaultAPIPreparing(t, h, node)
			before := vaultAPIStatus(t, h, initial.TopicID)
			build := vaultAPIGrant(t, before, vault.BuildGrant)
			if build.IssuedUntil != "" {
				t.Fatal("build already has issuance evidence before the controlled mint")
			}
			if _, err := h.store.SetRegistryCredential(t.Context(), build.Host, "static-user", vaultStaticToken); err != nil {
				t.Fatal("store static registry credential")
			}
			boundary := &vaultGoogleBoundary{
				account: build.GCP.ServiceAccount, lifetime: "3600s", expiry: time.Now().Add(time.Hour).Truncate(time.Millisecond),
				entered: make(chan struct{}, 1), release: make(chan struct{}),
			}
			withVaultGoogle(t, h, boundary)
			var release sync.Once
			defer release.Do(func() { close(boundary.release) })
			const requestDeadline = 5 * time.Second
			ctx, cancel := context.WithTimeout(t.Context(), requestDeadline)
			defer cancel()
			owner := h.reports(node)
			finished := vaultAPIAsync(h.client, vaultAPIRegistryRequest(t, owner, initial.TopicID, build.Host, initial.Op.ID, false).WithContext(ctx))
			select {
			case <-boundary.entered:
			case <-ctx.Done():
				t.Fatal("build mint never reached the controlled Google boundary")
			}
			// Google is already minting under the original operation. Commit real
			// lifecycle changes before allowing its response back to the broker.
			var changed store.LifecycleSnapshot
			switch transition {
			case "completed":
				changed = vaultAPIReady(t, h, initial)
			case "failed":
				var err error
				changed, err = h.store.AbandonLifecycleOperation(ctx, initial.TopicID, initial.Op.ID, lifecycle.Failure{
					Category: lifecycle.FailureInfrastructure, Code: "preparation_failed", Message: "preparation failed during mint",
				})
				if err != nil || changed.Op == nil || changed.Op.Status != lifecycle.StatusFailed {
					t.Fatalf("fail operation during mint: %v", err)
				}
			case "replaced":
				ready := vaultAPIReady(t, h, initial)
				var err error
				changed, err = h.store.IntendLifecycle(ctx, initial.TopicID, lifecycle.KindRestart, "op_replacement", ready.Revision)
				if err != nil || changed.Op == nil || changed.Op.ID == initial.Op.ID || changed.Generation != initial.Generation || changed.Op.Status != lifecycle.StatusAccepted {
					t.Fatalf("replace operation during mint with same-generation active operation: %v", err)
				}
			}
			release.Do(func() { close(boundary.release) })
			vaultNoDeliveredCredential(t, vaultAPIAwait(t, ctx, finished, http.StatusNotFound))
			if boundary.mints.Load() != 1 {
				t.Fatal("stale build did not make exactly one Google mint attempt")
			}
			after := vaultAPIStatus(t, h, initial.TopicID)
			for i := range before.Grants {
				if before.Grants[i].ID == build.ID {
					before.Grants[i].IssuedUntil = store.Stamp(boundary.expiry)
				}
			}
			if !reflect.DeepEqual(after, before) {
				t.Fatal("withheld build did not retain actual expiry on the original grant without changing approvals")
			}
			current, found, err := h.store.Lifecycle(ctx, initial.TopicID)
			if err != nil || !found || current.Op == nil || current.Op.ID != changed.Op.ID || current.Op.Status != changed.Op.Status || current.Revision != changed.Revision {
				t.Fatal("late mint changed the lifecycle that invalidated it")
			}
			// A fresh request naming the old operation fails before Google, even
			// when a different operation is active in the very same generation.
			vaultNoDeliveredCredential(t, vaultAPIDo(t, h.client, vaultAPIRegistryRequest(t, owner, initial.TopicID, build.Host, initial.Op.ID, false), http.StatusForbidden))
			if boundary.mints.Load() != 1 {
				t.Fatal("old operation minted again after finalization denied it")
			}
		})
	}
}

func TestVaultIssuanceWithholdsCredentialWhenExpiryWriteFails(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{vault.AgentGrant, vault.BuildGrant} {
		t.Run(kind, func(t *testing.T) {
			h := newHub(t, "")
			node := h.enroll("owner").ID
			initial := vaultAPIPreparing(t, h, node)
			before := vaultAPIStatus(t, h, initial.TopicID)
			grant := vaultAPIGrant(t, before, kind)
			boundary := &vaultGoogleBoundary{
				account: grant.GCP.ServiceAccount, lifetime: "900s", expiry: time.Now().Add(gcp.RuntimeLifetime).Truncate(time.Millisecond),
			}
			if kind == vault.BuildGrant {
				boundary.lifetime = "3600s"
				boundary.expiry = time.Now().Add(time.Hour).Truncate(time.Millisecond)
				if _, err := h.store.SetRegistryCredential(t.Context(), grant.Host, "static-user", vaultStaticToken); err != nil {
					t.Fatal("store static registry credential")
				}
			}
			withVaultGoogle(t, h, boundary)
			db := h.database.Raw(t)
			if _, err := db.ExecContext(t.Context(), `CREATE TRIGGER reject_vault_expiry BEFORE UPDATE OF issued_until ON topic_vault_grants
				BEGIN SELECT RAISE(ABORT, 'vault expiry evidence write rejected'); END`); err != nil {
				t.Fatal(err)
			}
			owner := h.reports(node)
			request := func() *http.Request {
				if kind == vault.BuildGrant {
					return vaultAPIRegistryRequest(t, owner, initial.TopicID, grant.Host, initial.Op.ID, false)
				}
				return vaultAPIMintRequest(t, owner, initial.TopicID, grant.ID, before.AccessEpoch)
			}
			vaultNoDeliveredCredential(t, vaultAPIDo(t, h.client, request(), http.StatusInternalServerError))
			if boundary.mints.Load() != 1 || !strings.Contains(h.said.String(), "vault expiry evidence write rejected") {
				t.Fatal("failure did not come from the actual post-Google expiry write")
			}
			if got := vaultAPIStatus(t, h, initial.TopicID); !reflect.DeepEqual(got, before) {
				t.Fatal("failed expiry write changed persisted approval or evidence")
			}
			// Remove only the injected database failure and prove the same request
			// now delivers a derived credential after committing its actual expiry.
			if _, err := db.ExecContext(t.Context(), "DROP TRIGGER reject_vault_expiry"); err != nil {
				t.Fatal(err)
			}
			body := vaultAPIDo(t, h.client, request(), http.StatusOK)
			if !strings.Contains(string(body), vaultDerivedToken) || strings.Contains(string(body), vaultStaticToken) || boundary.mints.Load() != 2 {
				t.Fatal("restored expiry persistence did not permit derived credential delivery")
			}
			if got := vaultAPIGrant(t, vaultAPIStatus(t, h, initial.TopicID), kind); got.ID != grant.ID || got.IssuedUntil != store.Stamp(boundary.expiry) {
				t.Fatal("successful delivery did not persist the issued expiry")
			}
		})
	}
}

func TestVaultRevocationDeniesMintWaitingAtNodeBoundary(t *testing.T) {
	t.Parallel()
	for _, mutation := range []string{"withdrawal", "archive"} {
		t.Run(mutation, func(t *testing.T) {
			h := newHub(t, "")
			node, _ := vaultAPINode(t, h, vaultAPISelection())
			vaultAPITopic(t, h, node, "top_vault")
			status := vaultAPIReplace(t, h, "top_vault", 0, vaultAPISelection(), http.StatusOK)
			agent := vaultAPIGrant(t, status, vault.AgentGrant)
			boundary := &vaultGoogleBoundary{
				account: agent.GCP.ServiceAccount, lifetime: "900s", expiry: time.Now().Add(gcp.RuntimeLifetime).Truncate(time.Millisecond),
			}
			withVaultGoogle(t, h, boundary)
			owner := h.reports(node)
			vaultAPIDo(t, h.client, vaultAPIMintRequest(t, owner, "top_vault", agent.ID, 0), http.StatusOK)
			if boundary.mints.Load() != 1 || vaultAPIGrant(t, vaultAPIStatus(t, h, "top_vault"), vault.AgentGrant).IssuedUntil != store.Stamp(boundary.expiry) {
				t.Fatal("initial authorized issuance did not establish residual evidence")
			}
			// Hold the next HTTP request on the server before invoking the real
			// reports handler. Revocation completes before this request proceeds:
			// this proves denial of waiting requests, not mutex scheduling or the
			// absence of a response during an arbitrary timing window.
			entered, proceed := make(chan struct{}), make(chan struct{})
			handler := h.api.Reports()
			waiting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				select {
				case <-proceed:
					handler.ServeHTTP(w, r.WithContext(nodes.Reported(r.Context(), node)))
				case <-r.Context().Done():
				}
			}))
			t.Cleanup(waiting.Close)
			var release sync.Once
			defer release.Do(func() { close(proceed) })
			const requestDeadline = 5 * time.Second
			ctx, cancel := context.WithTimeout(t.Context(), requestDeadline)
			defer cancel()
			minted := vaultAPIAsync(h.client, vaultAPIMintRequest(t, waiting, "top_vault", agent.ID, 0).WithContext(ctx))
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("mint request never reached the server-side gate")
			}
			path := "/api/topics/top_vault/vault"
			body := []byte(`{"revision":1,"selection":{"enabled":false,"profiles":[],"registries":[]}}`)
			if mutation == "archive" {
				path = "/api/topic-views/" + node + "/top_vault"
				body = []byte(`{"archived":true}`)
			}
			vaultAPIDo(t, h.client, vaultAPIRequest(t, http.MethodPut, h.url+path, body, h.token).WithContext(ctx), http.StatusOK)
			after := vaultAPIStatus(t, h, "top_vault")
			if len(after.Grants) != 1 && mutation == "withdrawal" {
				t.Fatal("withdrawal lost the previously issued token's residual evidence")
			}
			retained := false
			for _, grant := range after.Grants {
				if grant.ID == agent.ID {
					retained = grant.IssuedUntil == store.Stamp(boundary.expiry)
					if mutation == "withdrawal" && !grant.Retired {
						t.Fatal("withdrawal left the minted grant current")
					}
				}
			}
			if !retained || (mutation == "archive" && (!after.Archived || after.AccessEpoch != 1)) {
				t.Fatal("completed revocation did not retain expiry and revoke authority")
			}
			if mutation == "archive" {
				vaultNoDeliveredCredential(t, vaultAPIDo(t, h.client, vaultAPIMintRequest(t, owner, "top_vault", agent.ID, after.AccessEpoch), http.StatusNotFound))
				vaultAPIBody(t, h.raw(http.MethodPut, path, map[string]bool{"archived": false}), http.StatusOK)
				unarchived := vaultAPIStatus(t, h, "top_vault")
				if unarchived.Archived || unarchived.AccessEpoch != 1 || vaultAPIGrant(t, unarchived, vault.AgentGrant).ID != agent.ID {
					t.Fatal("unarchive failed to preserve the old request's epoch fence")
				}
			}
			release.Do(func() { close(proceed) })
			vaultNoDeliveredCredential(t, vaultAPIAwait(t, ctx, minted, http.StatusNotFound))
			vaultNoDeliveredCredential(t, vaultAPIDo(t, h.client, vaultAPIMintRequest(t, owner, "top_vault", agent.ID, 0), http.StatusNotFound))
			if boundary.mints.Load() != 1 {
				t.Fatal("a later unauthorized request reached Google after revocation")
			}
		})
	}
}

// A minted secret travels the operator's whole-snapshot approval like the other
// kinds: it is stored, it comes back on status, and an unusable name is refused
// without disturbing what is already approved.
func TestTopicVaultSecretApprovalRoundTrip(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	selection := vaultAPISelection()
	selection.Secrets = []vault.SecretSelection{{
		Name: "NPM_TOKEN",
		GCP:  vault.GCPIdentity{ServiceAccount: "minter@sample-project.iam.gserviceaccount.com"},
	}}
	node, _ := vaultAPINode(t, h, selection)
	vaultAPITopic(t, h, node, "top_vault")
	status := vaultAPIReplace(t, h, "top_vault", 0, selection, http.StatusOK)
	secret := vaultAPIGrant(t, status, vault.SecretGrant)
	if secret.ID == "" || secret.Name != "NPM_TOKEN" || secret.Guest ||
		secret.GCP.ServiceAccount != "minter@sample-project.iam.gserviceaccount.com" ||
		len(secret.Network.Allow) != 0 {
		t.Fatalf("secret grant = %+v", secret)
	}
	if got := vaultAPIStatus(t, h, "top_vault"); !reflect.DeepEqual(got, status) {
		t.Fatal("status did not return the approval that was stored")
	}

	invalid := selection
	invalid.Secrets = []vault.SecretSelection{{
		Name: "npm token", GCP: selection.Secrets[0].GCP,
	}}
	vaultAPIReplace(t, h, "top_vault", status.Revision, invalid, http.StatusBadRequest)
	if got := vaultAPIStatus(t, h, "top_vault"); !reflect.DeepEqual(got, status) {
		t.Fatal("rejected secret changed the approval")
	}

	// A node asking for an agent credential cannot name a secret grant's ID.
	vaultAPIDo(t, h.client, vaultAPIMintRequest(t, h.reports(node), "top_vault", secret.ID, status.AccessEpoch), http.StatusNotFound)
}

func vaultAPISecretRequest(t *testing.T, server *httptest.Server, topic, grant string, epoch uint64) *http.Request {
	t.Helper()
	return vaultAPIRequest(t, http.MethodPost, server.URL+"/secret-token", mustJSON(t, struct {
		TopicID     string `json:"topicId"`
		GrantID     string `json:"grantId"`
		AccessEpoch uint64 `json:"accessEpoch"`
	}{topic, grant, epoch}), "")
}

// The node's minted-secret route: one hour, evidence recorded before delivery,
// and refusals whose status says whether the approval is gone — which is what
// makes a running VM's value withdrawn rather than left serving — or whether
// the hub simply could not reach Google.
func TestNodeSecretTokenIssuanceAndRefusals(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	selection := vaultAPISelection()
	selection.Secrets = []vault.SecretSelection{{
		Name: "NPM_TOKEN",
		GCP:  vault.GCPIdentity{ServiceAccount: "minter@sample-project.iam.gserviceaccount.com"},
	}}
	node, _ := vaultAPINode(t, h, selection)
	vaultAPITopic(t, h, node, "top_vault")
	status := vaultAPIReplace(t, h, "top_vault", 0, selection, http.StatusOK)
	secret := vaultAPIGrant(t, status, vault.SecretGrant)
	boundary := &vaultGoogleBoundary{
		account: secret.GCP.ServiceAccount, lifetime: "3600s",
		expiry: time.Now().Add(time.Hour).Truncate(time.Millisecond),
	}
	withVaultGoogle(t, h, boundary)
	owner := h.reports(node)

	var token gcp.Token
	if err := json.Unmarshal(
		vaultAPIDo(t, h.client, vaultAPISecretRequest(t, owner, "top_vault", secret.ID, status.AccessEpoch), http.StatusOK),
		&token,
	); err != nil {
		t.Fatal("decode minted secret")
	}
	if token.AccessToken == "" || !token.ExpiresAt.Equal(boundary.expiry) {
		t.Fatalf("minted token = %+v, want the boundary's one-hour expiry", token)
	}
	if got := vaultAPIGrant(t, vaultAPIStatus(t, h, "top_vault"), vault.SecretGrant).IssuedUntil; got != store.Stamp(boundary.expiry) {
		t.Fatalf("issued expiry = %q, want %q", got, store.Stamp(boundary.expiry))
	}

	// A transient Google failure is not a withdrawal: the node must be able to
	// keep serving the value it holds, so the status is never 404.
	boundary.fail.Store(true)
	transient := vaultAPIResponse(t, h.client, vaultAPISecretRequest(t, owner, "top_vault", secret.ID, status.AccessEpoch))
	if transient == http.StatusNotFound || transient == http.StatusOK {
		t.Fatalf("Google failure answered %d, which the node reads as a withdrawal", transient)
	}
	boundary.fail.Store(false)

	// An agent grant's ID is not a secret's, and a stale epoch is not current.
	agent := vaultAPIGrant(t, status, vault.AgentGrant)
	vaultAPIDo(t, h.client, vaultAPISecretRequest(t, owner, "top_vault", agent.ID, status.AccessEpoch), http.StatusNotFound)
	vaultAPIDo(t, h.client, vaultAPISecretRequest(t, owner, "top_vault", secret.ID, status.AccessEpoch+1), http.StatusNotFound)

	// Withdrawal is the refusal the node acts on.
	selection.Secrets = nil
	withdrawn := vaultAPIReplace(t, h, "top_vault", vaultAPIStatus(t, h, "top_vault").Revision, selection, http.StatusOK)
	vaultAPIDo(t, h.client, vaultAPISecretRequest(t, owner, "top_vault", secret.ID, withdrawn.AccessEpoch), http.StatusNotFound)

	// The GCP auth master switch gates an injection exactly as it gates an
	// agent profile: an injection lives inside that integration, so with it off
	// the approval is still stored and issuance refuses in the way the node
	// reads as a withdrawal.
	selection.Secrets = []vault.SecretSelection{{
		Name: "NPM_TOKEN",
		GCP:  vault.GCPIdentity{ServiceAccount: "minter@sample-project.iam.gserviceaccount.com"},
	}}
	selection.Enabled = false
	off := vaultAPIReplace(t, h, "top_vault", withdrawn.Revision, selection, http.StatusOK)
	again := vaultAPIGrant(t, off, vault.SecretGrant)
	vaultAPIDo(t, h.client, vaultAPISecretRequest(t, owner, "top_vault", again.ID, off.AccessEpoch), http.StatusNotFound)

	// Back on, the same stored approval mints again.
	selection.Enabled = true
	on := vaultAPIReplace(t, h, "top_vault", off.Revision, selection, http.StatusOK)
	if vaultAPIGrant(t, on, vault.SecretGrant).ID != again.ID {
		t.Fatal("a master switch change replaced the injection's immutable identity")
	}
	vaultAPIDo(t, h.client, vaultAPISecretRequest(t, owner, "top_vault", again.ID, on.AccessEpoch), http.StatusOK)
}

// vaultAPIResponse sends a request and answers with its status alone, for the
// refusals whose exact upstream code is Google's to choose.
func vaultAPIResponse(t *testing.T, client *http.Client, request *http.Request) int {
	t.Helper()
	response, err := client.Do(request)
	if err != nil {
		t.Fatal("send vault request")
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	return response.StatusCode
}

func vaultAPIGuestRegistryRequest(t *testing.T, server *httptest.Server, topic, host string, epoch uint64) *http.Request {
	t.Helper()
	return vaultAPIRequest(t, http.MethodPost, server.URL+"/registry-token", mustJSON(t, struct {
		TopicID     string `json:"topicId"`
		Host        string `json:"host"`
		AccessEpoch uint64 `json:"accessEpoch"`
	}{topic, host, epoch}), "")
}

// The guest Docker pull route: one hour from the approved mapping's own
// account, fenced by the caller's archive epoch rather than by a lifecycle
// operation, and reaching only a mapping approved to reach the guest. The
// operator's static Hub registry credentials are not on this path at all —
// there is one stored for the very same host here, and it must never appear.
func TestNodeGuestRegistryTokenAnswersOnlyGuestApprovedMappings(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	selection := vaultAPISelection()
	selection.Registries = []vault.Registry{
		{
			Host: "europe-docker.pkg.dev", Guest: true,
			GCP: vault.GCPIdentity{ServiceAccount: "puller@sample-project.iam.gserviceaccount.com"},
		},
		{
			Host: "us-docker.pkg.dev",
			GCP:  vault.GCPIdentity{ServiceAccount: "builder@sample-project.iam.gserviceaccount.com"},
		},
	}
	node, setConfig := vaultAPINode(t, h, selection)
	vaultAPITopic(t, h, node, "top_vault")
	status := vaultAPIReplace(t, h, "top_vault", 0, selection, http.StatusOK)
	boundary := &vaultGoogleBoundary{
		account: "puller@sample-project.iam.gserviceaccount.com", lifetime: "3600s",
		expiry: time.Now().Add(time.Hour).Truncate(time.Millisecond),
	}
	withVaultGoogle(t, h, boundary)
	for _, host := range []string{"europe-docker.pkg.dev", "us-docker.pkg.dev"} {
		if _, err := h.store.SetRegistryCredential(t.Context(), host, "static-user", vaultStaticToken); err != nil {
			t.Fatal("store static registry credential")
		}
	}
	owner := h.reports(node)

	body := vaultAPIDo(t, h.client, vaultAPIGuestRegistryRequest(t, owner, "top_vault", "EUROPE-DOCKER.PKG.DEV", status.AccessEpoch), http.StatusOK)
	var token gcp.Token
	if err := json.Unmarshal(body, &token); err != nil {
		t.Fatal("decode guest registry token")
	}
	if token.AccessToken != vaultDerivedToken || !token.ExpiresAt.Equal(boundary.expiry) ||
		strings.Contains(string(body), vaultStaticToken) {
		t.Fatalf("guest registry token = %s", body)
	}
	var guest vault.Grant
	for _, grant := range vaultAPIStatus(t, h, "top_vault").Grants {
		if grant.Host == "europe-docker.pkg.dev" {
			guest = grant
		}
	}
	if !guest.Guest || guest.IssuedUntil != store.Stamp(boundary.expiry) {
		t.Fatalf("guest build grant = %+v, want recorded issuance", guest)
	}

	// A mapping approved for the node's build alone, an unmapped host, a stale
	// epoch and another node's request all deny — and none of them falls back
	// to the static credential stored for the same host.
	for _, refusal := range []struct {
		name  string
		asked *http.Request
	}{
		{"node-only mapping", vaultAPIGuestRegistryRequest(t, owner, "top_vault", "us-docker.pkg.dev", status.AccessEpoch)},
		{"unmapped host", vaultAPIGuestRegistryRequest(t, owner, "top_vault", "ghcr.io", status.AccessEpoch)},
		{"stale epoch", vaultAPIGuestRegistryRequest(t, owner, "top_vault", "europe-docker.pkg.dev", status.AccessEpoch+1)},
		{"foreign node", vaultAPIGuestRegistryRequest(t, h.reports("another-node"), "top_vault", "europe-docker.pkg.dev", status.AccessEpoch)},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			vaultAPIDo(t, h.client, refusal.asked, http.StatusNotFound)
		})
	}

	// A transient Google failure is not a withdrawal: 404 is reserved for the
	// approval being gone, which is what stops the guest retrying.
	boundary.fail.Store(true)
	if got := vaultAPIResponse(t, h.client, vaultAPIGuestRegistryRequest(t, owner, "top_vault", "europe-docker.pkg.dev", status.AccessEpoch)); got == http.StatusNotFound || got == http.StatusOK {
		t.Fatalf("Google failure answered %d, which the guest reads as a withdrawal", got)
	}
	boundary.fail.Store(false)

	// Withdrawing guest access retires the grant, and the host stops answering
	// although the build mapping itself is still approved.
	selection.Registries[0].Guest = false
	setConfig(selection)
	withdrawn := vaultAPIReplace(t, h, "top_vault", vaultAPIStatus(t, h, "top_vault").Revision, selection, http.StatusOK)
	vaultAPIDo(t, h.client, vaultAPIGuestRegistryRequest(t, owner, "top_vault", "europe-docker.pkg.dev", withdrawn.AccessEpoch), http.StatusNotFound)

	// The agent master switch does not gate a registry mapping.
	selection.Registries[0].Guest = true
	selection.Enabled = false
	setConfig(selection)
	off := vaultAPIReplace(t, h, "top_vault", withdrawn.Revision, selection, http.StatusOK)
	vaultAPIDo(t, h.client, vaultAPIGuestRegistryRequest(t, owner, "top_vault", "europe-docker.pkg.dev", off.AccessEpoch), http.StatusOK)
}
