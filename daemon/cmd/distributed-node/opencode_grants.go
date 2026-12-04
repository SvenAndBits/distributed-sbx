package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodeserver"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const (
	openCodeCustodyVersion = 1
	openCodeCustodyFile    = "opencode-grants.json"
)

type openCodeCustodyEntry struct {
	Binding oauthgrant.OpenCodeBinding `json:"binding"`
	Shape   string                     `json:"shape"`
}

type openCodeCustodyDocument struct {
	Version int                             `json:"version"`
	Entries map[string]openCodeCustodyEntry `json:"entries"`
}

// This is node-held environment custody, not a credential store. The mutex is
// independent of Node and grant lease locks; callbacks never call into either.
type openCodeGrantCustody struct {
	mu      sync.Mutex
	path    string
	catalog *sandbox.Catalog
	entries map[string]openCodeCustodyEntry
	retired map[string]bool
	env     []string
}

// newOpenCodeGrantStore restores native bindings before any broker can listen.
// The supplied environment identifies the node account's normal native service.
// keychain is the native Claude store; serve passes the real one, tests pass nil.
func newOpenCodeGrantStore(ctx context.Context, stateDir, accountHome string, catalog *sandbox.Catalog, env []string, keychain oauthgrant.ClaudeKeychain) (*oauthgrant.Store, error) {
	grants, err := oauthgrant.NewStore(catalog, accountHome, keychain)
	if err != nil {
		return nil, fmt.Errorf("create OAuth grant store: %w", err)
	}
	env = slices.Clone(env)
	hasHome := false
	for _, variable := range env {
		if strings.HasPrefix(variable, "HOME=") {
			hasHome = strings.TrimPrefix(variable, "HOME=") != ""
		}
	}
	if !hasHome {
		env = append(env, "HOME="+accountHome)
	}
	custody := &openCodeGrantCustody{path: filepath.Join(stateDir, openCodeCustodyFile), catalog: catalog, entries: map[string]openCodeCustodyEntry{}, retired: map[string]bool{}, env: env}
	if err := custody.load(); err != nil {
		return nil, err
	}
	sentinelStore, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		return nil, fmt.Errorf("open OAuth sentinel store: %w", err)
	}
	identities, err := sentinelStore.GrantIDs()
	if err != nil {
		return nil, fmt.Errorf("read prepared OAuth grant identities: %w", err)
	}
	for _, id := range identities {
		_, service, _ := sandbox.SplitGrantID(id)
		definition, known := catalog.Services[service]
		if known && definition.OAuth != nil && definition.OAuth.OpenCode != nil {
			if _, held := custody.entries[id]; !held {
				return nil, errors.New("prepared OpenCode environment has no credential custody; restore custody or recreate the environment")
			}
		}
	}
	grants.ResolveOpenCodeDatabase = custody.resolve
	grants.ReadOpenCodeBinding = custody.read
	grants.PersistOpenCodeBinding = custody.persist
	grants.RetireOpenCodeCustody = custody.retire
	// Load copies are independent of the custody mutex. Reading a recovered
	// reservation can publish completed first-login metadata through its callback.
	for id, entry := range maps.Clone(custody.entries) {
		_, service, _ := sandbox.SplitGrantID(id)
		oauth := catalog.Services[service].OAuth
		if err := grants.BindOpenCode(id, entry.Binding, entry.Shape, oauth.OpenCode.Carry); err != nil {
			return nil, fmt.Errorf("restore OpenCode grant %s: %w", id, err)
		}
		if _, err := grants.Load(ctx, id); err != nil {
			// Account availability: a deleted bound account refuses only this grant.
			// Keep its custody and registration for broker notices and cleanup; never
			// select another account. Integrity and configuration errors remain fatal.
			if errors.Is(err, oauthgrant.ErrBoundCredentialMissing) {
				continue
			}
			return nil, fmt.Errorf("recover OpenCode grant %s: %w", id, nativeGrantStoreError(err))
		}
	}
	return grants, nil
}

