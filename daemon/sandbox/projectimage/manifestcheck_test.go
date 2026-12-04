package projectimage

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/dockerbuild"
)

// registryOn is a real distribution API on loopback: it serves the manifests
// it is given, optionally behind the Bearer token dance a real registry runs.
type registryOn struct {
	*httptest.Server
	// manifests are the "name:reference" pairs HEAD answers 200 for.
	manifests map[string]bool
	// token guards the API when non-empty: a manifest ask without the token
	// is a 401 pointing at /token, which trades basic auth for it.
	token string
	// user/pass is what /token accepts when token is set.
	user, pass string
}

func startRegistry(t *testing.T, manifests map[string]bool, token, user, pass string) *registryOn {
	t.Helper()
	r := &registryOn{manifests: manifests, token: token, user: user, pass: pass}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, req *http.Request) {
		if r.user != "" {
			u, p, ok := req.BasicAuth()
			if !ok || u != r.user || p != r.pass {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		if scope := req.URL.Query().Get("scope"); !strings.HasSuffix(scope, ":pull") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"token": r.token})
	})
	mux.HandleFunc("/v2/", func(w http.ResponseWriter, req *http.Request) {
		if r.token != "" && req.Header.Get("Authorization") != "Bearer "+r.token {
			w.Header().Set("Www-Authenticate",
				fmt.Sprintf(`Bearer realm=%q,service="test-registry"`, r.URL+"/token"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		rest := strings.TrimPrefix(req.URL.Path, "/v2/")
		name, reference, ok := strings.Cut(rest, "/manifests/")
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.manifests[name+":"+reference] {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	r.Server = httptest.NewServer(mux)
	t.Cleanup(r.Close)
	return r
}

// host is the registry's 127.0.0.1:port, the way an image reference names it.
func (r *registryOn) host() string {
	return strings.TrimPrefix(r.URL, "http://")
}

func TestRegistryHasManifestAnswersPlainly(t *testing.T) {
	t.Parallel()
	registry := startRegistry(t, map[string]bool{"acme/devbox:cfg-abc123": true}, "", "", "")

	found, err := RegistryHasManifest(t.Context(), registry.host()+"/acme/devbox:cfg-abc123", nil)
	if err != nil || !found {
		t.Fatalf("a served manifest must be found: %v %v", found, err)
	}
	found, err = RegistryHasManifest(t.Context(), registry.host()+"/acme/devbox:cfg-other", nil)
	if err != nil || found {
		t.Fatalf("the registry's not-found must come back false, nil: %v %v", found, err)
	}
}

func TestRegistryHasManifestRunsTheTokenDance(t *testing.T) {
	t.Parallel()
	registry := startRegistry(t, map[string]bool{"acme/devbox:v1": true},
		"tok_pull", "robot", "s3cret")

	auth := &dockerbuild.Auth{Host: registry.host(), Username: "robot", Token: "s3cret"}
	found, err := RegistryHasManifest(t.Context(), registry.host()+"/acme/devbox:v1", auth)
	if err != nil || !found {
		t.Fatalf("the bearer dance with the credential must find the manifest: %v %v", found, err)
	}
	// Not-found behind auth is still the registry's own answer, not an error.
	found, err = RegistryHasManifest(t.Context(), registry.host()+"/acme/devbox:v2", auth)
	if err != nil || found {
		t.Fatalf("authenticated not-found must come back false, nil: %v %v", found, err)
	}
}

func TestRegistryHasManifestFailsOnARefusedCredential(t *testing.T) {
	t.Parallel()
	registry := startRegistry(t, map[string]bool{"acme/devbox:v1": true},
		"tok_pull", "robot", "s3cret")

	wrong := &dockerbuild.Auth{Host: registry.host(), Username: "robot", Token: "wrong"}
	if _, err := RegistryHasManifest(t.Context(), registry.host()+"/acme/devbox:v1", wrong); err == nil {
		t.Fatal("a refused credential must be an error, never a fallback")
	}
	if _, err := RegistryHasManifest(t.Context(), registry.host()+"/acme/devbox:v1", nil); err == nil {
		t.Fatal("an anonymous ask against a guarded registry must be an error")
	}
}

func TestRegistryHasManifestFailsOnAnUnreachableRegistry(t *testing.T) {
	t.Parallel()
	// A loopback port nothing listens on: the connection is refused, and the
	// answer must be an error — never a quiet "build it then".
	if _, err := RegistryHasManifest(t.Context(), "127.0.0.1:1/acme/devbox:v1", nil); err == nil {
		t.Fatal("an unreachable registry must be an error")
	}
}

func TestSplitReferenceSpeaksDockersDialect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		ref, host, name, reference string
	}{
		{"alpine", "docker.io", "library/alpine", "latest"},
		{"alpine:3.19", "docker.io", "library/alpine", "3.19"},
		{"acme/sandbox-base:latest", "docker.io", "acme/sandbox-base", "latest"},
		{"ghcr.io/acme/dev:1", "ghcr.io", "acme/dev", "1"},
		{"localhost:5000/base", "localhost:5000", "base", "latest"},
		{
			"europe-west3-docker.pkg.dev/proj/repo/devbox:cfg-abc-1001",
			"europe-west3-docker.pkg.dev", "proj/repo/devbox", "cfg-abc-1001",
		},
		{
			"ghcr.io/acme/dev@sha256:0123456789abcdef",
			"ghcr.io", "acme/dev", "sha256:0123456789abcdef",
		},
		{
			"alpine@sha256:0123456789abcdef",
			"docker.io", "library/alpine", "sha256:0123456789abcdef",
		},
		{
			"ghcr.io/acme/dev:1@sha256:0123456789abcdef",
			"ghcr.io", "acme/dev", "sha256:0123456789abcdef",
		},
	} {
		host, name, reference := splitReference(tc.ref)
		if host != tc.host || name != tc.name || reference != tc.reference {
			t.Errorf("splitReference(%q) = %q %q %q, want %q %q %q",
				tc.ref, host, name, reference, tc.host, tc.name, tc.reference)
		}
	}
}
