package oauthgrant

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
)

// ClaudeKeychain reads and updates Claude Code's native credential item.
// claudecredentials.Keychain implements it.
type ClaudeKeychain interface {
	ReadNative(claudecredentials.Profile) (claudecredentials.Item, error)
	UpdateOAuth(claudecredentials.Item, map[string]json.RawMessage) error
}

type nativeClaudeSource struct {
	keychain ClaudeKeychain
	profile  claudecredentials.Profile
	// lease is protected by source.mu and spans broker acquire -> commit.
	lease *claudeRefreshLock
}

func (s *Store) observeNative(source *source, operation string, err error) {
	// Only the new native consumer reports store operations here. Existing file
	// and OpenCode consumers retain their broker-owned notice lifecycle.
	if s.Notify != nil && source.native != nil {
		profile := source.native.profile
		s.Notify(operation+source.service+"/"+profile.Service+"/"+profile.Account, source.service, err)
	}
}

func (s *source) acquireNativeLease() (func() error, error) {
	// File/SQLite sources keep their existing coordination; a nested native
	// commit uses the lease already held across its token-endpoint exchange.
	if s.native == nil || s.native.lease != nil {
		return func() error { return nil }, nil
	}
	lease, err := acquireClaudeRefreshLock(s.native.profile.Directory)
	if err != nil {
		return nil, err
	}
	s.native.lease = lease
	return func() error {
		// The broker releases before answering commit and also defers cleanup
		// for disconnect/error paths. Only the first release owns the lock.
		if s.native.lease == nil {
			return nil
		}
		s.native.lease = nil
		return lease.close()
	}, nil
}

func (s *nativeClaudeSource) read() (claudecredentials.Item, error) {
	item, err := s.keychain.ReadNative(s.profile)
	var native *claudecredentials.Error
	if errors.As(err, &native) && native.Kind == claudecredentials.Missing {
		return claudecredentials.Item{}, fmt.Errorf("native Claude Keychain setup required; run distributed-node claude-keychain authorize: %w", err)
	}
	if err != nil {
		return claudecredentials.Item{}, fmt.Errorf("read native Claude credential: %w", err)
	}
	return item, nil
}

func (s *source) decodeNative(payload []byte) (Grant, []byte, map[string]any, error) {
	grant, body, document, err := s.decode(payload)
	// Storage integrity: a malformed native grant is never an absent login, and
	// file-oriented parser messages must not misidentify the native authority.
	if err != nil && !notLoggedIn(err) {
		return Grant{}, nil, nil, &claudecredentials.Error{Kind: claudecredentials.Malformed}
	}
	return grant, body, document, err
}

// commitNative uses the same mapped document semantics as file-backed grants.
// UpdateOAuth rechecks the selected item before security's -U write. This is not
// cross-process payload CAS: an external writer can race the check, and deletion
// after it can cause an upsert. Missing ordinary reads never initialize storage.
func (s *source) commitNative(expected uint64, access, refresh string, expiry *uint64, scope string) (result Grant, err error) {
	release, err := s.acquireNativeLease()
	if err != nil {
		return Grant{}, err
	}
	defer func() { err = finishNativeLease(err, release) }()
	item, err := s.native.read()
	if err != nil {
		return Grant{}, err
	}
	current, _, document, err := s.decodeNative(item.Payload())
	if err != nil && !notLoggedIn(err) {
		return Grant{}, err
	}
	if current.Generation != expected {
		return Grant{}, ErrConflict
	}
	changes := make(map[string]json.RawMessage)
	// Values are concrete strings, integers and string slices; none can fail
	// JSON encoding. Keep errors independent of credential contents.
	put := func(key string, value any) error {
		data, err := json.Marshal(value)
		if err != nil {
			return errors.New("encode Claude OAuth credential field")
		}
		changes[key] = data
		return nil
	}
	if err := put(s.access, access); err != nil {
		return Grant{}, err
	}
	if err := put(s.refresh, refresh); err != nil {
		return Grant{}, err
	}
	if expiry != nil {
		if err := put(s.expires, *expiry); err != nil {
			return Grant{}, err
		}
	}
	object, _ := document[s.object].(map[string]any)
	if _, held := object[s.scopes]; !held && scope != "" {
		if err := put(s.scopes, strings.Fields(scope)); err != nil {
			return Grant{}, err
		}
	}
	payload, err := item.OAuthPayload(changes)
	if err != nil {
		return Grant{}, fmt.Errorf("prepare native Claude credential update: %w", err)
	}
	if err := s.native.lease.check(); err != nil {
		return Grant{}, err
	}
	if err := s.native.keychain.UpdateOAuth(item, changes); err != nil {
		var native *claudecredentials.Error
		if errors.As(err, &native) && native.Kind == claudecredentials.Conflict {
			return Grant{}, ErrConflict
		}
		return Grant{}, fmt.Errorf("update native Claude credential: %w", err)
	}
	// Derive the committed generation from exactly the payload UpdateOAuth writes,
	// not from a subsequent read which could already contain a host rotation.
	return Grant{Access: access, Refresh: refresh, Generation: generation(payload)}, nil
}

func finishNativeLease(operation error, release func() error) error {
	if err := release(); err != nil {
		// Release failures remain visible even when the operation refused a
		// conflicting generation; they must not become an ordinary conflict retry.
		if operation != nil {
			return fmt.Errorf("credential operation failed (%s); release native Claude refresh lock: %w", operation.Error(), err)
		}
		return fmt.Errorf("release native Claude refresh lock: %w", err)
	}
	return operation
}
