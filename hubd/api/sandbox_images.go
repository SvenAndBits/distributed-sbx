package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

// Which versions of the combined default sandbox image a topic may be pinned
// to. The tag is the operator's choice at creation and the hub's to validate,
// so the list comes from the registry itself: every plain X.Y.Z tag of
// protocol.SandboxImageRepository at or above protocol.SandboxImageFloor, and
// which of them `latest` currently points at.
//
// The repository lives on ghcr.io and is private. The hub answers the tag
// list's bearer challenge with the stored exact-host ghcr.io credential, or
// anonymously when none is stored, which reaches only a public package. A
// refused or missing credential, or a registry that will not answer, is a
// named refusal and no list: a guessed list would pin a topic to a version
// that may not exist.

// sandboxImagesTTL is how long one answer is served from memory. The list only
// changes when a new image is published, and a create dialog asks for it on
// every open.
const sandboxImagesTTL = time.Hour

// sandboxTagPageLimit bounds how many pages of tags are followed. The registry
// pages the tag list, and a registry that kept handing out a next link would
// otherwise be an unbounded loop inside one request.
const sandboxTagPageLimit = 50

// sandboxManifestBodyMaxBytes bounds what is read from a manifest response.
// Nothing reads the body — the digest is a header — so this only drains it.
const sandboxManifestBodyMaxBytes = 4 << 10

// defaultImageHarnesses is the verified inventory for a pin in the combined
// image repository. The native publication check requires both baseline
// executables on each architecture. Extra programs require verification for
// the specific version, not a new wire name, a newer tag, or a change to latest.
func defaultImageHarnesses(version string) []string {
	tag, valid := parseSandboxVersion(version)
	floor, _ := parseSandboxVersion(protocol.SandboxImageFloor)
	// Caller validation: only selectable exact versions identify an image.
	if !valid || compareSandboxVersions(tag, floor) < 0 {
		return []string{}
	}
	return sandbox.BaselineImageHarnesses()
}

// errNoSandboxImageCredential is the named cause an operator can act on: the
// registry refused an anonymous read of the private repository, so without a
// stored credential there is no list.
var errNoSandboxImageCredential = errors.New("no credential is stored for the sandbox image registry")

// errSandboxRepositoryNotFound is a tag list answered with 404. ghcr.io
// answers a private package that the caller may not read the same way as a
// missing one.
var errSandboxRepositoryNotFound = errors.New("the registry found no readable sandbox image repository")

// errNoSandboxImageVersions is a registry that answered with nothing this
// release will boot. It is not an empty list: a topic cannot be created
// against it, and the cause has to say which floor rejected the tags.
var errNoSandboxImageVersions = errors.New("no image version at or above the floor")

// errNoCurrentSandboxImage is a repository whose `latest` matches none of the
// versioned tags. The current version is defined as the versioned tag `latest`
// resolves to, so there is no answer to give.
var errNoCurrentSandboxImage = errors.New("no versioned tag matches latest")

// sandboxImageCache holds the one-hour answer and the per-tag digests. A
// versioned tag is immutable once published, so a digest read once is the
// answer for as long as this hub runs; `latest` moves, and is never cached.
type sandboxImageCache struct {
	mu      sync.Mutex
	answer  protocol.SandboxImages
	at      time.Time
	digests map[string]string
}

// sandboxImages answers GET /api/sandbox/images.
func (a *API) sandboxImages(w http.ResponseWriter, r *http.Request) {
	answer, err := a.SandboxImageVersions(r.Context())
	if err != nil {
		a.log().Warn("could not list the sandbox image versions", "error", err)
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: sandboxImagesCause(err)})

		return
	}

	auth.WriteJSON(w, http.StatusOK, answer)
}

// sandboxImagesCause is the sentence the operator reads. Each one names what
// to do something about; none of them carries a registry endpoint or anything
// the credential touched.
func sandboxImagesCause(err error) string {
	host, _ := sandboxImageRegistry()
	switch {
	case errors.Is(err, errNoSandboxImageCredential):
		return "Add a " + host + " registry credential under Hub Settings: " +
			protocol.SandboxImageRepository + " is private and cannot be listed without one"
	case errors.Is(err, errRegistryUnauthorized):
		return host + " did not accept the stored credential for " + protocol.SandboxImageRepository +
			" — replace it under Hub Settings with a token that can read the package"
	case errors.Is(err, errSandboxRepositoryNotFound):
		return host + " has no repository " + protocol.SandboxImageRepository +
			" that the stored credential can read — replace it under Hub Settings with a token that can read the package"
	case errors.Is(err, errNoSandboxImageVersions):
		return fmt.Sprintf("%s has no published version at or above %s, which is the oldest this release boots",
			protocol.SandboxImageRepository, protocol.SandboxImageFloor)
	case errors.Is(err, errNoCurrentSandboxImage):
		return protocol.SandboxImageRepository + " has no versioned tag matching its latest tag, so there is no current version to pin to"
	default:
		return "could not list the published versions of " + protocol.SandboxImageRepository + " — " + host + " did not answer"
	}
}

