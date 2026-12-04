package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestRepositorySourceFlowsFromEnterpriseAPIToPinnedPreparation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ projectCredential, unrelatedAccount bool }{{false, false}, {true, false}, {true, true}} {
		name := "sandbox"
		if tc.projectCredential {
			name += " project credential"
		}
		if tc.unrelatedAccount {
			name += " after unrelated account"
		}
		t.Run(name, func(t *testing.T) {
			var denied atomic.Int32
			source := protocol.RepositorySource{SSHCloneURL: "ssh://deploy@ssh.enterprise.example:2222/acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}
			repository := map[string]any{"id": 71, "full_name": "acme/api", "ssh_url": source.SSHCloneURL, "clone_url": source.HTTPSCloneURL}
			mux := http.NewServeMux()
			mux.HandleFunc("GET /deployment/api/v3/user", func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer api-only-token" {
					t.Error("provider request did not use the account credential")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				write(t, w, map[string]any{"id": 12, "login": "operator"})
			})
			repositoryResponse := func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "Bearer denied-account" {
					denied.Add(1)
					w.WriteHeader(http.StatusForbidden)
					return
				}
				if r.Header.Get("Authorization") != "Bearer api-only-token" {
					t.Error("repository request did not use the account credential")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				write(t, w, repository)
			}
			mux.HandleFunc("GET /deployment/api/v3/repos/acme/api", repositoryResponse)
			mux.HandleFunc("GET /deployment/api/v3/repositories/71", repositoryResponse)
			mux.HandleFunc("GET /deployment/api/v3/user/repos", func(w http.ResponseWriter, _ *http.Request) { write(t, w, []any{repository}) })
			upstream := httptest.NewServer(mux)
			t.Cleanup(upstream.Close)
			h := newHubWith(t, upstream.URL+"/deployment/api/v3", "https://enterprise.example", "")
			if tc.unrelatedAccount {
				if _, err := h.store.SaveGithub(t.Context(), 0, store.GithubPAT, "denied-account", "narrower", "Narrow account"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.projectCredential {
				if _, err := h.store.SetProjectCredential(t.Context(), "api-only-token", store.ProjectCredentialMeta{ProjectID: h.projectID(t, "acme/api"), Repo: "acme/api", Login: "operator", Read: true, Valid: true}); err != nil {
					t.Fatal(err)
				}
			} else {
				h.call(http.MethodPut, "/api/github", map[string]string{"token": "api-only-token"}, http.StatusOK, nil)
				var catalog api.Catalog
				h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, &catalog)
				if len(catalog.Repositories) != 1 || catalog.Repositories[0].Source == nil || *catalog.Repositories[0].Source != source {
					t.Fatalf("provider source lost in catalog: %+v", catalog)
				}
			}
			catcher := &commandCatcher{}
			node := h.online("endpoint node", catcher)
			var accepted protocol.TopicCreateAccepted
			h.call(http.MethodPost, "/api/topics", map[string]any{"nodeId": node.record.ID, "projectId": h.projectID(t, "acme/api"), "dir": "/work/api"}, http.StatusAccepted, &accepted)
			waitFor(t, "source-bound preparation", func() bool { return len(catcher.caught()) == 1 })
			command := catcher.caught()[0]
			if tc.unrelatedAccount && denied.Load() == 0 {
				t.Fatal("test did not exercise the connected account before the project credential")
			}
			encoded, err := json.Marshal(command)
			if err != nil || strings.Contains(string(encoded), "api-only-token") {
				t.Fatal("API credential entered the node preparation command")
			}
			if command.Source == nil || *command.Source != source || command.Dir != "/work/api" || command.Project.Provider != "github" || command.Project.Instance != "https://enterprise.example" || command.Project.Namespace != "acme/api" || command.Project.UpstreamID == nil || *command.Project.UpstreamID != 71 {
				t.Fatalf("wrong preparation source: %+v", command)
			}
			state, err := h.store.TopicSSHState(t.Context(), accepted.Topic.ID)
			if err != nil || state.Pending == nil || state.Pending.Snapshot.Project == nil || state.Pending.Snapshot.Project.Provider != command.Project.Provider || state.Pending.Snapshot.Project.Instance != command.Project.Instance || state.Pending.Snapshot.Project.Namespace != command.Project.Namespace || state.Pending.Snapshot.Project.UpstreamID == nil || *state.Pending.Snapshot.Project.UpstreamID != *command.Project.UpstreamID || state.Pending.Snapshot.Source == nil || *state.Pending.Snapshot.Source != source || state.Pending.Snapshot.RepositoryEndpoint == nil || *state.Pending.Snapshot.RepositoryEndpoint != (protocol.SSHEndpoint{Host: "ssh.enterprise.example", User: "deploy", Port: 2222}) {
				t.Fatalf("SSH snapshot lost provider endpoint: %+v %v", state, err)
			}
		})
	}
}

