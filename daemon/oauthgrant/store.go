// Package oauthgrant exposes catalog-configured OAuth grants to the sandbox runtime.
package oauthgrant

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// ErrConflict means the authoritative credential payload changed since it was loaded.
var ErrConflict = errors.New("oauth grant generation conflict")

// errNoGrantDocument and errNoGrantObject are the two spellings of the same
// state: nobody has logged this file-backed service in on this node yet.
// Native OpenCode credentials use the SQLite binding path instead.
//
// Every caller translates both into the zero grant at generation 0, which is
// what a first login inside a guest starts from: source.commit reads
// generation 0 as "create the object" and every later commit carries the
// file's own generation, so a guest can install a login where there was none
// and can never replace one that is there.
//
// A document that is there and cannot be read — malformed JSON, an object that
// is not an object, no token under a mapped key — stays an error, which is
// open problem 14's malformed source.
var (
	errNoGrantDocument = errors.New("oauth credential file does not exist")
	errNoGrantObject   = errors.New("oauth credential file has no configured grant object")
)

// notLoggedIn is that state under either spelling.
func notLoggedIn(err error) bool {
	return errors.Is(err, errNoGrantDocument) || errors.Is(err, errNoGrantObject)
}

// Grant is one version of an OAuth grant.
type Grant struct {
	Access     string
	Refresh    string
	Generation uint64
}

type source struct {
	native  *nativeClaudeSource
	sqlite  *sqliteSource
	service string
	// carry is the catalog's allowlist of the object's other fields that may
	// reach a guest. See Store.Siblings.
	carry   []string
	path    string
	object  string
	access  string
	refresh string
	expires string
	// scopes is the field the created document records the login's granted
	// scopes in. Empty is a grant whose catalog entry names none.
	scopes string
	mu     *sync.Mutex
}

// Store reads and updates authoritative host credentials named by the service catalog.
// File replacement is atomic; native updates compare payloads but are not payload CAS.
// The supplied home is the node service account's home, not the calling process's runtime.
type Store struct {
	mu sync.RWMutex
	// Notify observes native credential operations used outside broker requests,
	// including sandbox seed preparation. Set before serving. Keys are the same
	// operation/profile conditions used by Broker.Notify; no read clears a write.
	Notify func(key, service string, err error)
	// PersistOpenCodeBinding records first-login custody after native creation.
	// Set before serving. A persistence failure is returned without replaying login.
	PersistOpenCodeBinding func(string, OpenCodeBinding) error
	// ResolveOpenCodeDatabase names the node's native OpenCode store.
	ResolveOpenCodeDatabase func(context.Context) (string, error)
	// ReadOpenCodeBinding reads topic/environment custody, scoped by full grant ID.
	ReadOpenCodeBinding func(context.Context, string) (OpenCodeBinding, bool, error)
	// RetireOpenCodeCustody removes only environment metadata, after VM shutdown.
	RetireOpenCodeCustody func(string) error
	sources               map[string]*source
	// shapes is each grant's catalogued sentinel shape, kept here because the
	// broker answers a grant id and has no other way back to the catalog entry
	// that configured it.
	shapes map[string]string
}

// NewStore constructs a store from configured catalog grants. Entries without a source
// are not grants the broker can address.
//
// keychain is the native Claude credential store for catalog sources that name
// one. Only the daemon's own wiring passes the real claudecredentials.Keychain.
// Nil selects the catalog's file source on every platform, as on Linux, so a
// caller can never reach the operator's login Keychain by default.
func NewStore(catalog *sandbox.Catalog, home string, keychain ClaudeKeychain) (*Store, error) {
	if catalog == nil {
		return nil, errors.New("oauth grant store: no service catalog")
	}
	if !filepath.IsAbs(home) {
		return nil, errors.New("oauth grant store: service account home is not absolute")
	}

	store := &Store{sources: make(map[string]*source), shapes: make(map[string]string)}
	locks := make(map[string]*sync.Mutex)
	for id, service := range catalog.Services {
		if service.OAuth == nil || service.OAuth.Source == nil {
			continue
		}
		mapping := service.OAuth.Source
		path, err := resolveHome(mapping.Path, home)
		if err != nil {
			return nil, fmt.Errorf("oauth grant %q source: %w", id, err)
		}
		lock := locks[path]
		if lock == nil {
			lock = &sync.Mutex{}
			locks[path] = lock
		}
		store.sources[id] = &source{
			service: id, carry: mapping.Carry, path: path, object: mapping.Object, access: mapping.Access, refresh: mapping.Refresh, expires: mapping.Expires, scopes: mapping.Scopes, mu: lock,
		}
		if mapping.Native == "claude-code" && runtime.GOOS == "darwin" && keychain != nil {
			account, err := user.Current()
			if err != nil {
				return nil, errors.New("resolve Claude Keychain account")
			}
			profile, err := claudecredentials.ResolveProfile(home, os.Environ(), account.Username)
			if err != nil {
				return nil, fmt.Errorf("resolve native Claude profile: %w", err)
			}
			store.sources[id].native = &nativeClaudeSource{keychain: keychain, profile: profile}
		}
		store.shapes[id] = service.OAuth.SentinelShape()
	}
	return store, nil
}

