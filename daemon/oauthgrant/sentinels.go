package oauthgrant

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

const SentinelFileName = "oauth-sentinels.json"

// MaxSentinelBytes is the longest sentinel the fork runtime accepts, and it is
// enforced on this side too: a sentinel over the bound is refused at boot, and
// a boot refused for a reason only the runtime knows is a boot nobody here can
// explain. A JWT-shaped sentinel is as long as the token whose claims it
// mirrors, which is what makes the bound reachable at all — the opaque ones are
// 50 bytes.
const MaxSentinelBytes = 8192

// Sentinels are stable, non-secret stand-ins for one topic's OAuth grant.
type Sentinels struct {
	Access  string `json:"access"`
	Refresh string `json:"refresh"`
}

// SentinelStore persists placeholders, never OAuth credentials.
//
// An opaque placeholder is random and says nothing about the token it stands
// for. A JWT-shaped one carries the real token's header and payload verbatim,
// because a client that decodes its access token to find the account it is
// signed in as needs those claims to be true — so this file holds claims for a
// `tokenShape: jwt` service. It never holds a signature that verifies, and a
// sentinel is not a credential anywhere: it is refused by the provider and
// substituted away by the proxy before it could be sent.
type SentinelStore struct {
	path string
	mu   sync.Mutex
}

func NewSentinelStore(stateDir string) (*SentinelStore, error) {
	if !filepath.IsAbs(stateDir) {
		return nil, errors.New("oauth sentinel store: state directory is not absolute")
	}
	return &SentinelStore{path: filepath.Join(stateDir, SentinelFileName)}, nil
}

// GrantIDs returns persisted environment/service identities, never placeholders.
// Startup uses these to refuse missing native custody instead of selecting anew.
func (s *SentinelStore) GrantIDs() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.read()
	if err != nil {
		return nil, err
	}
	var ids []string
	for resource, services := range all {
		for service := range services {
			ids = append(ids, sandbox.GrantID(resource, service))
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// For returns the placeholders standing in for one topic's grant of one
// service, minting and persisting them when the file has none.
//
// An opaque pair is minted once and kept: it says nothing about the token, so
// no rotation can make it wrong, which is the decided "sentinels are stable
// across rotations". A JWT-shaped pair says something — the claims — so it is
// re-minted whenever those claims stop matching the grant it stands for.
// Passing the zero Grant mints opaque whatever the shape asks for, which is the
// honest answer on a node whose operator has not logged in yet: there are no
// claims to mirror.
func (s *SentinelStore) For(topic, service, shape string, grant Grant) (Sentinels, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	all, err := s.read()
	if err != nil {
		return Sentinels{}, err
	}
	if services := all[topic]; services != nil {
		if found, ok := services[service]; ok {
			if found.Access == "" || found.Refresh == "" {
				return Sentinels{}, errors.New("oauth sentinel file has an empty sentinel")
			}
			if !stale(found, shape, grant) {
				return found, nil
			}
		}
	}

	minted, err := mint(shape, grant)
	if err != nil {
		return Sentinels{}, err
	}
	if all[topic] == nil {
		all[topic] = map[string]Sentinels{}
	}
	all[topic][service] = minted
	if err := s.write(all); err != nil {
		return Sentinels{}, err
	}
	return minted, nil
}

// Held is every placeholder this topic currently holds, across all its
// services. It mints nothing and persists nothing: it exists so a secret minted
// mid-session can be given a sentinel that overlaps none of them, which is a
// rule the runtime enforces across every grant of one sandbox rather than
// within one.
func (s *SentinelStore) Held(topic string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	all, err := s.read()
	if err != nil {
		return nil, err
	}
	var held []string
	for _, service := range slices.Sorted(maps.Keys(all[topic])) {
		found := all[topic][service]
		held = append(held, found.Access, found.Refresh)
	}
	return held, nil
}

// Delete removes every placeholder belonging to a deleted topic.
func (s *SentinelStore) Delete(topic string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	all, err := s.read()
	if err != nil {
		return err
	}
	if _, ok := all[topic]; !ok {
		return nil
	}
	delete(all, topic)
	return s.write(all)
}

func (s *SentinelStore) read() (map[string]map[string]Sentinels, error) {
	all := map[string]map[string]Sentinels{}
	body, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return all, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read oauth sentinel file: %w", err)
	}
	if err := json.Unmarshal(body, &all); err != nil {
		return nil, errors.New("oauth sentinel file is malformed JSON")
	}
	return all, nil
}

func (s *SentinelStore) write(all map[string]map[string]Sentinels) error {
	encoded, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return errors.New("encode oauth sentinel file")
	}
	if err := atomicWrite(s.path, append(encoded, '\n')); err != nil {
		return fmt.Errorf("write oauth sentinel file: %w", err)
	}
	return nil
}

// stale reports whether a stored pair no longer stands for this grant. Only a
// JWT-shaped sentinel can go stale, and it does so exactly when the claims it
// copied are not the claims the current token carries — a client reading `exp`
// out of a sentinel minted for last week's token would refresh forever.
func stale(found Sentinels, shape string, grant Grant) bool {
	if shape != sandbox.TokenShapeJWT {
		return false
	}
	return !mirrors(found.Access, grant.Access) || !mirrors(found.Refresh, grant.Refresh)
}