func TestRepositorySourceRejectsMissingOrUnsafeEndpointsBeforeDelivery(t *testing.T) {
	t.Parallel()
	for _, sshURL := range []string{"", "ssh://git:do-not-leak@enterprise.example/acme/api.git", "git@enterprise.example:other/api.git"} {
		t.Run(sshURL, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /user", func(w http.ResponseWriter, _ *http.Request) {
				write(t, w, map[string]any{"id": 12, "login": "operator"})
			})
			mux.HandleFunc("GET /repos/acme/api", func(w http.ResponseWriter, _ *http.Request) {
				repository := map[string]any{"id": 71, "full_name": "acme/api"}
				if sshURL != "" {
					repository["ssh_url"], repository["clone_url"] = sshURL, "https://enterprise.example/acme/api.git"
				}
				write(t, w, repository)
			})
			upstream := httptest.NewServer(mux)
			t.Cleanup(upstream.Close)
			h := newHubWith(t, upstream.URL, "https://enterprise.example", "")
			h.call(http.MethodPut, "/api/github", map[string]string{"token": "api-only-token"}, http.StatusOK, nil)
			catcher := &commandCatcher{}
			node := h.online("endpoint node", catcher)
			var accepted protocol.TopicCreateAccepted
			h.call(http.MethodPost, "/api/topics", map[string]any{"nodeId": node.record.ID, "projectId": h.projectID(t, "acme/api"), "dir": "/work/api"}, http.StatusAccepted, &accepted)
			waitFor(t, "source validation failure", func() bool {
				state, _, err := h.store.Lifecycle(t.Context(), accepted.Topic.ID)
				if err != nil {
					t.Fatal(err)
				}
				return state.Op != nil && state.Op.Failure != nil && state.Op.Failure.Code == "repository_source_unavailable"
			})
			state, _, err := h.store.Lifecycle(t.Context(), accepted.Topic.ID)
			if err != nil || state.Op.Failure == nil || strings.Contains(state.Op.Failure.Message, "do-not-leak") || strings.Contains(state.Op.Failure.Message, "api-only-token") || len(catcher.caught()) != 0 {
				t.Fatalf("unsafe or missing source was delivered or leaked: %+v %v", state, err)
			}
		})
	}
}

func TestRepositorySourceAnchorsKnownIdentityInsteadOfReusingAnOldName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, repository string
		id               int64
	}{
		{"renamed", "moved/api", 71},
		{"wrong upstream id", "acme/api", 99},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var nameLookups atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("GET /user", func(w http.ResponseWriter, _ *http.Request) {
				write(t, w, map[string]any{"id": 12, "login": "operator"})
			})
			mux.HandleFunc("GET /repos/acme/api", func(w http.ResponseWriter, _ *http.Request) {
				nameLookups.Add(1)
				write(t, w, map[string]any{"id": 99, "full_name": "acme/api", "ssh_url": "git@enterprise.example:acme/api.git", "clone_url": "https://enterprise.example/acme/api.git"})
			})
			mux.HandleFunc("GET /repositories/71", func(w http.ResponseWriter, _ *http.Request) {
				write(t, w, map[string]any{"id": tc.id, "full_name": tc.repository, "ssh_url": "git@enterprise.example:" + tc.repository + ".git", "clone_url": "https://enterprise.example/" + tc.repository + ".git"})
			})
			upstream := httptest.NewServer(mux)
			t.Cleanup(upstream.Close)
			h := newHubWith(t, upstream.URL, "https://enterprise.example", "")
			h.call(http.MethodPut, "/api/github", map[string]string{"token": "fixture-token"}, http.StatusOK, nil)
			if _, err := h.store.SetProjectFavorite(t.Context(), h.projectID(t, "acme/api")); err != nil {
				t.Fatal(err)
			}
			if err := h.store.RecordUpstreamID(t.Context(), h.projectID(t, "acme/api"), 71); err != nil {
				t.Fatalf("test requires a known project identity: %v", err)
			}
			catcher := &commandCatcher{}
			node := h.online("endpoint node", catcher)
			accepted := h.createTopic(map[string]any{"nodeId": node.record.ID, "projectId": h.projectID(t, "acme/api"), "dir": "/work/api"})
			waitFor(t, "identity mismatch failure", func() bool {
				state, _, err := h.store.Lifecycle(t.Context(), accepted.Topic.ID)
				if err != nil {
					t.Fatal(err)
				}
				return state.Op != nil && state.Op.Failure != nil && state.Op.Failure.Code == "repository_source_unavailable"
			})
			if nameLookups.Load() != 0 || len(catcher.caught()) != 0 {
				t.Fatal("a known project was looked up by its reused name or delivered to a node")
			}
			if tc.name == "renamed" {
				moves, err := h.store.ProjectMoves(t.Context())
				if err != nil || len(moves) != 1 || moves[0].From != "acme/api" || moves[0].To != "moved/api" || moves[0].MovedAt != "" {
					t.Fatalf("rename was not retained as an unaccepted Move: %+v %v", moves, err)
				}
			}
		})
	}
}