// SandboxImageVersions is the cached answer, refreshed when it is older than
// sandboxImagesTTL. Create and reset validate an operator's chosen tag against
// exactly this list, so there is one source for the choice and the check.
func (a *API) SandboxImageVersions(ctx context.Context) (protocol.SandboxImages, error) {
	a.images.mu.Lock()
	fresh := a.images.answer.Current != "" && a.now().Sub(a.images.at) < sandboxImagesTTL
	answer := a.images.answer
	a.images.mu.Unlock()
	if fresh {
		return answer, nil
	}

	answer, err := a.listSandboxImages(ctx)
	if err != nil {
		return protocol.SandboxImages{}, err
	}

	a.images.mu.Lock()
	a.images.answer, a.images.at = answer, a.now()
	a.images.mu.Unlock()

	return answer, nil
}

// sandboxImageRegistry splits protocol.SandboxImageRepository into the
// registry host, which is also the key the credential is stored under, and the
// repository path the registry API names.
func sandboxImageRegistry() (host, repository string) {
	host, repository, _ = strings.Cut(protocol.SandboxImageRepository, "/")

	return host, repository
}

// listSandboxImages asks the registry: the repository's tags, filtered to the
// versions this release boots, and the one `latest` resolves to.
func (a *API) listSandboxImages(ctx context.Context) (protocol.SandboxImages, error) {
	host, repository := sandboxImageRegistry()
	username, token, stored, err := a.Store.RegistryCredential(ctx, host)
	if err != nil {
		return protocol.SandboxImages{}, fmt.Errorf("read the %s credential: %w", host, err)
	}

	ctx, cancel := context.WithTimeout(ctx, dhiValidationTimeout)
	defer cancel()

	origin, err := url.Parse(a.registryOrigin(host))
	if err != nil || origin.Scheme == "" || origin.Host == "" {
		return protocol.SandboxImages{}, fmt.Errorf("the %s registry origin is invalid", host)
	}

	answer, err := a.querySandboxImages(ctx, host, origin, repository, username, token)
	if !stored && (errors.Is(err, errRegistryUnauthorized) || errors.Is(err, errSandboxRepositoryNotFound)) {
		// The anonymous read was refused: the package is private, and the
		// operator's next step is storing a credential, not replacing one.
		return protocol.SandboxImages{}, errNoSandboxImageCredential
	}

	return answer, err
}

// querySandboxImages is the registry conversation behind listSandboxImages,
// with the stored credential or, when username and token are empty, none.
func (a *API) querySandboxImages(
	ctx context.Context, host string, origin *url.URL, repository, username, token string,
) (protocol.SandboxImages, error) {
	bearer, err := a.sandboxRepositoryBearer(ctx, host, origin, repository, username, token)
	if err != nil {
		return protocol.SandboxImages{}, err
	}

	tags, err := a.sandboxRepositoryTags(ctx, origin, repository, bearer)
	if err != nil {
		return protocol.SandboxImages{}, err
	}
	versions, err := selectableSandboxVersions(tags)
	if err != nil {
		return protocol.SandboxImages{}, err
	}
	if len(versions) == 0 {
		return protocol.SandboxImages{}, errNoSandboxImageVersions
	}

	// `latest` is a moving tag, so its digest is read every time the answer is
	// refreshed, and never cached.
	latest, err := a.sandboxManifestDigest(ctx, origin, repository, "latest", bearer)
	if err != nil {
		return protocol.SandboxImages{}, err
	}
	for _, version := range versions {
		digest, err := a.cachedSandboxManifestDigest(ctx, origin, repository, version, bearer)
		if err != nil {
			return protocol.SandboxImages{}, err
		}
		if digest == latest {
			harnesses := make(map[string][]protocol.Harness, len(versions))
			for _, v := range versions {
				harnesses[v] = harnessesOf(defaultImageHarnesses(v))
			}
			return protocol.SandboxImages{Current: version, Versions: versions, Harnesses: harnesses}, nil
		}
	}

	return protocol.SandboxImages{}, errNoCurrentSandboxImage
}

