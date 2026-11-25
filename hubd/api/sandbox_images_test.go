package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/protocol"
)

// The sandbox image listing, against a loopback registry that speaks ghcr.io's
// token flow: the tag list answers 401 with a bearer challenge whose realm is
// the registry's own /token endpoint, the token endpoint issues a pull-scoped
// bearer for Basic credentials (and an anonymous one without), the tag list
// pages through Link headers, and a private package refuses the anonymous
// bearer. Nothing here is stubbed inside the hub: it makes the same requests
// it makes against ghcr.io.

// sandboxImageHost and sandboxImageRepository are the shipped reference split
// the way the registry API sees it: the host, and the repository path on it.
var sandboxImageHost, sandboxImageRepository, _ = strings.Cut(protocol.SandboxImageRepository, "/")

// The credential every fixture hub stores for ghcr.io. The fake registry
// accepts exactly this pair, so a test that changes it proves the refusal.
const (
	ghcrUser  = "hub-user"
	ghcrToken = "ghp_fixture"
)

// The bearers the fixture's token endpoint issues: one for the stored
// credential, one for an anonymous caller.
const (
	ghcrBearer          = "a-fixture-bearer"
	ghcrAnonymousBearer = "an-anonymous-bearer"
)

// fixtureCurrentImage is the version the fixture registry's `latest` points
// at, which is what a create with no version asked for is pinned to.
const fixtureCurrentImage = "2.1.0"

// sandboxImageRegistry is a stand-in for ghcr.io serving one repository: a
// tag list, and a manifest digest per tag. Tags are served in the order given,
// which is deliberately not sorted: the hub's own ordering is what the tests
// are about.
type sandboxImageRegistry struct {
	URL string
	// digests is the digest each tag resolves to, including `latest`.
	digests map[string]string
	// tags is every tag the repository holds, in the registry's own order.
	tags []string
	// pageSize is how many tags one page carries; zero serves them all at once.
	pageSize int
	// public lets the anonymous bearer read the repository. ghcr.io packages
	// are private unless their owner made them public.
	public bool
	// tagRequests counts how many tag-list requests were served, so a test
	// can prove the hour-long cache is not asking again.
	tagRequests atomic.Int64
	// tokenRequests counts the token endpoint's requests that carried the
	// fixture's Basic credentials.
	tokenRequests atomic.Int64
}

