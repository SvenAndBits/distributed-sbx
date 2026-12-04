package oauthgrant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// OpenCodeBinding is topic custody metadata, never a token or row snapshot.
// Persist it before exposing a prepared grant, and restore it before broker use.
type OpenCodeBinding struct {
	Database     string `json:"database"`
	Device       uint64 `json:"device"`
	Inode        uint64 `json:"inode"`
	Integration  string `json:"integration"`
	Method       string `json:"method"`
	CredentialID string `json:"credentialID"`
	TimeCreated  int64  `json:"timeCreated"`
	Reserved     bool   `json:"reserved"`
}

// ErrBoundCredentialMissing identifies an unavailable account in an otherwise
// valid native database. Custody remains registered so requests fail without
// selecting another account; database integrity failures are separate errors.
var ErrBoundCredentialMissing = errors.New("bound OpenCode credential is missing")

type sqliteSource struct {
	binding        OpenCodeBinding
	snapshot       opencodecredentials.Credential
	grantID        string
	persist        func(string, OpenCodeBinding) error
	pendingCustody bool
}

// RetireOpenCode retires one environment's native broker registrations and
// custody after its runtime has stopped and its sentinels have been deleted.
// Host credential rows are preserved. Delete sentinels first so interruption
// cannot leave a prepared environment whose expected custody was forgotten.
func (s *Store) RetireOpenCode(resource string) error {
	if s.RetireOpenCodeCustody == nil {
		return errors.New("OpenCode custody retirement is not configured")
	}
	// Never hold the grant-map mutex while calling custody persistence. A broker
	// lease may hold its source mutex and subsequently read the grant-map shape.
	if err := s.RetireOpenCodeCustody(resource); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, source := range s.sources {
		identity, _, ok := sandbox.SplitGrantID(id)
		if ok && identity == resource && source.sqlite != nil {
			delete(s.sources, id)
			delete(s.shapes, id)
		}
	}
	return nil
}

func (s *Store) lookupGrant(grantID, service string) (*source, error) {
	s.mu.RLock()
	bound := s.sources[grantID]
	s.mu.RUnlock()
	if bound != nil {
		return bound, nil
	}
	return s.lookup(service)
}