// sandboxRepositoryBearer answers the tag list's own challenge, so the token
// carries exactly the pull scope the registry asked for. An empty bearer is a
// registry that served the list unauthenticated.
func (a *API) sandboxRepositoryBearer(
	ctx context.Context, host string, origin *url.URL, repository, username, token string,
) (string, error) {
	endpoint := origin.JoinPath("v2", repository, "tags", "list").String()
	response, err := a.registryRequest(ctx, endpoint, "", "", "")
	if err != nil {
		return "", fmt.Errorf("list the tags of %s: %w", repository, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusOK {
		return "", nil
	}
	if response.StatusCode == http.StatusNotFound {
		return "", errSandboxRepositoryNotFound
	}
	if response.StatusCode != http.StatusUnauthorized {
		return "", fmt.Errorf("list the tags of %s: registry returned HTTP %d", repository, response.StatusCode)
	}

	realm, service, scope, err := registryPingChallenge(response.Header.Get("WWW-Authenticate"))
	if err != nil {
		return "", fmt.Errorf("list the tags of %s: %w", repository, err)
	}
	if !a.realmAllowed(host, origin, realm) {
		// The stored credential belongs to this host (and, for docker.io, its
		// pinned token service); a challenge pointing anywhere else is a place
		// it never goes.
		return "", fmt.Errorf("list the tags of %s: registry auth realm changed origin", repository)
	}
	if scope == "" {
		// A challenge that names no scope still has to yield a token that can
		// read this one repository, and nothing wider.
		scope = "repository:" + repository + ":pull"
	}
	query := realm.Query()
	if service != "" {
		query.Set("service", service)
	}
	query.Set("scope", scope)
	realm.RawQuery = query.Encode()

	authResponse, err := a.registryRequest(ctx, realm.String(), username, token, "")
	if err != nil {
		return "", fmt.Errorf("authorize against %s: %w", host, err)
	}
	defer func() { _ = authResponse.Body.Close() }()
	if authResponse.StatusCode == http.StatusUnauthorized || authResponse.StatusCode == http.StatusForbidden {
		return "", errRegistryUnauthorized
	}
	if authResponse.StatusCode != http.StatusOK {
		return "", fmt.Errorf("authorize against %s: registry returned HTTP %d", host, authResponse.StatusCode)
	}

	encoded, err := io.ReadAll(io.LimitReader(authResponse.Body, dhiTokenResponseMaxBytes+1))
	if err != nil || len(encoded) > dhiTokenResponseMaxBytes {
		return "", fmt.Errorf("authorize against %s: invalid registry response", host)
	}
	var answer struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(encoded, &answer); err != nil {
		return "", fmt.Errorf("authorize against %s: invalid registry response", host)
	}
	bearer := answer.Token
	if bearer == "" {
		bearer = answer.AccessToken
	}
	if bearer == "" {
		return "", fmt.Errorf("authorize against %s: registry returned no bearer token", host)
	}

	return bearer, nil
}

// sandboxRepositoryTags is every tag in the repository, following the
// registry's paging.
func (a *API) sandboxRepositoryTags(
	ctx context.Context, origin *url.URL, repository, bearer string,
) ([]string, error) {
	endpoint := origin.JoinPath("v2", repository, "tags", "list")
	endpoint.RawQuery = url.Values{"n": []string{"100"}}.Encode()

	tags := []string{}
	for page := 0; page < sandboxTagPageLimit; page++ {
		response, err := a.registryRequest(ctx, endpoint.String(), "", "", bearer)
		if err != nil {
			return nil, fmt.Errorf("list the tags of %s: %w", repository, err)
		}
		next, err := func() (*url.URL, error) {
			defer func() { _ = response.Body.Close() }()
			if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
				return nil, errRegistryUnauthorized
			}
			if response.StatusCode == http.StatusNotFound {
				return nil, errSandboxRepositoryNotFound
			}
			if response.StatusCode != http.StatusOK {
				return nil, fmt.Errorf("list the tags of %s: registry returned HTTP %d", repository, response.StatusCode)
			}
			encoded, err := io.ReadAll(io.LimitReader(response.Body, dhiTokenResponseMaxBytes+1))
			if err != nil || len(encoded) > dhiTokenResponseMaxBytes {
				return nil, fmt.Errorf("list the tags of %s: invalid registry response", repository)
			}
			var answer struct {
				Tags []string `json:"tags"`
			}
			if err := json.Unmarshal(encoded, &answer); err != nil {
				return nil, fmt.Errorf("list the tags of %s: invalid registry response", repository)
			}
			tags = append(tags, answer.Tags...)

			return nextTagPage(origin, response.Header.Get("Link"))
		}()
		if err != nil {
			return nil, err
		}
		if next == nil {
			return tags, nil
		}
		endpoint = next
	}

	return nil, fmt.Errorf("list the tags of %s: the registry paged past %d pages", repository, sandboxTagPageLimit)
}

// nextTagPage is the registry's Link header, resolved against the registry's
// own origin. A link that leaves that origin is not followed: the bearer rides
// on the request, and it belongs to this registry alone.
func nextTagPage(origin *url.URL, header string) (*url.URL, error) {
	for field := range strings.SplitSeq(header, ",") {
		target, parameters, ok := strings.Cut(strings.TrimSpace(field), ";")
		if !ok || !strings.Contains(parameters, `rel="next"`) {
			continue
		}
		reference, err := url.Parse(strings.Trim(strings.TrimSpace(target), "<>"))
		if err != nil {
			return nil, errors.New("the registry returned an invalid next-page link")
		}
		next := origin.ResolveReference(reference)
		if next.Scheme != origin.Scheme || next.Host != origin.Host {
			return nil, errors.New("the registry's next-page link changed origin")
		}

		return next, nil
	}

	return nil, nil
}

// cachedSandboxManifestDigest is sandboxManifestDigest for an immutable
// versioned tag: once a version's digest is known it cannot change, so the
// refresh an hour later asks the registry only about `latest`.
func (a *API) cachedSandboxManifestDigest(
	ctx context.Context, origin *url.URL, repository, tag, bearer string,
) (string, error) {
	a.images.mu.Lock()
	digest, known := a.images.digests[tag]
	a.images.mu.Unlock()
	if known {
		return digest, nil
	}

	digest, err := a.sandboxManifestDigest(ctx, origin, repository, tag, bearer)
	if err != nil {
		return "", err
	}

	a.images.mu.Lock()
	if a.images.digests == nil {
		a.images.digests = map[string]string{}
	}
	a.images.digests[tag] = digest
	a.images.mu.Unlock()

	return digest, nil
}

// sandboxManifestDigest resolves one tag to the digest of what it points at,
// from the header rather than by hashing a body — the request is a HEAD and
// downloads nothing.
func (a *API) sandboxManifestDigest(
	ctx context.Context, origin *url.URL, repository, tag, bearer string,
) (string, error) {
	endpoint := origin.JoinPath("v2", repository, "manifests", tag).String()
	response, err := a.registryCall(ctx, http.MethodHead, endpoint, "", "", bearer)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", tag, err)
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, sandboxManifestBodyMaxBytes))
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return "", errRegistryUnauthorized
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("resolve %s: registry returned HTTP %d", tag, response.StatusCode)
	}
	digest := response.Header.Get("Docker-Content-Digest")
	if digest == "" {
		return "", fmt.Errorf("resolve %s: the registry named no manifest digest", tag)
	}

	return digest, nil
}

