package oauthgrant

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// MintedFileName is the store's file, beside the sentinel file in the node's
// state directory. Unlike that one it holds real secrets, so it is written at
// mode 0600 — atomicWrite's mode, which is the same one the host credential
// files it stands beside are replaced at.
const MintedFileName = "oauth-minted.json"

// MaxMintedPerGrant is how many secrets one topic's grant of one service may
// hold minted at once, and it is the fork runtime's own bound: every minted
// secret is another pass over every request body the proxy substitutes into, so
// the runtime refuses the seventeenth and this side refuses it first, where the
// grant that ran away can be named.
const MaxMintedPerGrant = 16

// MaxMintedValueBytes is the largest secret this store will hold. A provider
// mints an API key, which is a hundred bytes or so; anything past a sentinel's
// own bound is not a credential a client would carry in a header, and the node
// has no reason to write it to disk. The bound lives here as well as in the
// runtime because the runtime's is on a whole message rather than on one field,
// and a limit in another repository is a limit this one cannot rely on.
const MaxMintedValueBytes = MaxSentinelBytes

// ErrMintTooLarge means the value is past MaxMintedValueBytes.
var ErrMintTooLarge = fmt.Errorf("oauth mint: secret exceeds the %d-byte size limit", MaxMintedValueBytes)

// ErrMintLimit means the grant already holds MaxMintedPerGrant secrets. A
// session mints an API key, not a stream of them, so this is a guest doing
// something nobody's harness does rather than a bound to raise.
var ErrMintLimit = fmt.Errorf("oauth mint: grant has reached the limit of %d secrets", MaxMintedPerGrant)

// MintedSecret is one secret an endpoint handed the guest, and the sentinel the
// guest holds in its place.
type MintedSecret struct {
	Sentinel string `json:"sentinel"`
	Value    string `json:"value"`
}

// MintStore persists the secrets a guest's OAuth session created, keyed on
// topic and service exactly as the sentinel store is.
//
// This is the half of the OAuth story the sentinel store cannot do. A sentinel
// stands for a token the node already had; a minted secret is one the provider
// invented mid-session, in a response only the proxy ever saw — Claude Code's
// `setup-token` asks api.anthropic.com for a fresh API key and is handed one in
// `raw_key`. Nothing scrubs a value nobody knew about, so the proxy asks for a
// sentinel here, and what lands on the topic's disk is that sentinel.
//
// The secrets belong to one generation of the topic. A soft restart keeps
// them with the guest disk whose sentinels name them; recreate and forget
// remove them beside that generation's SentinelStore entries and sandbox.
type MintStore struct {
	path string
	mu   sync.Mutex
}

func NewMintStore(stateDir string) (*MintStore, error) {
	if !filepath.IsAbs(stateDir) {
		return nil, errors.New("oauth mint store: state directory is not absolute")
	}
	return &MintStore{path: filepath.Join(stateDir, MintedFileName)}, nil
}

// For is every secret this topic's grant of this service holds, as the runtime
// is told about them on a load or an acquire. A connection opened after the one
// that minted a secret learns of it here and nowhere else.
func (s *MintStore) For(topic, service string) ([]MintedSecret, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	all, err := s.read()
	if err != nil {
		return nil, err
	}
	return all[topic][service], nil
}

// Mint stores a secret an endpoint just handed the guest and names the sentinel
// that stands for it.
//
// Minting the same value twice answers with the sentinel already standing for
// it, rather than a second one: a harness that retries its key creation on a
// dropped connection would otherwise burn a slot per attempt, and two sentinels
// for one secret is two things to substitute where one would do.
//
// reserved is what the sentinel may not overlap beyond this store's own
// contents — the topic's token sentinels, and the value being minted. The
// runtime refuses a sentinel that occurs inside a live token or another live
// sentinel, or contains one, because substitution walks one at a time and an
// overlapping pair leaves the other half-replaced; a sentinel refused there
// fails a running VM's connection, so it is refused here instead.
func (s *MintStore) Mint(topic, service, value string, reserved []string) (string, error) {
	if value == "" {
		return "", errors.New("oauth mint: the endpoint's response carried no secret")
	}
	if len(value) > MaxMintedValueBytes {
		return "", ErrMintTooLarge
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	all, err := s.read()
	if err != nil {
		return "", err
	}
	for _, held := range all[topic][service] {
		if held.Value == value {
			return held.Sentinel, nil
		}
	}
	if len(all[topic][service]) >= MaxMintedPerGrant {
		return "", ErrMintLimit
	}

	sentinel, err := randomSentinel("minted")
	if err != nil {
		return "", err
	}
	// 32 random bytes make every one of these unreachable. They are checked
	// because the consequence of being wrong is the leak this whole mechanism
	// exists to prevent: a sentinel sharing bytes with a secret is written into
	// a response body nothing scrubs afterwards.
	against := append([]string{value}, reserved...)
	for _, services := range all[topic] {
		for _, held := range services {
			against = append(against, held.Sentinel, held.Value)
		}
	}
	for _, other := range against {
		if other != "" && overlaps(sentinel, other) {
			return "", errors.New("oauth mint: the minted sentinel overlaps a live secret or sentinel")
		}
	}

	if all[topic] == nil {
		all[topic] = map[string][]MintedSecret{}
	}
	all[topic][service] = append(all[topic][service], MintedSecret{Sentinel: sentinel, Value: value})
	if err := s.write(all); err != nil {
		return "", err
	}
	return sentinel, nil
}

// Delete removes every minted secret belonging to a deleted topic.
func (s *MintStore) Delete(topic string) error {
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

// Held reports whether this exact topic owns any minted secret.
func (s *MintStore) Held(topic string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.read()
	if err != nil {
		return false, err
	}
	return len(all[topic]) != 0, nil
}

func (s *MintStore) read() (map[string]map[string][]MintedSecret, error) {
	all := map[string]map[string][]MintedSecret{}
	body, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return all, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read oauth minted file: %w", err)
	}
	if err := json.Unmarshal(body, &all); err != nil {
		return nil, errors.New("oauth minted file is malformed JSON")
	}
	return all, nil
}

func (s *MintStore) write(all map[string]map[string][]MintedSecret) error {
	encoded, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		// The message carries no value: everything in this file is a secret.
		return errors.New("encode oauth minted file")
	}
	if err := atomicWrite(s.path, append(encoded, '\n')); err != nil {
		return fmt.Errorf("write oauth minted file: %w", err)
	}
	return nil
}

// overlaps reports whether either value occurs inside the other, which is the
// fork runtime's own test. Substitution walks one sentinel at a time, so an
// overlapping pair is not merely ambiguous: replacing the longer first leaves
// nothing of the shorter, and replacing the shorter first leaves the rest of
// the longer wrapped around a real secret.
func overlaps(left, right string) bool {
	return strings.Contains(left, right) || strings.Contains(right, left)
}
