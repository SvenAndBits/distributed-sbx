package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// OpenCodeSeed is a sentinel-only payload for the guest node. The installed
// native runtime must initialize its database before SeedOpenCodeGuest runs.
type OpenCodeSeed struct {
	CredentialID string         `json:"credentialID"`
	Integration  string         `json:"integration"`
	Method       string         `json:"method"`
	Access       string         `json:"access"`
	Refresh      string         `json:"refresh"`
	Expires      uint64         `json:"expires"`
	Metadata     map[string]any `json:"metadata"`
}

func OpenCodeSeedFor(grant sandbox.OAuthGrant) (OpenCodeSeed, error) {
	if grant.OAuth.OpenCode == nil || grant.CredentialID == "" || grant.MethodID == "" {
		return OpenCodeSeed{}, errors.New("OpenCode seed requires a bound native credential")
	}
	metadata := grant.HostFields
	if metadata == nil {
		metadata = map[string]any{}
	} // Native metadata is an object, never JSON null.
	return OpenCodeSeed{CredentialID: grant.CredentialID, Integration: grant.OAuth.OpenCode.Integration, Method: grant.MethodID, Access: grant.AccessSentinel, Refresh: grant.RefreshSentinel, Expires: grant.ExpiresAt, Metadata: metadata}, nil
}

// SeedOpenCodeGuest is run on the guest's local runtime-created store. It never
// initializes schema or modifies any account outside the target integration.
func SeedOpenCodeGuest(ctx context.Context, database string, seed OpenCodeSeed) (returnErr error) {
	// Caller validation: an incomplete seed is not a native OAuth login.
	if seed.CredentialID == "" || seed.Integration == "" || seed.Method == "" || seed.Access == "" || seed.Refresh == "" {
		return errors.New("OpenCode seed requires credential identity, method and both sentinels")
	}
	if seed.Expires > math.MaxInt64 {
		return errors.New("OpenCode seed expiry exceeds native timestamp range")
	}
	raw, err := json.Marshal(map[string]any{"type": "oauth", "methodID": seed.Method, "access": seed.Access, "refresh": seed.Refresh, "expires": seed.Expires, "metadata": seed.Metadata})
	if err != nil {
		return errors.New("could not encode OpenCode sentinel seed")
	}
	value, err := opencodecredentials.ParseValue(string(raw))
	if err != nil {
		return fmt.Errorf("validate OpenCode sentinel seed: %w", err)
	}
	store, err := opencodecredentials.Open(ctx, database, opencodecredentials.ReadWrite)
	if err != nil {
		return fmt.Errorf("open OpenCode guest credential store: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, store.Close()) }()
	_, err = store.SeedGuest(ctx, opencodecredentials.CreateInput{ID: seed.CredentialID, IntegrationID: seed.Integration, Value: value})
	if err != nil {
		return fmt.Errorf("seed OpenCode guest credential: %w", err)
	}
	return nil
}

// mergeOAuthSeed writes one seed's object into the guest document: the host
// document's other fields first, then the catalog's constants, then the mapped
// values, so neither a host field nor a container's discriminator can stand
// where a sentinel or the expiry belongs.
//
// The rule the order encodes: the guest sees the login the harness itself
// wrote, minus the secrets. hostFields is the part of the host grant object the
// catalog's `source.carry` names — `scopes`, `subscriptionType`,
// `rateLimitTier`, `refreshTokenExpiresAt` for Claude Code — and a field nobody
// named stays on the node whatever the object holds (Store.Siblings). It is
// empty on a node nobody has logged this service in on, which is the first
// login the guest is about to do.
//
// File-backed grants seed only their own harness authority. Native OpenCode
// rows are seeded separately through SeedOpenCodeGuest.
//
// The expiry is the host document's, in milliseconds since the epoch, and is
// written whenever the seed names a field for it — zero included. A container
// that wants a number and is given none reads whatever the harness last left
// there; a zero is an expiry in the past, which sends the harness to the broker
// instead of trusting a sentinel it cannot date.
func mergeOAuthSeed(document map[string]any, seed sandbox.Seed, hostFields map[string]any, access, refresh string, expiresAt uint64) {
	object, ok := document[seed.Object].(map[string]any)
	if !ok {
		object = map[string]any{}
		document[seed.Object] = object
	}
	for key, value := range hostFields {
		object[key] = value
	}
	for key, value := range seed.Fields {
		object[key] = value
	}
	object[seed.Access] = access
	object[seed.Refresh] = refresh
	if seed.Expires != "" {
		object[seed.Expires] = expiresAt
	}
}
