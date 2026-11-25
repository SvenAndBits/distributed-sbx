//go:build opencodev2

package opencodeserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	_ "modernc.org/sqlite" // the pinned OpenCode's store
)

// TestLocateWithPinnedOpenCode runs Locate against the pinned CLI in a
// temporary home: the defaults, the client's XDG and OpenCode overrides, and
// the env `opencode service set env` stores.
func TestLocateWithPinnedOpenCode(t *testing.T) {
	binary, err := filepath.Abs(os.Getenv("OPENCODE_V2_BINARY"))
	if err != nil || os.Getenv("OPENCODE_V2_BINARY") == "" {
		t.Fatal("OPENCODE_V2_BINARY must name the pinned standalone CLI; run make opencode-v2-proof")
	}
	home := t.TempDir()
	base := []string{"PATH=" + filepath.Dir(binary) + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + home}

	location, err := Locate(t.Context(), base, nil)
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(home, ".local", "share", "opencode")
	if location.Database != filepath.Join(data, "opencode.db") || location.DataDirectory != data || location.ConfigDir != filepath.Join(home, ".config", "opencode") || location.StateDirectory != filepath.Join(home, ".local", "state", "opencode") {
		t.Fatalf("wrong default location: %+v", location)
	}

	custom := append(slices.Clone(base), "XDG_DATA_HOME="+filepath.Join(home, "data"), "XDG_STATE_HOME="+filepath.Join(home, "state"), "OPENCODE_CONFIG_DIR="+filepath.Join(home, "custom"), "OPENCODE_DB=client.db")
	location, err = Locate(t.Context(), custom, nil)
	if err != nil {
		t.Fatal(err)
	}
	if location.Database != filepath.Join(home, "data", "opencode", "client.db") || location.ConfigDir != filepath.Join(home, "custom") || location.StateDirectory != filepath.Join(home, "state", "opencode") {
		t.Fatalf("client environment not applied: %+v", location)
	}

	// The service configuration lives in the client's configuration directory.
	set := exec.CommandContext(t.Context(), binary, "service", "set", "env", "OPENCODE_DB", "service.db")
	set.Env = custom
	if output, err := set.CombinedOutput(); err != nil {
		t.Fatalf("opencode service set env: %v: %s", err, output)
	}
	location, err = Locate(t.Context(), custom, nil)
	if err != nil {
		t.Fatal(err)
	}
	if location.Database != filepath.Join(home, "data", "opencode", "service.db") || !slices.Contains(location.Env, "OPENCODE_DB=service.db") || slices.Contains(location.Env, "OPENCODE_DB=client.db") {
		t.Fatalf("service env not applied: %+v", location)
	}

	if _, err := Locate(t.Context(), append(slices.Clone(base), "OPENCODE_DB=:memory:"), nil); err == nil || !strings.Contains(err.Error(), "`opencode debug paths` reports db \":memory:\", not an absolute path") {
		t.Fatalf("in-memory store: %v, want the not-an-absolute-path error", err)
	}
}

