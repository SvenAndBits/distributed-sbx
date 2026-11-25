package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ConfigurationKeys is the non-secret deployment policy whose accepted values
// outlive a process. Runtime knobs and bootstrap paths are deliberately absent.
func ConfigurationKeys() []string {
	return []string{
		"DISTRIBUTED_PUBLIC_URL", "DISTRIBUTED_ORIGINS",
		"DISTRIBUTED_RELAY_HOST", "DISTRIBUTED_RELAY_SCHEME",
		"DISTRIBUTED_GITHUB_API", "DISTRIBUTED_GITHUB_WEB",
		"DISTRIBUTED_GITHUB_CLIENT_ID", "DISTRIBUTED_REGISTRY_ORIGINS",
	}
}

// CanonicalConfigurationValue shares hubd's collection semantics with the
// doctor, which compares an observed input with a service environment file.
func CanonicalConfigurationValue(key, value string) string {
	if key == "DISTRIBUTED_PUBLIC_URL" {
		return strings.TrimSuffix(value, "/")
	}
	if key != "DISTRIBUTED_ORIGINS" && key != "DISTRIBUTED_REGISTRY_ORIGINS" {
		return value
	}
	entries := []string{}
	for entry := range strings.SplitSeq(value, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			entries = append(entries, entry)
		}
	}
	if key == "DISTRIBUTED_REGISTRY_ORIGINS" {
		byHost := map[string]string{}
		for _, entry := range entries {
			host, origin, ok := strings.Cut(entry, "=")
			// Keep malformed desired input intact for diagnosis; never normalize
			// away a setting the accepted-configuration validator would refuse.
			if !ok || host == "" || origin == "" {
				return value
			}
			byHost[host] = origin
		}
		entries = entries[:0]
		for host, origin := range byHost {
			entries = append(entries, host+"="+origin)
		}
	}
	slices.Sort(entries)
	return strings.Join(slices.Compact(entries), ",")
}

type ConfigurationDifference struct {
	Key      string `json:"key"`
	Accepted string `json:"accepted"`
	Desired  string `json:"desired"`
}

// ConfigurationStatus describes the last startup observation, not an inspection
// of today's environment file. Revision fences a repair against a newer start.
type ConfigurationStatus struct {
	Accepted    map[string]string         `json:"accepted"`
	Desired     map[string]string         `json:"desired"`
	Differences []ConfigurationDifference `json:"differences"`
	ObservedAt  string                    `json:"observedAt"`
	Revision    string                    `json:"revision"`
}

// ReadConfiguration is also used by the doctor's read-only SQLite connection;
// diagnosing a stopped hub never opens the store or applies schema migrations.
func ReadConfiguration(ctx context.Context, db *sql.DB) (*ConfigurationStatus, error) {
	return readConfiguration(ctx, db)
}

func readConfiguration(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
},
) (*ConfigurationStatus, error) {
	var accepted, desired, observed string
	if err := db.QueryRowContext(ctx, "SELECT accepted_json, desired_json, observed_at FROM hub_configuration WHERE id=1").Scan(&accepted, &desired, &observed); err != nil {
		return nil, fmt.Errorf("read accepted hub configuration: %w", err)
	}
	// The migration's empty singleton is the only pre-baseline state. A missing
	// row or half-written snapshot is damaged durable state, never a new hub.
	if accepted == "" && desired == "" && observed == "" {
		return nil, nil
	}
	status := &ConfigurationStatus{ObservedAt: observed, Differences: []ConfigurationDifference{}}
	if err := json.Unmarshal([]byte(accepted), &status.Accepted); err != nil {
		return nil, fmt.Errorf("decode accepted hub configuration: %w", err)
	}
	if err := json.Unmarshal([]byte(desired), &status.Desired); err != nil {
		return nil, fmt.Errorf("decode desired hub configuration: %w", err)
	}
	if err := configurationShape(status.Accepted); err != nil {
		return nil, err
	}
	if err := configurationShape(status.Desired); err != nil {
		return nil, err
	}
	if observed == "" {
		return nil, errors.New("accepted hub configuration has no observation timestamp")
	}
	for _, key := range ConfigurationKeys() {
		if status.Accepted[key] != status.Desired[key] {
			status.Differences = append(status.Differences, ConfigurationDifference{key, status.Accepted[key], status.Desired[key]})
		}
	}
	digest := sha256.Sum256([]byte(accepted + "\x00" + desired + "\x00" + observed))
	status.Revision = hex.EncodeToString(digest[:])
	return status, nil
}

