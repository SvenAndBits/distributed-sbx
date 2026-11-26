package claudecredentials

import (
	"encoding/json"
	"log/slog"
)

// Item retains the exact selected item's identity and payload. Neither is
// printable: diagnostics must report only Error.Kind and the effective profile.
type Item struct {
	reference []byte
	payload   []byte
	profile   Profile
	keychain  string // Owning store, never a default-store fallback.
	locked    bool   // Lock metadata, not a no-dialog guarantee.
}

func (Item) String() string   { return "Claude Keychain item (redacted)" }
func (Item) GoString() string { return "Claude Keychain item (redacted)" }

func (Item) LogValue() slog.Value { return slog.StringValue("Claude Keychain item (redacted)") }

// Payload returns a copy for generation calculation and provider-specific parsing.
func (i Item) Payload() []byte { return append([]byte(nil), i.payload...) }

// OAuthPayload returns the exact payload UpdateOAuth will write, without writing
// it. Consumers derive their generation from these bytes, not a later read.
func (i Item) OAuthPayload(changes map[string]json.RawMessage) ([]byte, error) {
	return patchOAuth(i.payload, changes)
}

func (i Item) Profile() Profile { return i.profile }

func object(data []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	// Disk integrity: null, arrays, invalid JSON and oversized native payloads
	// are not an absent login and must never become an empty replacement.
	if len(data) > maxDocumentBytes || json.Unmarshal(data, &fields) != nil || fields == nil {
		return nil, &Error{Kind: Malformed}
	}
	return fields, nil
}

// patchOAuth updates only supplied OAuth fields and preserves every other
// top-level and grant-object field. The broker owns its carried-field allowlist.
func patchOAuth(data []byte, changes map[string]json.RawMessage) ([]byte, error) {
	fields, err := object(data)
	if err != nil {
		return nil, err
	}
	grant := make(map[string]json.RawMessage)
	if existing, ok := fields["claudeAiOauth"]; ok {
		grant, err = object(existing)
		if err != nil {
			return nil, err
		}
	}
	for name, value := range changes {
		// Caller validation: never include parser errors containing secret bytes.
		if !json.Valid(value) {
			return nil, &Error{Kind: InvalidRequest}
		}
		grant[name] = value
	}
	fields["claudeAiOauth"], err = json.Marshal(grant)
	if err != nil {
		return nil, &Error{Kind: Malformed}
	}
	next, err := json.Marshal(fields)
	if err != nil || len(next) > maxDocumentBytes {
		return nil, &Error{Kind: InvalidRequest}
	}
	return next, nil
}