func resolveHome(path, home string) (string, error) {
	switch {
	case path == "~":
		return home, nil
	case strings.HasPrefix(path, "~/"):
		return filepath.Join(home, strings.TrimPrefix(path, "~/")), nil
	case strings.HasPrefix(path, "~"):
		return "", errors.New("only ~/ paths resolve against the service account home")
	case filepath.IsAbs(path):
		return filepath.Clean(path), nil
	default:
		return "", errors.New("credential path must be absolute or start with ~/")
	}
}

// Load reads the current authoritative grant, and answers the zero grant at
// generation 0 when nobody has logged this service in yet — see source.load.
func (s *Store) Load(ctx context.Context, id string) (grant Grant, err error) {
	source, err := s.lookup(id)
	if err != nil {
		return Grant{}, err
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	defer func() { s.observeNative(source, "grant-unavailable:", err) }()
	return source.load(ctx)
}

// Commit replaces mapped token fields when expectedGeneration is still current.
// File sources may create their document at generation 0. Native Claude requires
// initialized storage, and generation 0 creates only its absent grant object.
//
// scope is the token endpoint's own `scope` string, empty when the response
// carried none.
func (s *Store) Commit(ctx context.Context, id string, expectedGeneration uint64, access, refresh string, expiresAt *uint64, scope string) (grant Grant, err error) {
	source, err := s.lookup(id)
	if err != nil {
		return Grant{}, err
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	defer func() {
		// A refused generation did not attempt an update and says nothing about
		// the outstanding write-permission condition.
		if !errors.Is(err, ErrConflict) {
			s.observeNative(source, "grant-write-failed:", err)
		}
	}()
	return source.commit(ctx, expectedGeneration, access, refresh, expiresAt, scope)
}

// commit writes the mapped token fields, creating the document and the object
// when nobody has logged this service in yet.
//
// Generation 0 is what makes the create safe. read answers 0 only for an
// absent document or an absent object; a document that holds the object
// answers the hash of its bytes, so a guest that was handed the empty grant
// commits over nothing and conflicts with any login that appeared while it was
// signing in. The one document that would escape that is one whose SHA-256
// begins with eight zero bytes, which is 2^-64 and not worth a branch — but it
// is the assumption, so it is written down rather than implied.
//
// What this is not: protection from a guest that was handed a live grant. The
// runtime commits every token-endpoint response through this one path, an
// authorization_code exchange included, so a guest holding a lease at the
// document's own generation writes its tokens over what is there — the
// rotation path, unchanged, and the reason a sandboxed topic's harness shares
// the node's login rather than having one of its own.
func (source *source) commit(ctx context.Context, expectedGeneration uint64, access, refresh string, expiresAt *uint64, scope string) (Grant, error) {
	if source.native != nil {
		return source.commitNative(expectedGeneration, access, refresh, expiresAt, scope)
	}
	if source.sqlite != nil {
		return source.sqlite.commit(ctx, expectedGeneration, access, refresh, expiresAt, scope)
	}
	current, _, document, err := source.read()
	// Captured here rather than read back later: json.MarshalIndent below
	// assigns to this same err, so by then it says nothing about the document
	// that was on disk.
	noDocument := errors.Is(err, errNoGrantDocument)
	creating := notLoggedIn(err)
	if err != nil && !creating {
		return Grant{}, err
	}
	if current.Generation != expectedGeneration {
		return Grant{}, ErrConflict
	}
	object, held := document[source.object].(map[string]any)
	if !held {
		object = map[string]any{}
		document[source.object] = object
	}
	object[source.access] = access
	object[source.refresh] = refresh
	if source.expires != "" && expiresAt != nil {
		object[source.expires] = *expiresAt
	}
	// The scopes the login was granted, split into the array the harness's own
	// document holds. Claude Code refuses a credential object without them —
	// tokens and an expiry alone read as "not logged in" — so a document this
	// commit creates from a first login inside a guest would seed every later
	// topic with an object nobody can sign in from.
	//
	// Written only into an object that does not already hold the field: never
	// overwritten, never cleared. A refresh response carries `scope` only when
	// the granted scope differs from the one asked for (RFC 6749 §5.1), so a
	// commit without one says nothing about the grant's scopes, and clearing
	// the field on such a commit would undo the login on its first refresh.
	// One that already holds scopes has the harness's own, which is at least
	// as good as the token endpoint's — and the create path reaches this with
	// an empty object, so the one rule covers both.
	//
	// strings.Fields is the RFC's `1*SP`-separated scope-token list: for a
	// conforming response it is a split on single spaces, and a run of them or
	// stray padding collapses rather than becoming an empty scope.
	if source.scopes != "" && scope != "" {
		if _, held := object[source.scopes]; !held {
			object[source.scopes] = strings.Fields(scope)
		}
	}
	updated, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return Grant{}, errors.New("encode oauth credential file")
	}
	updated = append(updated, '\n')
	if creating {
		// The service account's own credential directory, which nothing else
		// creates: a node whose operator has never run the harness on the host
		// has no ~/.claude at all, and atomicWrite writes its temporary file
		// into that directory.
		if err := os.MkdirAll(filepath.Dir(source.path), 0o700); err != nil {
			return Grant{}, fmt.Errorf("create oauth credential directory: %w", err)
		}
		what := "grant object"
		if noDocument {
			what = "document"
		}
		slog.Info("creating a host OAuth credential "+what+" from a login inside a sandbox",
			"service", source.service, "path", source.path)
	}
	// source.mu serializes every sandbox refresh through this broker. An external
	// process may independently replace the same valid credential file; that
	// uncoordinated last-writer-wins case is intentionally not locked.
	if err := atomicWrite(source.path, updated); err != nil {
		return Grant{}, fmt.Errorf("write oauth credential file: %w", err)
	}
	return Grant{Access: access, Refresh: refresh, Generation: generation(updated)}, nil
}

// Expiry is the grant's current expiry as the host document holds it, in
// milliseconds since the epoch.
//
// It exists for the seeds: a guest container that keeps an expiry needs the
// host's, and the sentinels the seed carries say nothing about when the real
// token dies. No credential crosses this seam — the expiry is a date, and the
// tokens beside it stay in the file.
//
// The three answers are deliberately different things:
//
//   - No document on disk, or a document with no object for this service, is
//     (0, nil). Nobody has logged this service in yet, and that is a state the
//     design has a plan for rather than a fault: SBX-11.2's in-VM first login
//     is what creates it. Failing here would foreclose it.
//   - A document whose object is there and cannot be read — malformed JSON, no
//     token under the mapped key — is an error. The caller fails the topic's
//     preparation and names the service, which is what open problem 14 asked
//     for: a malformed host source used to pass preparation and surface as a
//     guest that could not authenticate.
//   - A readable document with no usable number under the mapped key, or a
//     service the catalog maps no expiry field for, is (0, nil). Zero is a date
//     in the past, so a container that reads it asks the broker rather than
//     trusting a sentinel it cannot date.
//
// The document is read whichever of those the catalog asks for, so every OAuth
// grant's source is checked at preparation and not only the ones that map an
// expiry.
// Native Claude's missing item is a setup error, not an absent file. Only an
// initialized native item without a grant answers (0, nil).
func (s *Store) Expiry(ctx context.Context, id string) (expiry uint64, err error) {
	source, err := s.lookup(id)
	if err != nil {
		return 0, err
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	defer func() { s.observeNative(source, "grant-unavailable:", err) }()
	if source.sqlite != nil {
		_, oauth, err := source.sqlite.read(ctx)
		return uint64(oauth.Expires), err
	}

	_, _, document, err := source.read()
	if notLoggedIn(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if source.expires == "" {
		return 0, nil
	}
	// read() has already asserted the grant object, so this chain cannot panic
	// on the object; the value under the expiry key is whatever the operator's
	// file holds. The document was decoded by encoding/json, so every number in
	// it is a float64, and the bound below is what keeps a negative one — a
	// clock that ran backwards, a hand-edited file — from wrapping into an
	// enormous uint64 that reads as an expiry centuries away.
	value, ok := document[source.object].(map[string]any)[source.expires].(float64)
	if !ok || value <= 0 {
		return 0, nil
	}
	return uint64(value), nil
}

// Shape is the sentinel shape the catalog gave this grant. An id the store does
// not know answers the empty string, which is not TokenShapeJWT and so mints an
// opaque sentinel — the right answer for a grant with nothing to mirror.
func (s *Store) Shape(id string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.shapes[id]
}

// Current is the authoritative grant when there is a document to read it from.
// An absent document, or one holding no object for this service, answers
// (Grant{}, false, nil): that is a node whose operator has not logged this
// service in yet, the state SBX-11.2's in-VM first login exists to create, and
// it is not a fault — the same distinction Expiry draws and for the same
// reason. A document whose object is there and cannot be read is an
// error, as it is there.
// A missing native Claude item is instead a setup error; initialized native
// storage without a grant answers (Grant{}, false, nil).
func (s *Store) Current(ctx context.Context, id string) (grant Grant, present bool, err error) {
	source, err := s.lookup(id)
	if err != nil {
		return Grant{}, false, err
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	defer func() { s.observeNative(source, "grant-unavailable:", err) }()
	if source.sqlite != nil {
		grant, err := source.load(ctx)
		return grant, grant.Generation != 0, err
	}
	grant, _, _, err = source.read()
	if notLoggedIn(err) {
		return Grant{}, false, nil
	}
	if err != nil {
		return Grant{}, false, err
	}
	return grant, true, nil
}

// Siblings are the host object's fields the catalog's `source.carry` names:
// the rest of the login the harness itself wrote — Claude Code's own document
// on 2026-09-08 holds `scopes`, `subscriptionType`, `rateLimitTier` and
// `refreshTokenExpiresAt` beside its two tokens.
//
// They exist so a guest is seeded with the login the harness wrote and not
// with two sentinels and a date. An absent document, or one with no object for
// this service, has none; a document that is there and cannot be read is the
// error it is everywhere else.
//
// **An allowlist, not the object minus its mapped keys.** Copying whatever the
// object holds would put on the guest's disk — and, because prepare.go writes
// the seeded document through a guest shell, in its process table — any other
// credential a provider decided to write there: an API key, a session cookie,
// a device secret. Nothing here can tell such a value from an account fact, so
// nothing here should be the one to decide. A field the catalog does not name
// stays on the node, whatever appears beside it, and a provider that adds one
// costs a catalog line rather than a leak.
//
// holdsSecret is the second line, and it covers what a list of names cannot: a
// provider that writes the same token twice, once under the mapped key and
// once under a name that is on the list. A carried field holding either token
// verbatim, anywhere inside it and at any depth, is dropped rather than
// seeded, which is what SBX-11.5 forbids reaching the guest. Verbatim is the
// limit: a base64- or percent-encoded copy of the same token reads as an
// ordinary string here and would be carried if it were named.
func (s *Store) Siblings(ctx context.Context, id string) (siblings map[string]any, err error) {
	source, err := s.lookup(id)
	if err != nil {
		return nil, err
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	defer func() { s.observeNative(source, "grant-unavailable:", err) }()
	if source.sqlite != nil {
		return source.sqlite.siblings(ctx, source.carry)
	}
	grant, _, document, err := source.read()
	if notLoggedIn(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	object := document[source.object].(map[string]any)
	siblings = make(map[string]any, len(source.carry))
	for _, key := range source.carry {
		value, held := object[key]
		if !held {
			// A name the catalog carries and this login does not hold. Every
			// list is written for one document's shape and read against the
			// document an operator's own harness wrote, which may predate a
			// field or be a plan the provider does not offer them.
			continue
		}
		if holdsSecret(value, grant.Access, grant.Refresh) {
			slog.Warn("dropping a carried host OAuth field that repeats the grant's own token",
				"service", source.service, "field", key)
			continue
		}
		siblings[key] = value
	}
	return siblings, nil
}

// holdsSecret reports whether a decoded JSON value carries either token, at any
// depth and anywhere inside a string — a cached `Bearer <token>` header or a
// URL with the token in its query is the same secret on the guest's disk as the
// bare value. Empty tokens match nothing: a node nobody has logged in has no
// secret for a field to repeat.
func holdsSecret(value any, access, refresh string) bool {
	switch typed := value.(type) {
	case string:
		return (access != "" && strings.Contains(typed, access)) ||
			(refresh != "" && strings.Contains(typed, refresh))
	case map[string]any:
		for _, inner := range typed {
			if holdsSecret(inner, access, refresh) {
				return true
			}
		}
	case []any:
		for _, inner := range typed {
			if holdsSecret(inner, access, refresh) {
				return true
			}
		}
	}
	return false
}

func (s *Store) lookup(id string) (*source, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	source, ok := s.sources[id]
	if !ok {
		return nil, fmt.Errorf("oauth grant %q is not configured", id)
	}
	return source, nil
}

// load is the broker's read: the zero grant at generation 0 when nobody has
// logged this service in, so a guest that is about to log in gets an answer it
// can carry into a commit rather than `grant_unavailable` and a dropped TLS
// connection.
func (s *source) load(ctx context.Context) (Grant, error) {
	if s.sqlite != nil {
		credential, oauth, err := s.sqlite.read(ctx)
		if err != nil {
			return Grant{}, err
		}
		if credential.ID == "" {
			return Grant{}, nil
		}
		return sqliteGrant(credential, oauth), nil
	}
	grant, _, _, err := s.read()
	if notLoggedIn(err) {
		return Grant{}, nil
	}
	return grant, err
}

// read returns the grant, the file's bytes and the decoded document.
//
// For the two not-logged-in states it returns the zero grant — generation 0 —
// beside errNoGrantDocument or errNoGrantObject, with a document commit can
// build on: an empty one when the file is absent, the operator's own when the
// file is there and holds no object for this service.
func (s *source) read() (Grant, []byte, map[string]any, error) {
	if s.native != nil {
		item, err := s.native.read()
		if err != nil {
			return Grant{}, nil, nil, err
		}
		return s.decodeNative(item.Payload())
	}
	body, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return Grant{}, nil, map[string]any{}, errNoGrantDocument
	}
	if err != nil {
		return Grant{}, nil, nil, fmt.Errorf("read oauth credential file: %w", err)
	}
	return s.decode(body)
}

func (s *source) decode(body []byte) (Grant, []byte, map[string]any, error) {
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		return Grant{}, nil, nil, errors.New("oauth credential file is malformed JSON")
	}
	if document == nil {
		// A file holding the JSON literal `null` decodes to a nil map. It says
		// nothing about any service, so it reads as nobody having logged in,
		// and commit gets a map it can write into rather than a nil one.
		document = map[string]any{}
	}
	// Absent and unusable are two different answers. A document with no key for
	// this service is a login nobody has done; a key that is there and is not
	// an object is a document that says something about this service and cannot
	// be read, which is open problem 14's malformed source and stays an error.
	value, present := document[s.object]
	if !present || value == nil {
		return Grant{}, nil, document, errNoGrantObject
	}
	object, ok := value.(map[string]any)
	if !ok {
		return Grant{}, nil, nil, errors.New("oauth credential file's grant object is not an object")
	}
	access, ok := object[s.access].(string)
	if !ok {
		return Grant{}, nil, nil, errors.New("oauth credential file has no configured access token")
	}
	refresh, ok := object[s.refresh].(string)
	if !ok {
		return Grant{}, nil, nil, errors.New("oauth credential file has no configured refresh token")
	}
	return Grant{Access: access, Refresh: refresh, Generation: generation(body)}, body, document, nil
}

func generation(body []byte) uint64 {
	sum := sha256.Sum256(body)
	return binary.BigEndian.Uint64(sum[:8])
}

func atomicWrite(path string, body []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".oauth-grant-*")
	if err != nil {
		return fmt.Errorf("create temporary credential file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) //nolint:errcheck // rename removes it on success

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close() //nolint:errcheck // the chmod error is primary
		return fmt.Errorf("secure temporary credential file: %w", err)
	}
	if _, err := tmp.Write(body); err != nil {
		tmp.Close() //nolint:errcheck // the write error is primary
		return fmt.Errorf("write temporary credential file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close() //nolint:errcheck // the sync error is primary
		return fmt.Errorf("sync temporary credential file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary credential file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace credential file: %w", err)
	}
	directory, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open credential directory: %w", err)
	}
	defer directory.Close() //nolint:errcheck // Sync reports persistence failures
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync credential directory: %w", err)
	}
	return nil
}
