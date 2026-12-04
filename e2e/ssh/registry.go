//go:build linux || darwin

package sshproof

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The image repository the hub asks which versions exist. Every sandboxed
// topic is pinned to one at creation and there is no fallback, so a hub that
// cannot reach a registry cannot make one — and this fixture makes one on the
// production path, through the real API.
//
// This proof boots the image archive the CI job built from this branch's own
// recipe, which the project's `image` names; the pin never selects what runs
// here. It still has to be a version the registry publishes, so the fixture
// publishes exactly one: the base version this node ships against.

const (
	fixtureRegistryUser   = "hub-user"
	fixtureRegistryToken  = "ghp_fixture"
	fixtureRegistryBearer = "a-fixture-bearer"
)

// serveRegistry stands ghcr.io's shape on loopback: a token challenge whose
// realm is the registry's own token endpoint, a tag list and one manifest
// digest, shared by `latest` and the version it points at.
func serveRegistry(t *testing.T) (string, map[string]string) {
	t.Helper()

	host, repository, _ := strings.Cut(protocol.SandboxImageRepository, "/")
	const digest = "sha256:0000000000000000000000000000000000000000000000000000000000000210"
	var server *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("GET /token", func(w http.ResponseWriter, r *http.Request) {
		username, password, ok := r.BasicAuth()
		if !ok || username != fixtureRegistryUser || password != fixtureRegistryToken {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}
		_, _ = fmt.Fprintf(w, `{"token":%q}`, fixtureRegistryBearer)
	})
	authorized := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+fixtureRegistryBearer {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(
					`Bearer realm=%q,service=%q`, server.URL+"/token", host,
				))
				w.WriteHeader(http.StatusUnauthorized)

				return
			}
			next(w, r)
		}
	}
	mux.HandleFunc("GET /v2/", authorized(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	mux.HandleFunc("GET /v2/"+repository+"/tags/list",
		authorized(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"name":%q,"tags":[%q,"latest"]}`,
				repository, vm.ManagedSandboxBaseVersion)
		}))
	mux.HandleFunc("HEAD /v2/"+repository+"/manifests/{tag}",
		authorized(func(w http.ResponseWriter, r *http.Request) {
			if tag := r.PathValue("tag"); tag != "latest" && tag != vm.ManagedSandboxBaseVersion {
				w.WriteHeader(http.StatusNotFound)

				return
			}
			w.Header().Set("Docker-Content-Digest", digest)
			w.WriteHeader(http.StatusOK)
		}))
	server = httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server.URL, map[string]string{host: server.URL}
}