// selectableSandboxVersions keeps the plain X.Y.Z tags at or above the floor,
// newest first. The per-architecture tags the publish workflow also pushes —
// X.Y.Z-amd64, X.Y.Z-arm64 — are not selectable: a topic boots the multi-arch
// index, and pinning one architecture would pin the machine too.
func selectableSandboxVersions(tags []string) ([]string, error) {
	floor, ok := parseSandboxVersion(protocol.SandboxImageFloor)
	if !ok {
		return nil, fmt.Errorf("the sandbox image floor %q is not an X.Y.Z version", protocol.SandboxImageFloor)
	}

	type version struct {
		tag    string
		number [3]int
	}
	kept := []version{}
	for _, tag := range tags {
		number, ok := parseSandboxVersion(tag)
		if !ok || compareSandboxVersions(number, floor) < 0 {
			continue
		}
		kept = append(kept, version{tag: tag, number: number})
	}
	// Descending: the newest version is what a create dialog offers first.
	for i := 1; i < len(kept); i++ {
		for j := i; j > 0 && compareSandboxVersions(kept[j].number, kept[j-1].number) > 0; j-- {
			kept[j], kept[j-1] = kept[j-1], kept[j]
		}
	}
	versions := make([]string, 0, len(kept))
	for _, entry := range kept {
		versions = append(versions, entry.tag)
	}

	return versions, nil
}

// parseSandboxVersion accepts exactly three dot-separated decimal components
// and nothing else — no prefix, no suffix, no pre-release.
func parseSandboxVersion(tag string) ([3]int, bool) {
	parts := strings.Split(tag, ".")
	if len(parts) != 3 {
		return [3]int{}, false
	}
	var number [3]int
	for i, part := range parts {
		if part == "" || strings.TrimLeft(part, "0123456789") != "" {
			return [3]int{}, false
		}
		value, err := strconv.Atoi(part)
		if err != nil || value < 0 {
			return [3]int{}, false
		}
		number[i] = value
	}

	return number, true
}

func compareSandboxVersions(left, right [3]int) int {
	for i := range left {
		if left[i] != right[i] {
			if left[i] < right[i] {
				return -1
			}

			return 1
		}
	}

	return 0
}