// TestCreateStoreWithPinnedOpenCode has the pinned CLI create its store, then
// runs CreateStore again over a store with rows: the rows stay.
func TestCreateStoreWithPinnedOpenCode(t *testing.T) {
	binary, err := filepath.Abs(os.Getenv("OPENCODE_V2_BINARY"))
	if err != nil || os.Getenv("OPENCODE_V2_BINARY") == "" {
		t.Fatal("OPENCODE_V2_BINARY must name the pinned standalone CLI; run make opencode-v2-proof")
	}
	env := []string{"PATH=" + filepath.Dir(binary) + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	location, err := Locate(t.Context(), env, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := location.RequireStore(); err == nil {
		t.Fatal("precondition: a new home already has an OpenCode store")
	}
	if err := location.CreateStore(t.Context()); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(location.DataDirectory, "log", "opencode.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "database schema bootstrap completed") {
		t.Fatalf("store initialization did not complete native database bootstrap: %s", log)
	}
	if strings.Contains(string(log), "location services booted") {
		t.Fatalf("store initialization booted location services and their plugin activation: %s", log)
	}
	db, err := sql.Open("sqlite", location.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := db.ExecContext(t.Context(), "INSERT INTO kv (key, value, time_created, time_updated) VALUES ('distributed-test', 'kept', 1, 1)"); err != nil {
		t.Fatal(err)
	}
	if err := location.CreateStore(t.Context()); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := db.QueryRowContext(t.Context(), "SELECT value FROM kv WHERE key = 'distributed-test'").Scan(&value); err != nil || value != "kept" {
		t.Fatalf("row after a second CreateStore = %q, %v", value, err)
	}
	t.Run("invalid-store", func(t *testing.T) {
		invalid := location
		invalid.Database = filepath.Join(t.TempDir(), "invalid.db")
		const original = "invalid database content must be preserved"
		if err := os.WriteFile(invalid.Database, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		err := invalid.CreateStore(t.Context())
		if err == nil {
			t.Fatal("native initialization accepted a corrupt database")
		}
		for _, detail := range []string{"api get /api/info --standalone", "exit status 1", "file is not a database"} {
			if !strings.Contains(err.Error(), detail) {
				t.Fatalf("native store error omitted %q: %v", detail, err)
			}
		}
		if body, err := os.ReadFile(invalid.Database); err != nil || string(body) != original {
			t.Fatalf("failed initialization changed existing store content: %q, %v", body, err)
		}
	})
}

func TestCreateStoreDoesNotLoadHarnessConfiguration(t *testing.T) {
	binary, err := filepath.Abs(os.Getenv("OPENCODE_V2_BINARY"))
	if err != nil || os.Getenv("OPENCODE_V2_BINARY") == "" {
		t.Fatal("OPENCODE_V2_BINARY must name the pinned standalone CLI; run make opencode-v2-proof")
	}
	home := t.TempDir()
	plugin := filepath.Join(home, "initializer-plugin")
	marker := filepath.Join(home, "plugin-loaded")
	if err := os.Mkdir(plugin, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"package.json": `{"name":"initializer-plugin","type":"module","exports":{".":"./index.js"}}`,
		"index.js":     fmt.Sprintf(`import { writeFileSync } from "node:fs"; import { Plugin } from "@opencode/plugin"; writeFileSync(%q, "loaded"); export default Plugin.define({ id: "initializer-plugin", async setup() {} });`, marker),
	} {
		if err := os.WriteFile(filepath.Join(plugin, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	config, err := json.Marshal(map[string]any{"plugins": []map[string]string{{"package": plugin}}})
	if err != nil {
		t.Fatal(err)
	}
	explicit := filepath.Join(home, "explicit.json")
	project := filepath.Join(home, "opencode.json")
	configDir := filepath.Join(home, "custom-config")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(configDir, "opencode.json")
	for _, file := range []string{global, explicit, project} {
		if err := os.WriteFile(file, config, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{
		"PATH=" + filepath.Dir(binary) + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + home,
		"OPENCODE_CONFIG_DIR=" + configDir, "OPENCODE_CONFIG=" + explicit, "OPENCODE_CONFIG_CONTENT=" + string(config),
		"OPENCODE_DB=" + filepath.Join(home, "custom.db"), "OPENCODE_DISABLE_MODELS_FETCH=1",
	}
	location, err := Locate(t.Context(), env, nil)
	if err != nil {
		t.Fatal(err)
	}
	before := slices.Clone(location.Env)
	if err := location.RequireStore(); err == nil {
		t.Fatal("precondition: a new home already has an OpenCode store")
	}
	if err := location.CreateStore(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("store initialization loaded a configured plugin: %v", err)
	}
	if !slices.Equal(location.Env, before) || location.Database != filepath.Join(home, "custom.db") {
		t.Fatal("store initialization changed the native environment or database path")
	}
	for _, file := range []string{global, explicit, project} {
		body, err := os.ReadFile(file)
		if err != nil || string(body) != string(config) {
			t.Fatalf("store initialization changed %s: %v", file, err)
		}
	}
	// Prove the fixture is a real native plugin, rather than an ignored declaration.
	if _, err := run(t.Context(), binary, env, nil, "auth", "list", "--standalone"); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(marker); err != nil || string(body) != "loaded" {
		t.Fatalf("ordinary native initialization did not load the fixture plugin: %v", err)
	}
}