func (s *openCodeGrantCustody) load() error {
	f, err := os.OpenFile(s.path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} // A new node has no environment custody yet.
	if err != nil {
		return errors.New("read OpenCode grant custody failed")
	}
	defer f.Close() //nolint:errcheck // read errors are reported by decoding
	info, err := f.Stat()
	// Disk integrity: custody must be a private regular file owned by this node account.
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return errors.New("OpenCode grant custody must be a private regular file owned by the node account")
	}
	var document openCodeCustodyDocument
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return errors.New("invalid OpenCode grant custody JSON")
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("OpenCode grant custody contains trailing data")
	}
	if document.Version != openCodeCustodyVersion || document.Entries == nil {
		return errors.New("unsupported OpenCode grant custody version or missing entries")
	}
	for id, entry := range document.Entries {
		if err := s.validate(id, entry); err != nil {
			return fmt.Errorf("invalid OpenCode grant custody entry: %w", err)
		}
	}
	s.entries = document.Entries
	return nil
}

func (s *openCodeGrantCustody) validate(id string, entry openCodeCustodyEntry) error {
	resource, service, ok := sandbox.SplitGrantID(id)
	_, generation, valid := protocol.ParseTopicResourceIdentity(resource)
	// Caller validation: no caller metadata is used as a filesystem path.
	if !ok || !valid || generation == 0 {
		return errors.New("OpenCode custody requires a generation-scoped grant ID")
	}
	definition, known := s.catalog.Services[service]
	if !known || definition.OAuth == nil || definition.OAuth.OpenCode == nil {
		return errors.New("OpenCode custody service is absent from the native catalog")
	}
	mapping := definition.OAuth.OpenCode
	binding := entry.Binding
	if binding.Integration != mapping.Integration || (binding.Method != mapping.Method && !slices.Contains(mapping.Methods, binding.Method)) || entry.Shape != definition.OAuth.SentinelShape() {
		return errors.New("OpenCode custody integration, method or sentinel shape differs from the catalog")
	}
	if !filepath.IsAbs(binding.Database) || strings.Contains(binding.Database, "://") || binding.Device == 0 || binding.Inode == 0 || binding.TimeCreated < 0 || (binding.Reserved && binding.TimeCreated != 0) {
		return errors.New("OpenCode custody requires local database identity and a valid creation timestamp")
	}
	if !regexp.MustCompile(`^cred_[0-9a-f]{12}[0-9A-Za-z]{14}$`).MatchString(binding.CredentialID) {
		return errors.New("OpenCode custody has an invalid native credential ID")
	}
	return nil
}

