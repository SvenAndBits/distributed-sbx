package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

// internalTestCipher is a column cipher under a fixed DEK, so these internal
// tests can link a GitHub account and read the token back through the real
// encryption path.
func internalTestCipher(t *testing.T) *crypt.Cipher {
	t.Helper()

	dek := make([]byte, crypt.DEKSize)
	for i := range dek {
		dek[i] = byte(i)
	}
	c, err := crypt.NewCipher(dek)
	if err != nil {
		t.Fatalf("build the test cipher: %v", err)
	}

	return c
}

// githubStub is a GitHub REST API that answers repository metadata lookups,
// assigning each namespace a stable ID the first time it is asked about.
type githubStub struct {
	t            *testing.T
	mu           sync.Mutex
	repositories map[string]int64
}

func (g *githubStub) serveRepository(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.repositories == nil {
		g.repositories = map[string]int64{}
	}
	namespace := r.PathValue("owner") + "/" + r.PathValue("repo")
	if id := r.PathValue("id"); id != "" {
		namespace = ""
		for name, known := range g.repositories {
			if strconv.FormatInt(known, 10) == id {
				namespace = name
			}
		}
		if namespace == "" {
			http.NotFound(w, r)
			return
		}
	}
	id := g.repositories[namespace]
	if id == 0 {
		id = int64(len(g.repositories) + 1)
		g.repositories[namespace] = id
	}
	response := struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
		SSHURL   string `json:"ssh_url"`
		CloneURL string `json:"clone_url"`
	}{id, namespace, "git@github.com:" + namespace + ".git", GithubWeb + "/" + namespace + ".git"}
	if err := json.NewEncoder(w).Encode(response); err != nil {
		g.t.Errorf("write provider source fixture: %v", err)
	}
}

// githubRig is a hub API over a real store, pointed at a GitHub stub, with a
// clock the test sets.
type githubRig struct {
	api    *API
	store  *store.Store
	github *githubStub
	// when is what the hub calls the time.
	when time.Time
}

func newGithubRig(t *testing.T) *githubRig {
	t.Helper()

	db := storetest.Open(t, storetest.WithCipher(internalTestCipher(t)))

	stub := &githubStub{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}", stub.serveRepository)
	mux.HandleFunc("GET /repositories/{id}", stub.serveRepository)
	github := httptest.NewServer(mux)
	t.Cleanup(github.Close)

	rig := &githubRig{
		store:  db,
		github: stub,
		when:   time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC),
	}
	rig.api = &API{
		Store:     db,
		GithubAPI: github.URL,
		Client:    github.Client(),
		Now:       func() time.Time { return rig.when },
	}

	return rig
}

// linked stores a GitHub account token.
func (r *githubRig) linked(t *testing.T) {
	t.Helper()

	if _, err := r.store.SaveGithub(t.Context(), 0, store.GithubPAT, "tok_1", "octo", ""); err != nil {
		t.Fatalf("link github: %v", err)
	}
}

func addGithubConnection(t *testing.T, rig *githubRig, token string) store.GithubLink {
	t.Helper()
	link, err := rig.store.SaveGithub(t.Context(), 0, store.GithubPAT, token, "octo", token)
	if err != nil {
		t.Fatal(err)
	}
	return link
}

// testProjectID resolves a GitHub namespace on the default instance to its
// project row, creating the row on first use.
func testProjectID(t *testing.T, s *store.Store, namespace string) int64 {
	t.Helper()
	if namespace == "" {
		return 0
	}
	p, err := s.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: namespace})
	if err != nil {
		t.Fatal(err)
	}
	return p.ProjectID
}

func writeGithubDiscoveryMetadata(t *testing.T, w http.ResponseWriter, id int64, namespace, web, clone, ssh string) {
	t.Helper()
	response := struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
		WebURL   string `json:"html_url"`
		CloneURL string `json:"clone_url"`
		SSHURL   string `json:"ssh_url"`
	}{id, namespace, web, clone, ssh}
	if err := json.NewEncoder(w).Encode(response); err != nil {
		t.Error(err)
	}
}