// newSandboxImageRegistry stands one up. digests maps a tag to the digest it
// resolves to; `latest` is an ordinary entry in it, and which version is
// current is whichever one shares its digest.
func newSandboxImageRegistry(
	t *testing.T, tags []string, digests map[string]string, pageSize int,
) *sandboxImageRegistry {
	t.Helper()

	registry := &sandboxImageRegistry{digests: digests, tags: tags, pageSize: pageSize}
	var server *httptest.Server
	mux := http.NewServeMux()
	scope := "repository:" + sandboxImageRepository + ":pull"
	challenge := func(w http.ResponseWriter, scope string) {
		attributes := fmt.Sprintf(`Bearer realm=%q,service=%q`, server.URL+"/token", sandboxImageHost)
		if scope != "" {
			attributes += fmt.Sprintf(`,scope=%q`, scope)
		}
		w.Header().Set("WWW-Authenticate", attributes)
		w.WriteHeader(http.StatusUnauthorized)
	}
	// readable is whether a request's bearer may read the repository: the
	// credentialed bearer always, the anonymous one only on a public package.
	readable := func(r *http.Request) bool {
		switch r.Header.Get("Authorization") {
		case "Bearer " + ghcrBearer:
			return true
		case "Bearer " + ghcrAnonymousBearer:
			return registry.public
		default:
			return false
		}
	}
	// The /v2/ ping, which is what storing a ghcr.io credential validates
	// against. ghcr.io's challenge here names a scope too.
	mux.HandleFunc("GET /v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+ghcrBearer {
			w.WriteHeader(http.StatusOK)

			return
		}
		challenge(w, "repository:user/image:pull")
	})
	mux.HandleFunc("GET /token", func(w http.ResponseWriter, r *http.Request) {
		if service := r.URL.Query().Get("service"); service != sandboxImageHost {
			t.Errorf("token service = %q, want %q", service, sandboxImageHost)
		}
		if asked := r.URL.Query().Get("scope"); asked != scope && asked != "repository:user/image:pull" {
			t.Errorf("token scope = %q, want a pull of the one repository", asked)
		}
		username, password, ok := r.BasicAuth()
		if !ok {
			_, _ = fmt.Fprintf(w, `{"token":%q}`, ghcrAnonymousBearer)

			return
		}
		registry.tokenRequests.Add(1)
		if username != ghcrUser || password != ghcrToken {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"errors":[{"code":"DENIED","message":"requested access to the resource is denied"}]}`)

			return
		}
		_, _ = fmt.Fprintf(w, `{"token":%q}`, ghcrBearer)
	})
	mux.HandleFunc("GET /v2/"+sandboxImageRepository+"/tags/list",
		func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "" {
				challenge(w, scope)

				return
			}
			if !readable(r) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = fmt.Fprint(w, `{"errors":[{"code":"DENIED","message":"permission_denied: read_package"}]}`)

				return
			}
			registry.tagRequests.Add(1)
			from := 0
			if last := r.URL.Query().Get("last"); last != "" {
				from = slices.Index(registry.tags, last) + 1
				if from == 0 {
					w.WriteHeader(http.StatusBadRequest)

					return
				}
			}
			to := len(registry.tags)
			if registry.pageSize > 0 && from+registry.pageSize < to {
				to = from + registry.pageSize
			}
			if to < len(registry.tags) {
				// ghcr.io's own shape: a path-relative link naming the last
				// tag served and the page size.
				w.Header().Set("Link", fmt.Sprintf(
					`</v2/%s/tags/list?last=%s&n=%d>; rel="next"`,
					sandboxImageRepository, url.QueryEscape(registry.tags[to-1]), registry.pageSize,
				))
			}
			quoted := make([]string, 0, to-from)
			for _, tag := range registry.tags[from:to] {
				quoted = append(quoted, strconv.Quote(tag))
			}
			_, _ = fmt.Fprintf(w, `{"name":%q,"tags":[%s]}`,
				sandboxImageRepository, strings.Join(quoted, ","))
		})
	mux.HandleFunc("HEAD /v2/"+sandboxImageRepository+"/manifests/{tag}",
		func(w http.ResponseWriter, r *http.Request) {
			if !readable(r) {
				w.WriteHeader(http.StatusUnauthorized)

				return
			}
			digest, published := registry.digests[r.PathValue("tag")]
			if !published {
				w.WriteHeader(http.StatusNotFound)

				return
			}
			w.Header().Set("Docker-Content-Digest", digest)
			w.WriteHeader(http.StatusOK)
		})
	server = httptest.NewServer(mux)
	t.Cleanup(server.Close)
	registry.URL = server.URL

	return registry
}

// fixtureSandboxImages is the repository every fixture hub sees: three
// versions this release boots, the per-architecture tags beside them, one
// version from before the contract floor, and a `latest` that points at 2.1.0.
func fixtureSandboxImages() ([]string, map[string]string) {
	tags := []string{
		"1.9.0", "2.0.0", "2.0.1", "2.1.0",
		"2.1.0-amd64", "2.1.0-arm64", "2.0.1-amd64", "latest",
	}
	digests := map[string]string{
		"1.9.0":       "sha256:0000000000000000000000000000000000000000000000000000000000000019",
		"2.0.0":       "sha256:0000000000000000000000000000000000000000000000000000000000000200",
		"2.0.1":       "sha256:0000000000000000000000000000000000000000000000000000000000000201",
		"2.1.0":       "sha256:0000000000000000000000000000000000000000000000000000000000000210",
		"2.1.0-amd64": "sha256:00000000000000000000000000000000000000000000000000000000000021a6",
		"2.1.0-arm64": "sha256:00000000000000000000000000000000000000000000000000000000000021aa",
		"2.0.1-amd64": "sha256:0000000000000000000000000000000000000000000000000000000000020106",
		// The same bytes as 2.1.0, which is what makes 2.1.0 current.
		"latest": "sha256:0000000000000000000000000000000000000000000000000000000000000210",
	}

	return tags, digests
}

// sandboxImageOrigins points the hub's ghcr.io host at a loopback server: the
// registry API and its token endpoint both live there, as on ghcr.io.
func sandboxImageOrigins(url string) map[string]string {
	return map[string]string{sandboxImageHost: url}
}

// The listing is the repository's own tags, narrowed to what this release will
// boot: plain X.Y.Z only — the per-architecture tags pin a machine, not a
// version — nothing below the contract floor, newest first, and `current` is
// the version `latest` resolves to.
func TestTheSandboxImageListingIsTheRepositorysVersionsNewestFirst(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useSandboxImages(t, nil)

	var answer protocol.SandboxImages
	h.call(http.MethodGet, "/api/sandbox/images", nil, http.StatusOK, &answer)

	if answer.Current != fixtureCurrentImage {
		t.Errorf("current = %q, want the version latest points at", answer.Current)
	}
	want := []string{"2.1.0", "2.0.1", "2.0.0"}
	if strings.Join(answer.Versions, ",") != strings.Join(want, ",") {
		t.Errorf("versions = %v, want %v", answer.Versions, want)
	}
	for _, tag := range want {
		inventory := answer.Harnesses[tag]
		if len(inventory) != 2 || inventory[0] != protocol.HarnessClaudeCode || inventory[1] != protocol.HarnessOpenCode {
			t.Errorf("image %s inventory = %v, want only Claude Code and OpenCode", tag, inventory)
		}
	}
}

// A repository whose tags arrive in pages is one repository: the hub follows
// the registry's next link and answers about all of them.
func TestTheSandboxImageListingFollowsTheRegistrysPaging(t *testing.T) {
	t.Parallel()

	tags, digests := fixtureSandboxImages()
	registry := newSandboxImageRegistry(t, tags, digests, 2)
	h := newHubWithSandboxImages(t, registry)

	var answer protocol.SandboxImages
	h.call(http.MethodGet, "/api/sandbox/images", nil, http.StatusOK, &answer)
	if answer.Current != "2.1.0" || len(answer.Versions) != 3 {
		t.Fatalf("answer = %+v, want every page's versions", answer)
	}
	if registry.tagRequests.Load() < 2 {
		t.Errorf("tag requests = %d, want the next link followed", registry.tagRequests.Load())
	}
}

// The answer is held for an hour: a create dialog asks on every open, and the
// list only changes when somebody publishes an image.
func TestTheSandboxImageListingIsCached(t *testing.T) {
	t.Parallel()

	tags, digests := fixtureSandboxImages()
	registry := newSandboxImageRegistry(t, tags, digests, 0)
	h := newHubWithSandboxImages(t, registry)

	for range 3 {
		var answer protocol.SandboxImages
		h.call(http.MethodGet, "/api/sandbox/images", nil, http.StatusOK, &answer)
	}
	if asked := registry.tagRequests.Load(); asked != 1 {
		t.Errorf("tag requests = %d, want one for three reads", asked)
	}
}

// The listing goes through ghcr.io's token flow with the stored credential:
// the token endpoint receives the Basic pair, and the bearer it issues reads
// the tags and manifests of the private package.
func TestTheSandboxImageListingAuthorizesWithTheStoredGHCRCredential(t *testing.T) {
	t.Parallel()

	tags, digests := fixtureSandboxImages()
	registry := newSandboxImageRegistry(t, tags, digests, 0)
	h := newHubWithSandboxImages(t, registry)

	var answer protocol.SandboxImages
	h.call(http.MethodGet, "/api/sandbox/images", nil, http.StatusOK, &answer)
	if answer.Current != fixtureCurrentImage {
		t.Errorf("current = %q, want %q", answer.Current, fixtureCurrentImage)
	}
	if registry.tokenRequests.Load() != 1 {
		t.Errorf("credentialed token requests = %d, want the stored credential sent once", registry.tokenRequests.Load())
	}
}

// No credential is a named refusal, not an empty list: the package is private,
// ghcr.io refuses the anonymous bearer, and an operator who has not stored a
// ghcr.io credential has something to do about it.
func TestTheSandboxImageListingRefusesWithoutACredential(t *testing.T) {
	t.Parallel()

	tags, digests := fixtureSandboxImages()
	registry := newSandboxImageRegistry(t, tags, digests, 0)
	h := newHub(t, "")
	h.api.RegistryOrigins = sandboxImageOrigins(registry.URL)
	if err := h.store.ClearRegistryCredential(t.Context(), sandboxImageHost); err != nil {
		t.Fatalf("clear the fixture credential: %v", err)
	}

	var refused map[string]string
	h.call(http.MethodGet, "/api/sandbox/images", nil, http.StatusConflict, &refused)
	if !strings.HasPrefix(refused["error"], "Add a ghcr.io registry credential") {
		t.Errorf("error = %q, want the missing ghcr.io credential named", refused["error"])
	}
	if registry.tagRequests.Load() != 0 {
		t.Errorf("tag requests served = %d, want the anonymous read refused", registry.tagRequests.Load())
	}
}

// A public package needs no credential: the anonymous bearer the token
// endpoint issues reads it.
func TestTheSandboxImageListingReadsAPublicPackageAnonymously(t *testing.T) {
	t.Parallel()

	tags, digests := fixtureSandboxImages()
	registry := newSandboxImageRegistry(t, tags, digests, 0)
	registry.public = true
	h := newHub(t, "")
	h.api.RegistryOrigins = sandboxImageOrigins(registry.URL)
	if err := h.store.ClearRegistryCredential(t.Context(), sandboxImageHost); err != nil {
		t.Fatalf("clear the fixture credential: %v", err)
	}

	var answer protocol.SandboxImages
	h.call(http.MethodGet, "/api/sandbox/images", nil, http.StatusOK, &answer)
	if answer.Current != fixtureCurrentImage || len(answer.Versions) != 3 {
		t.Errorf("answer = %+v, want the public listing", answer)
	}
	if registry.tokenRequests.Load() != 0 {
		t.Errorf("credentialed token requests = %d, want none without a stored credential", registry.tokenRequests.Load())
	}
}

// A stored credential ghcr.io refuses is its own refusal: the operator has to
// replace the token, not add one.
func TestTheSandboxImageListingRefusesARefusedCredential(t *testing.T) {
	t.Parallel()

	tags, digests := fixtureSandboxImages()
	registry := newSandboxImageRegistry(t, tags, digests, 0)
	h := newHubWithSandboxImages(t, registry)
	if _, err := h.store.SetRegistryCredential(t.Context(), sandboxImageHost, ghcrUser, "ghp_revoked"); err != nil {
		t.Fatalf("store the revoked credential: %v", err)
	}

	var refused map[string]string
	h.call(http.MethodGet, "/api/sandbox/images", nil, http.StatusConflict, &refused)
	if !strings.Contains(refused["error"], "ghcr.io did not accept the stored credential") {
		t.Errorf("error = %q, want the refused credential named", refused["error"])
	}
}

// The ghcr.io credential is stored through Hub Settings like any other host,
// validated against the registry's ping and token endpoint, and the listing
// then uses it.
func TestAStoredGHCRCredentialOpensTheSandboxImageListing(t *testing.T) {
	t.Parallel()

	tags, digests := fixtureSandboxImages()
	registry := newSandboxImageRegistry(t, tags, digests, 2)
	h := newHub(t, "")
	h.api.RegistryOrigins = sandboxImageOrigins(registry.URL)
	if err := h.store.ClearRegistryCredential(t.Context(), sandboxImageHost); err != nil {
		t.Fatalf("clear the fixture credential: %v", err)
	}

	h.call(http.MethodPut, "/api/settings/registries/"+sandboxImageHost, map[string]string{
		"username": ghcrUser, "token": "ghp_wrong",
	}, http.StatusBadRequest, nil)
	h.call(http.MethodPut, "/api/settings/registries/"+sandboxImageHost, map[string]string{
		"username": ghcrUser, "token": ghcrToken,
	}, http.StatusOK, nil)

	var answer protocol.SandboxImages
	h.call(http.MethodGet, "/api/sandbox/images", nil, http.StatusOK, &answer)
	want := []string{"2.1.0", "2.0.1", "2.0.0"}
	if answer.Current != fixtureCurrentImage || strings.Join(answer.Versions, ",") != strings.Join(want, ",") {
		t.Errorf("answer = %+v, want current %s and versions %v", answer, fixtureCurrentImage, want)
	}
}

// A registry that will not answer is the same kind of refusal, and the hub
// invents no list to carry on with.
func TestTheSandboxImageListingRefusesAnUnreachableRegistry(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useSandboxImages(t, nil)
	// A port nothing is listening on: the URL parses, the request fails.
	h.api.RegistryOrigins = sandboxImageOrigins("http://127.0.0.1:1")

	var refused map[string]string
	h.call(http.MethodGet, "/api/sandbox/images", nil, http.StatusConflict, &refused)
	if !strings.Contains(refused["error"], protocol.SandboxImageRepository) {
		t.Errorf("error = %q, want the repository named", refused["error"])
	}
}

// A refusal is never cached: the operator fixes the credential, or the
// registry comes back, and the next request has to see it. Only a successful
// answer is held.
func TestARefusedSandboxImageListingIsNotCached(t *testing.T) {
	t.Parallel()

	tags, digests := fixtureSandboxImages()
	registry := newSandboxImageRegistry(t, tags, digests, 0)
	h := newHub(t, "")
	// A hub that cannot reach its registry yet: the credential is there, the
	// origin is not listening.
	h.api.RegistryOrigins = sandboxImageOrigins("http://127.0.0.1:1")
	h.call(http.MethodGet, "/api/sandbox/images", nil, http.StatusConflict, nil)

	// Put right, and the very next request answers — no waiting out an hour of
	// a cached refusal.
	h.api.RegistryOrigins = sandboxImageOrigins(registry.URL)
	var answer protocol.SandboxImages
	h.call(http.MethodGet, "/api/sandbox/images", nil, http.StatusOK, &answer)
	if answer.Current != fixtureCurrentImage {
		t.Errorf("current = %q, want the listing the working registry serves", answer.Current)
	}
}

// A repository whose `latest` matches none of its versioned tags has no
// current version, and the hub says so rather than guessing the newest.
func TestTheSandboxImageListingRefusesWhenLatestMatchesNoVersion(t *testing.T) {
	t.Parallel()

	tags, digests := fixtureSandboxImages()
	digests["latest"] = "sha256:00000000000000000000000000000000000000000000000000000000000fffff"
	h := newHubWithSandboxImages(t, newSandboxImageRegistry(t, tags, digests, 0))

	var refused map[string]string
	h.call(http.MethodGet, "/api/sandbox/images", nil, http.StatusConflict, &refused)
	if !strings.Contains(refused["error"], "latest") {
		t.Errorf("error = %q, want the latest mismatch named", refused["error"])
	}
}

// newHubWithSandboxImages is a fixture hub pointed at a registry the test
// built itself.
func newHubWithSandboxImages(t *testing.T, registry *sandboxImageRegistry) *hub {
	t.Helper()

	h := newHub(t, "")
	h.useSandboxImages(t, registry)

	return h
}

// useSandboxImages gives a hub a sandbox image repository it can reach: the
// loopback registry, and the ghcr.io credential that opens it. Creating a
// sandboxed topic pins it to a published version with no fallback, so a test
// that makes one needs this; the credential goes in through the store rather
// than the settings endpoint, whose own validation settings_test.go covers.
func (h *hub) useSandboxImages(t *testing.T, registry *sandboxImageRegistry) {
	t.Helper()

	if registry == nil {
		tags, digests := fixtureSandboxImages()
		registry = newSandboxImageRegistry(t, tags, digests, 0)
	}
	if _, err := h.store.SetRegistryCredential(
		t.Context(), sandboxImageHost, ghcrUser, ghcrToken,
	); err != nil {
		t.Fatalf("store the ghcr.io credential: %v", err)
	}
	h.api.RegistryOrigins = sandboxImageOrigins(registry.URL)
}

// The repository the hub asks about and the reference the node composes are
// one constant, and the floor is the X.Y.Z the listing filter requires.
func TestTheSandboxImageConstantsAreWhatTheListingAssumes(t *testing.T) {
	t.Parallel()

	if want := "ghcr.io/svenandbits/distributed-sandbox"; protocol.SandboxImageRepository != want {
		t.Errorf("repository = %q, want %q", protocol.SandboxImageRepository, want)
	}
	if parts := strings.Split(protocol.SandboxImageFloor, "."); len(parts) != 3 {
		t.Errorf("floor = %q, want an X.Y.Z version", protocol.SandboxImageFloor)
	}
}