func (s *openCodeGrantCustody) read(ctx context.Context, id string) (oauthgrant.OpenCodeBinding, bool, error) {
	if err := ctx.Err(); err != nil {
		return oauthgrant.OpenCodeBinding{}, false, fmt.Errorf("read OpenCode grant custody: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	resource, _, ok := sandbox.SplitGrantID(id)
	_, generation, valid := protocol.ParseTopicResourceIdentity(resource)
	if !ok || !valid || generation == 0 || s.retired[resource] {
		return oauthgrant.OpenCodeBinding{}, false, errors.New("OpenCode grant custody identity is invalid or retired")
	}
	entry, held := s.entries[id]
	return entry.Binding, held, nil
}

func (s *openCodeGrantCustody) persist(id string, binding oauthgrant.OpenCodeBinding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, service, ok := sandbox.SplitGrantID(id)
	if !ok {
		return errors.New("invalid OpenCode grant custody ID")
	}
	definition, known := s.catalog.Services[service]
	if !known || definition.OAuth == nil {
		return errors.New("OpenCode grant custody service is unknown")
	}
	entry := openCodeCustodyEntry{Binding: binding, Shape: definition.OAuth.SentinelShape()}
	if err := s.validate(id, entry); err != nil {
		return err
	}
	resource, _, _ := sandbox.SplitGrantID(id)
	if s.retired[resource] {
		return errors.New("OpenCode environment custody was retired")
	}
	if old, held := s.entries[id]; held {
		expected := old.Binding
		// The only identity transition is completing a reserved first login.
		if expected.Reserved && !binding.Reserved {
			expected.Reserved = false
			expected.TimeCreated = binding.TimeCreated
		}
		if expected != binding {
			return errors.New("OpenCode grant custody cannot change its bound account or database")
		}
	}
	updated := maps.Clone(s.entries)
	updated[id] = entry
	if err := s.publish(updated); err != nil {
		return err
	}
	s.entries = updated
	return nil
}

// resolve names the node account's native store. OpenCode creates and migrates
// its own database; a missing one is an error, never initialized here.
func (s *openCodeGrantCustody) resolve(ctx context.Context) (string, error) {
	location, err := opencodeserver.Locate(ctx, s.env, nil)
	if err != nil {
		return "", fmt.Errorf("resolve native OpenCode store location: %w", err)
	}
	s.mu.Lock()
	for _, entry := range s.entries {
		// Disk integrity: the node's environment can name a different store than
		// the one existing grants are bound to (OPENCODE_DB or XDG_DATA_HOME
		// changed). A new grant must not bind to a second store beside them.
		if bound := filepath.Clean(entry.Binding.Database); bound != filepath.Clean(location.Database) {
			s.mu.Unlock()
			return "", fmt.Errorf("native OpenCode database %s differs from %s, which existing sandbox grants are bound to; start the node with the OpenCode environment those grants were created under", location.Database, bound)
		}
	}
	s.mu.Unlock()
	if err := location.RequireStore(); err != nil {
		return "", fmt.Errorf("native OpenCode grant store: %w", err)
	}
	return location.Database, checkNativeGrantStore(ctx, location.Database)
}

func checkNativeGrantStore(ctx context.Context, path string) error {
	store, err := opencodecredentials.Open(ctx, path, opencodecredentials.ReadOnly)
	if err != nil {
		return nativeGrantStoreError(err)
	}
	if err := store.Close(); err != nil {
		return fmt.Errorf("close native OpenCode grant store: %w", err)
	}
	return nil
}

func nativeGrantStoreError(err error) error {
	if errors.Is(err, opencodecredentials.ErrSchema) {
		return fmt.Errorf("OpenCode database requires native V2 migration; start OpenCode V2 to migrate existing data: %w", err)
	}
	return err
}

func (s *openCodeGrantCustody) retire(resource string) error {
	_, generation, ok := protocol.ParseTopicResourceIdentity(resource)
	if !ok || generation == 0 {
		return errors.New("OpenCode custody retirement requires an environment generation")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	updated := maps.Clone(s.entries)
	for id := range updated {
		held, _, _ := sandbox.SplitGrantID(id)
		if held == resource {
			delete(updated, id)
		}
	}
	if err := s.publish(updated); err != nil {
		return err
	}
	s.entries = updated
	s.retired[resource] = true
	return nil
}

func (s *openCodeGrantCustody) publish(entries map[string]openCodeCustodyEntry) (resultErr error) {
	body, err := json.Marshal(openCodeCustodyDocument{Version: openCodeCustodyVersion, Entries: entries})
	if err != nil {
		return errors.New("encode OpenCode grant custody failed")
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".opencode-grants-*")
	if err != nil {
		return errors.New("create temporary OpenCode grant custody failed")
	}
	name := tmp.Name()
	defer os.Remove(name) //nolint:errcheck // rename removes it after publication
	if err := tmp.Chmod(0o600); err != nil {
		return errors.Join(errors.New("secure OpenCode grant custody failed"), tmp.Close())
	}
	if _, err := tmp.Write(body); err != nil {
		return errors.Join(errors.New("write OpenCode grant custody failed"), tmp.Close())
	}
	if err := tmp.Sync(); err != nil {
		return errors.Join(errors.New("sync OpenCode grant custody failed"), tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return errors.New("close OpenCode grant custody failed")
	}
	if err := os.Rename(name, s.path); err != nil {
		return errors.New("publish OpenCode grant custody failed")
	}
	dir, err := os.Open(filepath.Dir(s.path))
	if err != nil {
		return errors.New("open OpenCode custody directory failed")
	}
	defer func() { resultErr = errors.Join(resultErr, dir.Close()) }()
	if err := dir.Sync(); err != nil {
		return errors.New("sync OpenCode custody directory failed")
	}
	return nil
}