// adoptGitHubClientID is the accepted configuration with the GitHub OAuth client
// ID taken from the startup inputs. Nothing the hub keeps depends on the ID: it
// only names the app the device flow asks GitHub for, and a token an account
// was linked with stays GitHub's and that app's whichever app the hub names
// next. Every other key stays behind the accepted snapshot, where a change has
// state to migrate — a relay CA, cookies, enrolment URLs.
//
// An app is registered at one GitHub, so the ID is adopted only while the
// GitHub API and web URLs are not themselves pending: a hub moved to GitHub
// Enterprise with all three changed at once keeps using its accepted app until
// the URLs are migrated, rather than sending the new app's ID to the old host.
func adoptGitHubClientID(accepted, desired map[string]string) map[string]string {
	adopted := maps.Clone(accepted)
	for _, host := range []string{"DISTRIBUTED_GITHUB_API", "DISTRIBUTED_GITHUB_WEB"} {
		if desired[host] != accepted[host] {
			return adopted
		}
	}
	adopted["DISTRIBUTED_GITHUB_CLIENT_ID"] = desired["DISTRIBUTED_GITHUB_CLIENT_ID"]
	return adopted
}

func configurationShape(values map[string]string) error {
	// Defend persisted configuration against missing or unowned settings.
	if len(values) != len(ConfigurationKeys()) {
		return errors.New("hub configuration snapshot has an invalid setting count")
	}
	for _, key := range ConfigurationKeys() {
		if _, ok := values[key]; !ok {
			return fmt.Errorf("hub configuration snapshot is missing %s", key)
		}
	}
	return nil
}

func (s *Store) Configuration(ctx context.Context) (*ConfigurationStatus, error) {
	return readConfiguration(ctx, s.readers)
}

// ReconcileConfiguration records a startup observation. Initial acceptance and
// the GitHub client ID adoption commit here; other changes remain pending.
// validate checks the effective values before either acceptance or use.
func (s *Store) ReconcileConfiguration(ctx context.Context, desired map[string]string, validate func(map[string]string) error) (*ConfigurationStatus, error) {
	if err := configurationShape(desired); err != nil {
		return nil, err
	}
	return writeValue(ctx, s, "ReconcileConfiguration", func(tx *sql.Tx) (*ConfigurationStatus, error) {
		previous, err := readConfiguration(ctx, tx)
		if err != nil {
			return nil, err
		}
		accepted := desired
		if previous != nil {
			accepted = adoptGitHubClientID(previous.Accepted, desired)
		}
		if err := validate(accepted); err != nil {
			return nil, fmt.Errorf("accepted hub configuration: %w", err)
		}
		if previous != nil && maps.Equal(previous.Desired, desired) && maps.Equal(previous.Accepted, accepted) {
			return previous, nil
		}
		a, err := json.Marshal(accepted)
		if err != nil {
			return nil, fmt.Errorf("encode accepted configuration: %w", err)
		}
		d, err := json.Marshal(desired)
		if err != nil {
			return nil, fmt.Errorf("encode desired configuration: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE hub_configuration SET accepted_json=?, desired_json=?, observed_at=? WHERE id=1", string(a), string(d), Stamp(s.now())); err != nil {
			return nil, fmt.Errorf("record configuration observation: %w", err)
		}
		status, err := readConfiguration(ctx, tx)
		if err != nil {
			return nil, err
		}
		return status, nil
	})
}