// OpenCodeCustody returns the binding after first login established row identity.
// The node must persist this alongside the topic's boot/custody metadata.
func (s *Store) OpenCodeCustody(grantID string) (OpenCodeBinding, error) {
	source, err := s.lookup(grantID)
	if err != nil {
		return OpenCodeBinding{}, err
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	if source.sqlite == nil {
		return OpenCodeBinding{}, errors.New("grant is not an OpenCode binding")
	}
	return source.sqlite.binding, nil
}

// SelectOpenCode binds the active credential once, or reserves a first-login ID.
// database is the node's native store as opencodeserver.Locate resolves it.
func SelectOpenCode(ctx context.Context, database, integration, method string, methods ...string) (OpenCodeBinding, error) {
	if !filepath.IsAbs(database) || integration == "" || method == "" {
		// Caller validation: bindings describe a resolved local OAuth integration.
		return OpenCodeBinding{}, errors.New("OpenCode binding requires an absolute database path, integration and method")
	}
	device, inode, err := databaseIdentity(database)
	if err != nil {
		return OpenCodeBinding{}, err
	}
	store, err := opencodecredentials.Open(ctx, database, opencodecredentials.ReadOnly)
	if err != nil {
		return OpenCodeBinding{}, fmt.Errorf("open native OpenCode binding store: %w", err)
	}
	credential, readErr := store.Active(ctx, integration)
	closeErr := store.Close()
	err = errors.Join(readErr, closeErr)
	binding := OpenCodeBinding{Database: database, Device: device, Inode: inode, Integration: integration, Method: method}
	if errors.Is(readErr, opencodecredentials.ErrNotFound) {
		if closeErr != nil {
			return OpenCodeBinding{}, fmt.Errorf("close native OpenCode binding store: %w", closeErr)
		}
		binding.CredentialID, err = opencodecredentials.ReserveID()
		binding.Reserved = true
		if err != nil {
			return binding, fmt.Errorf("reserve native OpenCode credential ID: %w", err)
		}
		return binding, nil
	}
	if err != nil {
		return OpenCodeBinding{}, fmt.Errorf("read active native OpenCode credential: %w", err)
	}
	oauth, err := credential.Value.OAuth()
	if err != nil {
		return OpenCodeBinding{}, fmt.Errorf("read active native OpenCode OAuth value: %w", err)
	}
	if oauth.MethodID != method && !slices.Contains(methods, oauth.MethodID) {
		return OpenCodeBinding{}, errors.New("OpenCode active credential uses an unsupported OAuth method")
	}
	binding.Method = oauth.MethodID
	binding.CredentialID, binding.TimeCreated = credential.ID, credential.TimeCreated
	return binding, nil
}

func databaseIdentity(path string) (uint64, uint64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, errors.New("could not inspect OpenCode credential database")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() {
		return 0, 0, errors.New("OpenCode credential database is not a local regular file")
	}
	return statDevice(stat), stat.Ino, nil
}

// BindOpenCode registers a topic-specific broker identity. Re-registration must
// use the same persisted binding; it cannot follow a new host active selection.
func (s *Store) BindOpenCode(grantID string, binding OpenCodeBinding, shape string, carry []string) error {
	if _, _, ok := sandbox.SplitGrantID(grantID); !ok || binding.CredentialID == "" {
		return errors.New("invalid OpenCode grant binding")
	}
	s.mu.RLock()
	existing := s.sources[grantID]
	s.mu.RUnlock()
	if existing != nil {
		existing.mu.Lock()
		defer existing.mu.Unlock()
		if existing.sqlite == nil {
			return ErrConflict
		}
		// First-login custody may still hold the reservation after a failed
		// metadata write. Retry only custody persistence, never the OAuth exchange.
		if binding.Reserved && !existing.sqlite.binding.Reserved {
			binding.Reserved = false
			binding.TimeCreated = existing.sqlite.binding.TimeCreated
		}
		if existing.sqlite.binding != binding {
			return ErrConflict
		}
		return existing.sqlite.persistCustody()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sources[grantID] != nil {
		return ErrConflict
	} // Concurrent preparation must not replace custody.
	// All topics bound to one account share the lease lock. Native refreshes in
	// other processes remain uncoordinated; CAS refuses their stale results.
	lock := &sync.Mutex{}
	for _, existing := range s.sources {
		if existing.sqlite != nil && existing.sqlite.binding.Database == binding.Database && existing.sqlite.binding.CredentialID == binding.CredentialID {
			lock = existing.mu
			break
		}
	}
	s.sources[grantID] = &source{service: grantID, carry: append([]string(nil), carry...), mu: lock, sqlite: &sqliteSource{binding: binding, grantID: grantID, persist: s.PersistOpenCodeBinding}}
	s.shapes[grantID] = shape
	return nil
}

func (s *sqliteSource) open(ctx context.Context, mode opencodecredentials.Mode) (*opencodecredentials.Store, error) {
	device, inode, err := databaseIdentity(s.binding.Database)
	if err != nil {
		return nil, err
	}
	// Disk integrity: replacement of the server store must not redirect custody.
	if device != s.binding.Device || inode != s.binding.Inode {
		return nil, errors.New("bound OpenCode credential database was replaced")
	}
	store, err := opencodecredentials.Open(ctx, s.binding.Database, mode)
	if err != nil {
		return nil, fmt.Errorf("open bound native OpenCode store: %w", err)
	}
	return store, nil
}

func (s *sqliteSource) read(ctx context.Context) (opencodecredentials.Credential, opencodecredentials.OAuth, error) {
	store, err := s.open(ctx, opencodecredentials.ReadOnly)
	if err != nil {
		return opencodecredentials.Credential{}, opencodecredentials.OAuth{}, err
	}
	c, readErr := store.Bound(ctx, s.binding.CredentialID, s.binding.Integration)
	closeErr := store.Close()
	// Account availability: classify only a missing row after a successful close.
	// A schema, disk or close failure must still fail startup recovery.
	if errors.Is(readErr, opencodecredentials.ErrNotFound) && !s.binding.Reserved && closeErr == nil {
		return c, opencodecredentials.OAuth{}, fmt.Errorf("%w: %w", ErrBoundCredentialMissing, readErr)
	}
	if errors.Is(readErr, opencodecredentials.ErrNotFound) && s.binding.Reserved {
		if closeErr != nil {
			return opencodecredentials.Credential{}, opencodecredentials.OAuth{}, fmt.Errorf("close reserved native OpenCode store: %w", closeErr)
		}
		return opencodecredentials.Credential{}, opencodecredentials.OAuth{}, nil
	}
	if err := errors.Join(readErr, closeErr); err != nil {
		return c, opencodecredentials.OAuth{}, err
	}
	if !s.binding.Reserved && c.TimeCreated != s.binding.TimeCreated {
		return c, opencodecredentials.OAuth{}, ErrConflict
	}
	oauth, err := c.Value.OAuth()
	if err == nil && oauth.MethodID != s.binding.Method {
		err = errors.New("bound OpenCode credential OAuth method changed")
	}
	if err == nil {
		s.snapshot = c
		if s.binding.Reserved {
			s.binding.TimeCreated = c.TimeCreated
			s.binding.Reserved = false
			s.pendingCustody = true
		}
		err = s.persistCustody()
	}
	return c, oauth, err
}

func sqliteGrant(c opencodecredentials.Credential, oauth opencodecredentials.OAuth) Grant {
	return Grant{Access: oauth.Access, Refresh: oauth.Refresh, Generation: generation([]byte(fmt.Sprintf("%s\x00%d\x00%d\x00%s", c.ID, c.TimeCreated, c.TimeUpdated, c.Value.Raw())))}
}

func (s *sqliteSource) commit(ctx context.Context, expected uint64, access, refresh string, expiresAt *uint64, scope string) (Grant, error) {
	store, err := s.open(ctx, opencodecredentials.ReadWrite)
	if err != nil {
		return Grant{}, err
	}
	var updated opencodecredentials.Credential
	var expires int64
	if expiresAt != nil {
		// Caller validation: native expiry uses signed millisecond timestamps.
		if *expiresAt > ^uint64(0)>>1 {
			return Grant{}, errors.Join(errors.New("OAuth expiry exceeds native timestamp range"), store.Close())
		}
		expires = int64(*expiresAt)
	}
	if expected == 0 && s.snapshot.ID == "" && s.binding.Reserved {
		metadata := map[string]any{}
		if scope != "" {
			metadata["scopes"] = strings.Fields(scope)
		}
		raw, marshalErr := json.Marshal(map[string]any{"type": "oauth", "methodID": s.binding.Method, "access": access, "refresh": refresh, "expires": expires, "metadata": metadata})
		if marshalErr != nil {
			return Grant{}, errors.Join(marshalErr, store.Close())
		}
		value, parseErr := opencodecredentials.ParseValue(string(raw))
		if parseErr != nil {
			return Grant{}, errors.Join(parseErr, store.Close())
		}
		value, parseErr = withNativeMetadata(value, s.binding.Integration, access, refresh, scope)
		if parseErr != nil {
			return Grant{}, errors.Join(parseErr, store.Close())
		}
		updated, err = store.Create(ctx, opencodecredentials.CreateInput{ID: s.binding.CredentialID, IntegrationID: s.binding.Integration, Value: value})
	} else {
		oauth, parseErr := s.snapshot.Value.OAuth()
		if parseErr != nil || sqliteGrant(s.snapshot, oauth).Generation != expected {
			return Grant{}, errors.Join(ErrConflict, store.Close())
		}
		if expiresAt == nil {
			expires = oauth.Expires
		}
		value, parseErr := s.snapshot.Value.WithTokens(access, refresh, expires)
		if parseErr != nil {
			return Grant{}, errors.Join(parseErr, store.Close())
		}
		value, parseErr = withNativeMetadata(value, s.binding.Integration, access, refresh, scope)
		if parseErr != nil {
			return Grant{}, errors.Join(parseErr, store.Close())
		}
		updated, err = store.CompareAndSwapValue(ctx, s.snapshot, value)
	}
	err = errors.Join(err, store.Close())
	if errors.Is(err, opencodecredentials.ErrConflict) {
		return Grant{}, errors.Join(ErrConflict, err)
	}
	if err != nil {
		return Grant{}, err
	}
	s.snapshot = updated
	firstLogin := s.binding.Reserved
	s.binding.TimeCreated = updated.TimeCreated
	s.binding.Reserved = false
	if firstLogin {
		s.pendingCustody = true
	}
	if err := s.persistCustody(); err != nil {
		return Grant{}, err
	}
	oauth, err := updated.Value.OAuth()
	return sqliteGrant(updated, oauth), err
}

func (s *sqliteSource) persistCustody() error {
	if !s.pendingCustody || s.persist == nil {
		return nil
	} // Direct store callers retain custody themselves.
	if err := s.persist(s.grantID, s.binding); err != nil {
		return fmt.Errorf("persist OpenCode credential binding after login: %w", err)
	}
	s.pendingCustody = false
	return nil
}

func (s *sqliteSource) siblings(ctx context.Context, carry []string) (map[string]any, error) {
	_, oauth, err := s.read(ctx)
	if err != nil {
		return nil, err
	}
	var metadata map[string]any
	if len(oauth.Metadata) != 0 {
		if err := json.Unmarshal(oauth.Metadata, &metadata); err != nil {
			return nil, opencodecredentials.ErrShape
		}
	}
	result := map[string]any{}
	for _, key := range carry {
		if value, ok := metadata[key]; ok && !holdsSecret(value, oauth.Access, oauth.Refresh) {
			result[key] = value
		}
	}
	return result, nil
}