func mirrors(sentinel, token string) bool {
	claims, _, why := jwtClaims(token)
	if why != "" {
		// Nothing to mirror: the sentinel standing here is opaque by fallback,
		// and an opaque sentinel is never stale.
		return true
	}
	return strings.HasPrefix(sentinel, claims+".")
}

// mint makes one pair. The two are always different values, which the runtime
// requires: it substitutes on exact bytes, and one string standing for both
// tokens would make every refresh ambiguous.
func mint(shape string, grant Grant) (Sentinels, error) {
	access, err := mintOne(shape, grant.Access, "access", grant)
	if err != nil {
		return Sentinels{}, err
	}
	refresh, err := mintOne(shape, grant.Refresh, "refresh", grant)
	if err != nil {
		return Sentinels{}, err
	}
	if access == refresh {
		// Both halves carry 32 random bytes, so this cannot happen — an opaque
		// pair differs by its role prefix as well. It is asserted rather than
		// assumed because the runtime refuses a pair that is one value, and a
		// boot refused for a reason only the runtime knows is a boot nobody
		// here can explain.
		return Sentinels{}, errors.New("mint oauth sentinels: the pair is one value")
	}
	return Sentinels{Access: access, Refresh: refresh}, nil
}

func mintOne(shape, token, role string, grant Grant) (string, error) {
	if shape == sandbox.TokenShapeJWT {
		claims, signature, why := jwtClaims(token)
		if why == "" {
			forged, err := forgeSignature(signature)
			if err != nil {
				return "", err
			}
			sentinel := claims + "." + forged
			// The runtime refuses a sentinel that is a token it has seen: it is
			// written into the one response body that is not scrubbed
			// afterwards, so a sentinel that were the real value would be the
			// real value reaching the guest. 32 random bytes make this
			// unreachable; it is checked because the consequence of being wrong
			// is the leak this whole mechanism exists to prevent.
			if sentinel != grant.Access && sentinel != grant.Refresh {
				return sentinel, nil
			}
			why = "the forged signature reproduced the real token"
		}
		slog.Debug("minting an opaque OAuth sentinel for a jwt service",
			"role", role, "reason", why)
	}
	return randomSentinel(role)
}

// jwtClaims splits a token into the part a JWT sentinel copies verbatim —
// `<header>.<payload>` — and the signature it replaces. A non-empty `why` means
// no JWT sentinel can be minted for it and an opaque one stands there instead.
//
// This is the one predicate both the mint and the staleness check ask, and it
// has to be: an opaque sentinel standing in for a token this refuses carries no
// claims to compare, so a staleness check that asked a different question would
// find it stale on every call and re-mint for ever — rewriting the sentinel
// file per request and reporting a pair the guest was never seeded with.
//
// The reason is named rather than guessed at, so the debug line says which of
// the several ways the token was not a JWT this can mirror.
func jwtClaims(token string) (claims, signature, why string) {
	if token == "" {
		return "", "", "the grant holds no token"
	}
	header, rest, ok := strings.Cut(token, ".")
	if !ok {
		return "", "", "the token is not three dot-separated segments"
	}
	payload, signature, ok := strings.Cut(rest, ".")
	if !ok {
		return "", "", "the token is not three dot-separated segments"
	}
	if strings.Contains(signature, ".") {
		return "", "", "the token is not three dot-separated segments"
	}
	for _, segment := range []struct{ name, value string }{{"header", header}, {"payload", payload}} {
		raw, err := base64.RawURLEncoding.DecodeString(segment.value)
		if err != nil {
			return "", "", "the token's " + segment.name + " is not base64url"
		}
		var object map[string]any
		if err := json.Unmarshal(raw, &object); err != nil {
			return "", "", "the token's " + segment.name + " is not a JSON object"
		}
	}
	claims = header + "." + payload
	// The bound is on the sentinel this would assemble, not on the token. The
	// forged signature is not the real one's length — forgedSize clamps it —
	// so measuring the real signature would pass a token whose sentinel then
	// came out over the bound, which the runtime refuses at boot. The forged
	// length is a function of the real one alone, so this is the assembled
	// length exactly rather than an estimate of it.
	if len(claims)+1+base64.RawURLEncoding.EncodedLen(forgedSize(signature)) > MaxSentinelBytes {
		return "", "", "the token's claims are longer than a sentinel may be"
	}
	return claims, signature, ""
}

// forgeSignature returns random base64url of the same length as the signature
// it replaces, so a client that checks the shape of what it holds — three
// segments, a signature that looks like one — sees what it expects and a
// verifier sees a signature that does not verify.
func forgeSignature(signature string) (string, error) {
	raw := make([]byte, forgedSize(signature))
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate an oauth sentinel signature: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// forgedSize is how many random bytes stand in for a signature of this length:
// the real one's, held short enough to stay a signature and long enough that
// nothing collides. A provider that signs with 32 bytes and one that signs with
// 256 both get a forgery the same length as the real thing; only the extremes
// are clamped, and jwtClaims measures the result rather than the original
// because of it.
func forgedSize(signature string) int {
	return min(max(base64.RawURLEncoding.DecodedLen(len(signature)), 32), 512)
}

func randomSentinel(role string) (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("generate oauth %s sentinel: %w", role, err)
	}
	return "DISTRIBUTED_OAUTH_" + role + "_" + hex.EncodeToString(random[:]), nil
}
