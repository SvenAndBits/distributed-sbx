package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/gitlab"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func catalogAPI(t *testing.T) *API {
	t.Helper()
	cipher, err := crypt.NewCipher(make([]byte, crypt.DEKSize))
	if err != nil {
		t.Fatal(err)
	}
	s := storetest.Open(t, storetest.WithCipher(cipher))
	return &API{Store: s}
}

func readCatalog(t *testing.T, a *API) Catalog {
	t.Helper()
	w := httptest.NewRecorder()
	a.listRepositories(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/repositories", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("catalog returned %d: %s", w.Code, w.Body.String())
	}
	var catalog Catalog
	if err := json.Unmarshal(w.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	if catalog.Repositories == nil || catalog.Errors == nil {
		t.Fatalf("null catalog arrays: %s", w.Body.String())
	}
	return catalog
}

func TestGitlabCatalogStatesAndScopedDedup(t *testing.T) {
	a := catalogAPI(t)
	if catalog := readCatalog(t, a); catalog.State != "no-connections" {
		t.Fatalf("no connections: %+v", catalog)
	}
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") == "denied" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		root := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")[0]
		expected := map[string]string{"one": "first", "two": "second"}[root]
		if r.Header.Get("PRIVATE-TOKEN") != expected && (root != "one" || r.Header.Get("PRIVATE-TOKEN") != "duplicate") {
			t.Errorf("wrong credential for %s", r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		project := gitlab.Project{ID: 7, PathWithNamespace: "Group/Sub/api", Visibility: "private", WebURL: server.URL + "/" + root + "/Group/Sub/api", SSHURLToRepo: "git@ssh.example:Group/Sub/api.git", HTTPURLToRepo: server.URL + "/" + root + "/Group/Sub/api.git"}
		if strings.HasSuffix(r.URL.Path, "/projects/7") {
			if err := json.NewEncoder(w).Encode(project); err != nil {
				t.Error(err)
			}
			return
		}
		if r.URL.Query().Get("membership") != "true" {
			t.Error("catalog did not request member projects")
		}
		if err := json.NewEncoder(w).Encode([]gitlab.Project{project}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	a.Client = server.Client()
	for i, entry := range []struct{ root, token string }{{"one", "first"}, {"one", "duplicate"}, {"two", "second"}, {"one", "denied"}} {
		if _, err := a.Store.SaveGitlab(t.Context(), 0, server.URL+"/"+entry.root, entry.token, int64(i+1), fmt.Sprintf("user%d", i), fmt.Sprintf("connection%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	catalog := readCatalog(t, a)
	if catalog.State != "partial" || len(catalog.Repositories) != 2 || len(catalog.Errors) != 1 {
		t.Fatalf("partial catalog: %+v", catalog)
	}
	first, second := catalog.Repositories[0], catalog.Repositories[1]
	if first.ProjectID == second.ProjectID || first.Instance == second.Instance || *first.UpstreamID != *second.UpstreamID || first.Namespace != "Group/Sub/api" {
		t.Fatalf("instance identities collided: %+v", catalog.Repositories)
	}
	if first.DefaultBranch != "" || first.Source == nil || first.Provider != projectidentity.GitLab {
		t.Fatalf("empty nested project was not preserved: %+v", first)
	}
	if catalog.Errors[0].Provider != projectidentity.GitLab || catalog.Errors[0].ConnectionID <= 0 || strings.Contains(catalog.Errors[0].Message, "denied") {
		t.Fatalf("unsafe connection error: %+v", catalog.Errors)
	}
}

func TestGitlabCatalogFailedAndSuccessfulEmpty(t *testing.T) {
	for _, denied := range []bool{true, false} {
		t.Run(fmt.Sprint(denied), func(t *testing.T) {
			a := catalogAPI(t)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if denied {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if _, err := w.Write([]byte("[]")); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(server.Close)
			a.Client = server.Client()
			if _, err := a.Store.SaveGitlab(t.Context(), 0, server.URL, "account", 1, "user", "GitLab"); err != nil {
				t.Fatal(err)
			}
			catalog := readCatalog(t, a)
			state := "ready"
			failures := 0
			if denied {
				state = "failed"
				failures = 1
			}
			if catalog.State != state || len(catalog.Repositories) != 0 || len(catalog.Errors) != failures {
				t.Fatalf("catalog: %+v", catalog)
			}
		})
	}
}

func TestGitlabProjectCredentialUsesGitReadNotAccountAPI(t *testing.T) {
	a := catalogAPI(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/deploy/Group/Sub/api.git/info/refs" || r.URL.Query().Get("service") != "git-upload-pack" {
			t.Errorf("clone credential reached metadata API: %s", r.URL.String())
			w.WriteHeader(http.StatusForbidden)
			return
		}
		user, token, ok := r.BasicAuth()
		if !ok || user != "oauth2" || token != "read-only" {
			t.Errorf("wrong clone authentication")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		payload := strings.Repeat("0", 40) + " capabilities^{}\x00multi_ack\n"
		if _, err := fmt.Fprintf(w, "001e# service=git-upload-pack\n0000%04x%s0000", len(payload)+4, payload); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	a.Client = server.Client()
	project, err := a.Store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: server.URL + "/deploy", Namespace: "Group/Sub/api"})
	if err != nil {
		t.Fatal(err)
	}
	capability, err := a.probeProjectCredential(t.Context(), a.gitHub(), "read-only", project)
	if err != nil || !capability.Valid || !capability.Read || capability.Write || capability.PR || capability.Login != "" || capability.Expiry != "" {
		t.Fatalf("Git read capability: %+v, %v", capability, err)
	}
	other, err := a.Store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: server.URL + "/other", Namespace: project.Namespace})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/project-credentials/"+strconv.FormatInt(project.ProjectID, 10), strings.NewReader(`{"token":"read-only"}`))
	r.SetPathValue("projectId", strconv.FormatInt(project.ProjectID, 10))
	a.setProjectCredential(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("save GitLab-only credential: %d %s", w.Code, w.Body.String())
	}
	meta, present, err := a.Store.ProjectCredential(t.Context(), project.ProjectID)
	if err != nil || !present || !meta.Read || !meta.Valid || meta.ProjectID != project.ProjectID || meta.Login != "" || meta.Write {
		t.Fatalf("saved clone capability: %+v, %v", meta, err)
	}
	if _, present, err := a.Store.ProjectCredential(t.Context(), other.ProjectID); err != nil || present {
		t.Fatalf("credential crossed provider identity: present %v, %v", present, err)
	}
}

func TestGitlabSourceAndMoveRemainInstanceScoped(t *testing.T) {
	a := catalogAPI(t)
	var renamed atomic.Bool
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "selected-account" || r.URL.Path != "/selected/api/v4/projects/7" {
			t.Errorf("project lookup crossed credential scope: %s", r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		namespace := "Group/Sub/api"
		if renamed.Load() {
			namespace = "Other/Sub/renamed"
		}
		p := gitlab.Project{ID: 7, PathWithNamespace: namespace, SSHURLToRepo: "git@ssh.example:" + namespace + ".git", HTTPURLToRepo: server.URL + "/selected/" + namespace + ".git", WebURL: server.URL + "/selected/" + namespace}
		if err := json.NewEncoder(w).Encode(p); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	a.Client = server.Client()
	if _, err := a.Store.SaveGitlab(t.Context(), 0, server.URL+"/unrelated", "wrong-account", 2, "other", "Other instance"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.SaveGitlab(t.Context(), 0, server.URL+"/selected", "selected-account", 1, "operator", "Selected instance"); err != nil {
		t.Fatal(err)
	}
	id := int64(7)
	project, err := a.Store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: server.URL + "/selected", Namespace: "Group/Sub/api", UpstreamID: &id})
	if err != nil {
		t.Fatal(err)
	}
	other, err := a.Store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: server.URL + "/unrelated", Namespace: "Group/Sub/api", UpstreamID: &id})
	if err != nil {
		t.Fatal(err)
	}
	if project.ProjectID == other.ProjectID {
		t.Fatal("same upstream ID across instances collided")
	}
	source, err := a.repositorySource(t.Context(), project.ProjectID)
	if err != nil || source == nil || source.HTTPSCloneURL != server.URL+"/selected/Group/Sub/api.git" {
		t.Fatalf("GitLab-only source: %+v, %v", source, err)
	}
	renamed.Store(true)
	if _, err := a.repositorySource(t.Context(), project.ProjectID); err == nil || !strings.Contains(err.Error(), "accept Move") {
		t.Fatalf("rename silently accepted: %v", err)
	}
	retained, err := a.Store.Project(t.Context(), project.ProjectID)
	if err != nil || retained.Namespace != project.Namespace {
		t.Fatalf("rename changed saved identity: %+v, %v", retained, err)
	}
	moves, err := a.Store.ProjectMoves(t.Context())
	if err != nil || len(moves) != 1 || moves[0].ProjectID != project.ProjectID || moves[0].Instance != project.Instance {
		t.Fatalf("scoped move: %+v, %v", moves, err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/project-moves/"+strconv.FormatInt(project.ProjectID, 10), nil)
	r.SetPathValue("projectId", strconv.FormatInt(project.ProjectID, 10))
	a.moveProject(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("accept Move: %d %s", w.Code, w.Body.String())
	}
	retained, err = a.Store.Project(t.Context(), project.ProjectID)
	if err != nil || retained.Namespace != "Other/Sub/renamed" || retained.ProjectID != project.ProjectID {
		t.Fatalf("accepted identity: %+v, %v", retained, err)
	}
	unrelated, err := a.Store.Project(t.Context(), other.ProjectID)
	if err != nil || unrelated.Namespace != other.Namespace {
		t.Fatalf("Move changed another instance: %+v, %v", unrelated, err)
	}
}

func TestGitlabCatalogDiscardsFailedPaginationAndPausesOnlyThatRevision(t *testing.T) {
	a := catalogAPI(t)
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") == "limited" {
			calls.Add(1)
			if r.URL.Query().Get("page") == "1" {
				w.Header().Set("X-Next-Page", "2")
				if _, err := w.Write([]byte(`[{"id":7,"path_with_namespace":"Group/Sub/api"}]`)); err != nil {
					t.Error(err)
				}
				return
			}
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if _, err := w.Write([]byte("[]")); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	a.Client = server.Client()
	limited, err := a.Store.SaveGitlab(t.Context(), 0, server.URL, "limited", 1, "operator", "Limited account")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.SaveGitlab(t.Context(), 0, server.URL+"/other", "working", 2, "other", "Other deployment"); err != nil {
		t.Fatal(err)
	}
	catalog := readCatalog(t, a)
	if catalog.State != "partial" || len(catalog.Repositories) != 0 || len(catalog.Errors) != 1 || calls.Load() != 2 {
		t.Fatalf("partial pagination leaked projects: %+v, calls %d", catalog, calls.Load())
	}
	catalog = readCatalog(t, a)
	if catalog.State != "partial" || calls.Load() != 2 || !strings.Contains(catalog.Errors[0].Message, "paused") {
		t.Fatalf("rate limit was not isolated and retained: %+v, calls %d", catalog, calls.Load())
	}
	if _, err := a.Store.SaveGitlab(t.Context(), limited.ID, server.URL, "replaced", 1, "operator", "Limited account"); err != nil {
		t.Fatal(err)
	}
	catalog = readCatalog(t, a)
	if catalog.State != "ready" || len(catalog.Errors) != 0 {
		t.Fatalf("replacement retained old pause: %+v", catalog)
	}
}

func TestGitlabCatalogRetainsOldIdentityWhenNamespaceIsReused(t *testing.T) {
	a := catalogAPI(t)
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		project := func(id int64, namespace string) gitlab.Project {
			return gitlab.Project{ID: id, PathWithNamespace: namespace, SSHURLToRepo: "git@ssh.example:" + namespace + ".git", HTTPURLToRepo: server.URL + "/" + namespace + ".git", WebURL: server.URL + "/" + namespace}
		}
		if r.URL.Path == "/api/v4/projects/7" {
			if err := json.NewEncoder(w).Encode(project(7, "Group/renamed")); err != nil {
				t.Error(err)
			}
			return
		}
		if err := json.NewEncoder(w).Encode([]gitlab.Project{project(7, "Group/renamed"), project(8, "Group/api")}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	a.Client = server.Client()
	if _, err := a.Store.SaveGitlab(t.Context(), 0, server.URL, "account", 1, "operator", "GitLab"); err != nil {
		t.Fatal(err)
	}
	upstream := int64(7)
	retained, err := a.Store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: server.URL, Namespace: "Group/api", UpstreamID: &upstream})
	if err != nil {
		t.Fatal(err)
	}
	catalog := readCatalog(t, a)
	if catalog.State != "ready" || len(catalog.Repositories) != 2 {
		t.Fatalf("path reuse catalog: %+v", catalog)
	}
	for _, repo := range catalog.Repositories {
		if *repo.UpstreamID == 7 && repo.ProjectID != retained.ProjectID {
			t.Fatalf("rename lost durable identity: %+v", repo)
		}
		if *repo.UpstreamID == 8 && repo.ProjectID == retained.ProjectID {
			t.Fatalf("path reuse rebound retained identity: %+v", repo)
		}
	}
	unchanged, err := a.Store.Project(t.Context(), retained.ProjectID)
	if err != nil || unchanged.Namespace != "Group/api" || *unchanged.UpstreamID != 7 {
		t.Fatalf("catalog accepted an unconfirmed Move: %+v, %v", unchanged, err)
	}
}

func TestGitHubDeploymentPrefixSourcesUseConfiguredWebIdentity(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer account" {
			t.Error("GitHub metadata request omitted its credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		repo := struct {
			ID       int64  `json:"id"`
			FullName string `json:"full_name"`
			SSHURL   string `json:"ssh_url"`
			CloneURL string `json:"clone_url"`
		}{7, "acme/api", "ssh://git@ssh.example:2222/acme/api.git", server.URL + "/deploy/acme/api.git"}
		switch r.URL.Path {
		case "/deploy/api/v3/user/repos":
			if err := json.NewEncoder(w).Encode([]struct {
				ID       int64  `json:"id"`
				FullName string `json:"full_name"`
				SSHURL   string `json:"ssh_url"`
				CloneURL string `json:"clone_url"`
			}{repo}); err != nil {
				t.Error(err)
			}
		case "/deploy/api/v3/repositories/7":
			if err := json.NewEncoder(w).Encode(repo); err != nil {
				t.Error(err)
			}
		default:
			t.Errorf("metadata escaped configured API path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client := github{api: server.URL + "/deploy/api/v3", web: server.URL + "/deploy", client: server.Client()}
	catalog, err := client.repositories(t.Context(), "account")
	if err != nil || len(catalog) != 1 || catalog[0].Source == nil {
		t.Fatalf("prefixed catalog: %+v, %v", catalog, err)
	}
	repo, found, err := client.repositoryByID(t.Context(), "account", 7)
	if err != nil || !found || repo.Source == nil || *repo.Source != *catalog[0].Source {
		t.Fatalf("prefixed source lookup: %+v, found %v, %v", repo, found, err)
	}
}

func TestCatalogKeepsEqualUpstreamIDsAndNamespacesSeparateAcrossProviders(t *testing.T) {
	a := catalogAPI(t)
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/github-api/user/repos":
			if r.Header.Get("Authorization") != "Bearer github-account" || r.Header.Get("PRIVATE-TOKEN") != "" {
				t.Error("GitHub received another provider's credential")
			}
			repo := struct {
				ID       int64  `json:"id"`
				FullName string `json:"full_name"`
				SSHURL   string `json:"ssh_url"`
				CloneURL string `json:"clone_url"`
			}{7, "Group/api", "git@ssh.example:Group/api.git", server.URL + "/Group/api.git"}
			if err := json.NewEncoder(w).Encode([]struct {
				ID       int64  `json:"id"`
				FullName string `json:"full_name"`
				SSHURL   string `json:"ssh_url"`
				CloneURL string `json:"clone_url"`
			}{repo}); err != nil {
				t.Error(err)
			}
		case "/api/v4/projects":
			if r.Header.Get("PRIVATE-TOKEN") != "gitlab-account" || r.Header.Get("Authorization") != "" {
				t.Error("GitLab received another provider's credential")
			}
			if err := json.NewEncoder(w).Encode([]gitlab.Project{{ID: 7, PathWithNamespace: "Group/api", SSHURLToRepo: "git@ssh.example:Group/api.git", HTTPURLToRepo: server.URL + "/Group/api.git", WebURL: server.URL + "/Group/api"}}); err != nil {
				t.Error(err)
			}
		default:
			t.Errorf("unexpected provider request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	a.Client = server.Client()
	a.GithubAPI = server.URL + "/github-api"
	a.GithubWeb = server.URL
	if _, err := a.Store.SaveGithub(t.Context(), 0, store.GithubPAT, "github-account", "operator", "GitHub"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.SaveGitlab(t.Context(), 0, server.URL, "gitlab-account", 1, "operator", "GitLab"); err != nil {
		t.Fatal(err)
	}
	catalog := readCatalog(t, a)
	if catalog.State != "ready" || len(catalog.Repositories) != 2 {
		t.Fatalf("mixed catalog: %+v", catalog)
	}
	x, y := catalog.Repositories[0], catalog.Repositories[1]
	if x.Provider == y.Provider || x.ProjectID == y.ProjectID || x.Namespace != y.Namespace || x.Instance != y.Instance || *x.UpstreamID != *y.UpstreamID {
		t.Fatalf("provider identity collision: %+v", catalog.Repositories)
	}
}

func TestSavedProjectsKeepDescriptorsAfterAllConnectionsAreRemoved(t *testing.T) {
	a := catalogAPI(t)
	readProjects := func() []store.Project {
		t.Helper()
		w := httptest.NewRecorder()
		a.listProjects(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/projects", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("saved projects returned %d: %s", w.Code, w.Body.String())
		}
		var result struct {
			Projects []store.Project `json:"projects"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Projects == nil {
			t.Fatal("saved projects returned null")
		}
		return result.Projects
	}
	if projects := readProjects(); len(projects) != 0 {
		t.Fatalf("new hub has saved projects: %+v", projects)
	}
	upstream := int64(7)
	expected := map[int64]projectidentity.Descriptor{}
	for _, descriptor := range []projectidentity.Descriptor{
		{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/api", UpstreamID: &upstream},
		{Provider: projectidentity.GitLab, Instance: "https://forge.example/deploy", Namespace: "acme/api", UpstreamID: &upstream},
	} {
		project, err := a.Store.ResolveProject(t.Context(), descriptor)
		if err != nil {
			t.Fatal(err)
		}
		expected[project.ProjectID] = descriptor
	}
	gh, err := a.Store.SaveGithub(t.Context(), 0, store.GithubPAT, "github-account", "operator", "GitHub")
	if err != nil {
		t.Fatal(err)
	}
	gl, err := a.Store.SaveGitlab(t.Context(), 0, "https://forge.example/deploy", "gitlab-account", 1, "operator", "GitLab")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Store.DeleteGithub(t.Context(), gh.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.DeleteGitlab(t.Context(), gl.ID); err != nil {
		t.Fatal(err)
	}
	if catalog := readCatalog(t, a); catalog.State != "no-connections" {
		t.Fatalf("removed connections still discovered projects: %+v", catalog)
	}
	projects := readProjects()
	if len(projects) != len(expected) {
		t.Fatalf("disconnect lost retained projects: %+v", projects)
	}
	for _, project := range projects {
		want, exists := expected[project.ProjectID]
		if !exists || project.Provider != want.Provider || project.Instance != want.Instance || project.Namespace != want.Namespace || project.UpstreamID == nil || *project.UpstreamID != *want.UpstreamID {
			t.Fatalf("retained project changed origin: %+v", project)
		}
	}
}
