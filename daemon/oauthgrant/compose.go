package oauthgrant

import (
	"context"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
)

// PrepareOpenCode restores custody or persists a new active-account binding
// before any sentinel or native row identity reaches the guest.
func (s *Store) PrepareOpenCode(ctx context.Context, topicID, service string, oauth sandbox.OAuthService, sentinels *SentinelStore, socket string) (sandbox.OAuthGrant, error) {
	if oauth.OpenCode == nil || s.ResolveOpenCodeDatabase == nil || s.ReadOpenCodeBinding == nil || s.PersistOpenCodeBinding == nil {
		return sandbox.OAuthGrant{}, errors.New("OpenCode credential discovery and topic custody are not configured")
	}
	id := sandbox.GrantID(topicID, service)
	binding, held, err := s.ReadOpenCodeBinding(ctx, id)
	if err != nil {
		return sandbox.OAuthGrant{}, err
	}
	if !held {
		path, err := s.ResolveOpenCodeDatabase(ctx)
		if err != nil {
			return sandbox.OAuthGrant{}, err
		}
		mapping := oauth.OpenCode
		binding, err = SelectOpenCode(ctx, path, mapping.Integration, mapping.Method, mapping.Methods...)
		if err != nil {
			return sandbox.OAuthGrant{}, err
		}
		if err := s.PersistOpenCodeBinding(id, binding); err != nil {
			return sandbox.OAuthGrant{}, err
		}
	}
	return ComposeOpenCode(ctx, topicID, service, oauth, binding, s, sentinels, socket)
}

// ComposeOpenCode prepares a previously persisted binding, not a new selection.
func ComposeOpenCode(ctx context.Context, topicID, service string, oauth sandbox.OAuthService, binding OpenCodeBinding, grants *Store, sentinels *SentinelStore, brokerSocket string) (sandbox.OAuthGrant, error) {
	if oauth.OpenCode == nil || grants == nil || sentinels == nil {
		return sandbox.OAuthGrant{}, errors.New("OpenCode credential preparation requires native authority and broker stores")
	}
	if oauth.OpenCode.Integration != binding.Integration {
		return sandbox.OAuthGrant{}, errors.New("OpenCode binding integration differs from catalog")
	}
	id := sandbox.GrantID(topicID, service)
	if err := grants.BindOpenCode(id, binding, oauth.SentinelShape(), oauth.OpenCode.Carry); err != nil {
		return sandbox.OAuthGrant{}, err
	}
	current, _, err := grants.Current(ctx, id)
	if err != nil {
		return sandbox.OAuthGrant{}, err
	}
	values, err := sentinels.For(topicID, service, oauth.SentinelShape(), current)
	if err != nil {
		return sandbox.OAuthGrant{}, err
	}
	expires, err := grants.Expiry(ctx, id)
	if err != nil {
		return sandbox.OAuthGrant{}, err
	}
	metadata, err := grants.Siblings(ctx, id)
	if err != nil {
		return sandbox.OAuthGrant{}, err
	}
	if oauth.NoRefresh() {
		expires = 0
	}
	return sandbox.OAuthGrant{Service: service, ID: id, BrokerSocket: brokerSocket, OAuth: oauth, AccessSentinel: values.Access, RefreshSentinel: values.Refresh, ExpiresAt: expires, HostFields: metadata, CredentialID: binding.CredentialID, MethodID: binding.Method}, nil
}

// Compose shapes one topic's grant of one catalogued OAuth service: the
// sentinels the guest is given, the id the runtime names the grant to the
// broker with, and the expiry every seed that maps one carries.
//
// It lives here rather than in daemon/node because it is the whole of what a
// boot makes of a catalog entry, and both the node and the fork suite that
// boots a real guest have to make the same thing of it. A test that assembled
// the struct by hand would be booting a guest against an artifact no node
// writes — which is the shape of every bug this feature has had.
//
// grants may be nil. `distributed-node serve` builds the store, the broker and
// the sentinel store in one block and always passes all three
// (daemon/cmd/distributed-node/main.go), so no node an operator runs takes
// that branch; the node tests that do not care about the host document pass
// nil rather than laying one out. Nil then mints from the zero grant and seeds
// a zero expiry.
//
// sentinels is not optional and is dereferenced: a node without a sentinel
// store cannot broker a grant at all, and Node.composeGrants refuses the topic
// with that sentence before it gets here.
func Compose(
	ctx context.Context,
	topicID, service string,
	oauth sandbox.OAuthService,
	grants *Store,
	sentinels *SentinelStore,
	brokerSocket string,
) (sandbox.OAuthGrant, error) {
	// A JWT-shaped sentinel copies the real token's claims, so minting one
	// means reading the host document — on the node, never toward the guest,
	// and the claims are what the guest was always meant to be able to decode.
	// An opaque service reads nothing: its sentinel says nothing about the
	// token and the zero grant is all the mint needs.
	var current Grant
	if grants != nil && oauth.SentinelShape() == sandbox.TokenShapeJWT {
		var err error
		current, _, err = grants.Current(ctx, service)
		if err != nil {
			return sandbox.OAuthGrant{}, fmt.Errorf("the %s OAuth credential file could not be read: %w", service, err)
		}
	}
	values, err := sentinels.For(topicID, service, oauth.SentinelShape(), current)
	if err != nil {
		return sandbox.OAuthGrant{}, fmt.Errorf("could not prepare OAuth sentinels: %w", err)
	}
	// The expiry the seeds carry, read from the same host document the broker
	// refreshes — a date, never a token. A read that fails is a source that is
	// there and cannot be parsed, and it fails the topic: see Store.Expiry for
	// why an absent document is not that.
	var expiresAt uint64
	if grants != nil {
		expiresAt, err = grants.Expiry(ctx, service)
		if err != nil {
			return sandbox.OAuthGrant{}, fmt.Errorf("the %s OAuth credential file could not be read: %w", service, err)
		}
	}
	// The fields the catalog's `source.carry` names, so the seeds carry the
	// login the harness wrote rather than two sentinels and a date. Read under
	// the same lock and with the same failure rule as the expiry, and an
	// allowlist rather than the object minus its mapped keys: see
	// Store.Siblings for why.
	var hostFields map[string]any
	if grants != nil {
		hostFields, err = grants.Siblings(ctx, service)
		if err != nil {
			return sandbox.OAuthGrant{}, fmt.Errorf("the %s OAuth credential file could not be read: %w", service, err)
		}
	}
	if oauth.NoRefresh() {
		// A provider that issues no refresh grant cannot have its token
		// rotated by the proxy: the only way to a new one is another device
		// login by a person. Whatever date the host document holds, the honest
		// thing to seed is zero — a container that asks the broker on every
		// call is right, and one that trusts a future date discovers the truth
		// on a 401 in the middle of a session.
		expiresAt = 0
	}
	return sandbox.OAuthGrant{
		Service: service, ID: sandbox.GrantID(topicID, service),
		BrokerSocket: brokerSocket, OAuth: oauth,
		AccessSentinel: values.Access, RefreshSentinel: values.Refresh,
		ExpiresAt: expiresAt, HostFields: hostFields,
	}, nil
}
