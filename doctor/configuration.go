package doctor

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func recordedConfiguration(ctx context.Context, path string) (*store.ConfigurationStatus, error) {
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("open configuration database: %w", err)
	}
	defer func() { _ = db.Close() }()
	var tables int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='hub_configuration'").Scan(&tables); err != nil {
		return nil, fmt.Errorf("inspect configuration schema: %w", err)
	}
	// A pre-feature database has not yet acquired the snapshot migration.
	if tables == 0 {
		return nil, nil
	}
	status, err := store.ReadConfiguration(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("read hub configuration observation: %w", err)
	}
	return status, nil
}

func configurationFileHash(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read configuration file: %w", err)
	}
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:]), nil
}

func hubConfigurationChecks(ctx context.Context, m Machine, installation Installation) []Result {
	const check = "hubd.config.accepted"
	const rule = "the hub's last observed desired configuration matches its accepted configuration"
	service := installation.Service
	if service == nil || service.Active == "" || service.EnvTrouble != "" {
		return nil
	}
	path, trouble := m.databaseFor(service)
	if trouble != "" {
		return nil // The database check reports the missing bootstrap input.
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return relayCheck(service, "") // No accepted baseline exists before first start.
	}
	status, err := recordedConfiguration(ctx, path)
	if err != nil {
		return []Result{fail(Hubd, check, err.Error(), rule, nil)}
	}
	if status == nil {
		return append(relayCheck(service, ""), warn(Hubd, check, "No accepted configuration baseline has been recorded yet.", rule, nil))
	}
	effective := *service
	effective.Env = maps.Clone(status.Accepted)
	effective.Env["DISTRIBUTED_RELAY_LISTEN"] = service.Env["DISTRIBUTED_RELAY_LISTEN"]
	results := relayCheck(&effective, status.ObservedAt)
	if len(status.Differences) == 0 {
		return append(results, pass(Hubd, check, "The startup configuration matched at "+status.ObservedAt+".", rule))
	}
	repair := &Repair{
		What:                  "restore the accepted values in the service environment file and restart hubd; migrating dependent state to new values requires a setting-specific migration",
		NeedsPrivilege:        service.Active == setup.System,
		ConfigurationRevision: status.Revision,
	}
	evidence := []string{"last startup observation: " + status.ObservedAt}
	fileValues, err := setup.ReadEnv(service.EnvPath)
	canRestore := err == nil
	for _, diff := range status.Differences {
		evidence = append(evidence, fmt.Sprintf("%s: accepted %q; desired %q", diff.Key, diff.Accepted, diff.Desired))
		// The doctor only edits a file that demonstrably holds the observed
		// pending value. Defaults, flags and service overrides are not this file.
		if value, present := fileValues[diff.Key]; !present || store.CanonicalConfigurationValue(diff.Key, value) != diff.Desired {
			canRestore = false
		}
	}
	if canRestore {
		hash, err := configurationFileHash(service.EnvPath)
		if err != nil {
			return []Result{fail(Hubd, check, err.Error(), rule, nil)}
		}
		repair.ConfigurationFileHash = hash
		repair.Remedy = RestoreHubConfiguration
	} else {
		repair.What = "restore the accepted values in the effective startup inputs and restart hubd; the environment file does not contain all observed desired values, so check flags and service overrides"
	}
	return append(results, warn(Hubd, check, fmt.Sprintf("%d desired configuration changes remain unapplied; hubd uses accepted values.", len(status.Differences)), rule, repair, evidence...))
}

// RestoreHubConfigurationFile restores only the explicitly observed pending
// entries. It never writes the hub database or approves a state migration.
func RestoreHubConfigurationFile(ctx context.Context, database, envPath, revision, fileHash string) error {
	// Defend the installed files against ambiguous privileged-child arguments.
	if !filepath.IsAbs(database) || !filepath.IsAbs(envPath) {
		return errors.New("configuration restoration requires absolute database and environment paths")
	}
	status, err := recordedConfiguration(ctx, database)
	if err != nil {
		return err
	}
	if status == nil || status.Revision != revision || len(status.Differences) == 0 {
		return errors.New("hub configuration changed since the repair was planned; run doctor check again")
	}
	hash, err := configurationFileHash(envPath)
	if err != nil {
		return err
	}
	if hash != fileHash {
		return errors.New("environment file changed since the repair was planned; run doctor check again")
	}
	current, err := setup.ReadEnv(envPath)
	if err != nil {
		return fmt.Errorf("read startup settings: %w", err)
	}
	patch := map[string]string{}
	for _, diff := range status.Differences {
		if value, present := current[diff.Key]; !present || store.CanonicalConfigurationValue(diff.Key, value) != diff.Desired {
			return fmt.Errorf("%s is not the observed desired value in the environment file", diff.Key)
		}
		patch[diff.Key] = diff.Accepted
	}
	if err := setup.MergeEnv(envPath, patch); err != nil {
		return fmt.Errorf("restore accepted startup settings: %w", err)
	}
	return nil
}
