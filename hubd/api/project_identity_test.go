package api_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func requestedProject(r *http.Request) protocol.ProjectDescriptor {
	query := r.URL.Query()
	return protocol.ProjectDescriptor{Provider: projectidentity.Provider(query.Get("provider")), Instance: query.Get("instance"), Namespace: query.Get("namespace")}
}

func (h *hub) projectPath(prefix, namespace string) string {
	return prefix + strconv.FormatInt(h.projectID(h.t, namespace), 10)
}

func (h *hub) projectID(t *testing.T, namespace string) int64 {
	t.Helper()
	if namespace == "" {
		return 0
	}
	instance := h.api.GithubWeb
	if instance == "" {
		instance = api.GithubWeb
	}
	p, err := h.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: instance, Namespace: namespace})
	if err != nil {
		t.Fatal(err)
	}
	return p.ProjectID
}

// useProjectMetadata gives preparation fixtures a verified provider identity
// and real loopback metadata access, as projects selected from the picker have.
func (h *hub) useProjectMetadata(t *testing.T, namespace string, upstreamID int64) {
	t.Helper()
	if err := h.store.RecordUpstreamID(t.Context(), h.projectID(t, namespace), upstreamID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveGithub(t.Context(), 0, store.GithubPAT, "metadata-fixture", "operator", "Fixture"); err != nil {
		t.Fatal(err)
	}
	instance := h.api.GithubWeb
	if instance == "" {
		instance = api.GithubWeb
	}
	endpoint, err := url.Parse(instance)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repositories/"+strconv.FormatInt(upstreamID, 10) || r.Header.Get("Authorization") != "Bearer metadata-fixture" {
			t.Errorf("unexpected project metadata request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		write(t, w, map[string]any{"id": upstreamID, "full_name": namespace, "ssh_url": "ssh://git@" + endpoint.Host + "/" + namespace + ".git", "clone_url": instance + "/" + namespace + ".git"})
	}))
	t.Cleanup(server.Close)
	h.api.GithubAPI = server.URL
}
