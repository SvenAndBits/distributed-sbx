package claudedesktop

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The operator's settings: unknown keys, odd spacing, foreign SSH hosts
// before and after where the helper's entries go, a non-ASCII value.
const foreignSettings = `{
	"theme":   "dark",
	"permissions": {"allow": ["Bash(ls:*)"], "deny": []},
	"sshConfigs": [
		{ "id": "work-box", "name": "Work box", "sshHost": "work",   "sshPort": 2222 },
		{"id":"distributed-sbx/ffffffff/tpc_other_hub","name":"Another hub","sshHost":"dsbx-ffffffff-tpc_other_hub"}
	],
	"model": "opus",
	"note": "ü <tag> & co"
}
`

// loggedIn writes a login for hub into paths without going through the hub.
func loggedIn(t *testing.T, paths Paths, hub string) Credentials {
	t.Helper()
	if err := paths.ensureState(); err != nil {
		t.Fatal(err)
	}
	creds := Credentials{Hub: hub, Token: "token-" + hub, Expires: time.Now().Add(time.Hour).UTC()}
	if err := writeJSON(paths.Credentials(), creds); err != nil {
		t.Fatal(err)
	}
	return creds
}

func writeSettingsFile(t *testing.T, paths Paths, content string) {
	t.Helper()
	if err := os.MkdirAll(paths.ClaudeDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Settings(), []byte(content), 0o640); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// sshConfigs decodes the sshConfigs array of a settings text.
func sshConfigs(t *testing.T, content string) []map[string]any {
	t.Helper()
	var settings struct {
		SSHConfigs []map[string]any `json:"sshConfigs"`
	}
	if err := json.Unmarshal([]byte(content), &settings); err != nil {
		t.Fatalf("settings are not JSON: %v\n%s", err, content)
	}
	return settings.SSHConfigs
}

func newSyncer(t *testing.T, paths Paths) *Syncer {
	t.Helper()
	return &Syncer{Paths: paths, Executable: "/opt/homebrew/bin/distributed-claude-desktop", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestSyncListsEveryTopicAndKeepsTheRestOfTheSettingsByteForByte(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	hub.topic("tpc_first", "First")
	hub.topic("tpc_archived", "Put away")
	hub.topic("tpc_stopped", "Stopped one")
	archived, stopped := true, true
	if _, err := hub.store.SetTopicView(t.Context(), hub.node, "tpc_archived", storeArchived(archived)); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.store.SetTopicView(t.Context(), hub.node, "tpc_stopped", storeStopped(stopped)); err != nil {
		t.Fatal(err)
	}
	paths := testPaths(t)
	creds := loggedIn(t, paths, hub.url)
	creds.Token = hubSession(t, hub)
	if err := writeJSON(paths.Credentials(), creds); err != nil {
		t.Fatal(err)
	}
	writeSettingsFile(t, paths, foreignSettings)

	syncer := newSyncer(t, paths)
	syncer.Once(t.Context())

	got := readFile(t, paths.Settings())
	hubID := HubID(hub.url)
	entries := sshConfigs(t, got)
	if len(entries) != 5 {
		t.Fatalf("sshConfigs holds %d entries, want 2 foreign and 3 topics:\n%s", len(entries), got)
	}
	ids := map[string]map[string]any{}
	for _, entry := range entries {
		ids[entry["id"].(string)] = entry
	}
	for _, topic := range []string{"tpc_first", "tpc_archived", "tpc_stopped"} {
		entry := ids[EntryID(hubID, topic)]
		if entry == nil || entry["sshHost"] != Alias(hubID, topic) || len(entry) != 3 {
			t.Fatalf("entry of %s = %v, want id, name and sshHost %s", topic, entry, Alias(hubID, topic))
		}
	}
	if ids[EntryID(hubID, "tpc_archived")]["name"] != "Put away" {
		t.Fatalf("archived topic's entry: %v", ids[EntryID(hubID, "tpc_archived")])
	}

	// Outside the helper's entries, the file is the operator's, byte for byte.
	for _, kept := range []string{
		"{\n\t\"theme\":   \"dark\",\n\t\"permissions\": {\"allow\": [\"Bash(ls:*)\"], \"deny\": []},\n\t\"sshConfigs\": [\n\t\t{ \"id\": \"work-box\", \"name\": \"Work box\", \"sshHost\": \"work\",   \"sshPort\": 2222 },\n\t\t{\"id\":\"distributed-sbx/ffffffff/tpc_other_hub\",\"name\":\"Another hub\",\"sshHost\":\"dsbx-ffffffff-tpc_other_hub\"},\n",
		"\n\t],\n\t\"model\": \"opus\",\n\t\"note\": \"ü <tag> & co\"\n}\n",
	} {
		if !strings.Contains(got, kept) {
			t.Fatalf("settings lost the operator's text %q:\n%s", kept, got)
		}
	}
	if info, err := os.Stat(paths.Settings()); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("settings mode %v, %v; want the operator's 0640", info.Mode().Perm(), err)
	}

	// A deleted topic's entry goes; a renamed topic's entry changes its name
	// and nothing else.
	before := ids
	if _, err := hub.store.ForgetTopic(t.Context(), "tpc_stopped", hub.node); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.store.RenameTopic(t.Context(), "tpc_first", "First, renamed", "user"); err != nil {
		t.Fatal(err)
	}
	syncer.Once(t.Context())
	after := readFile(t, paths.Settings())
	entries = sshConfigs(t, after)
	if len(entries) != 4 {
		t.Fatalf("after a delete, sshConfigs holds %d entries, want 4:\n%s", len(entries), after)
	}
	for _, entry := range entries {
		id := entry["id"].(string)
		if id == EntryID(hubID, "tpc_stopped") {
			t.Fatalf("deleted topic still listed:\n%s", after)
		}
		was := before[id]
		for field, value := range entry {
			if id == EntryID(hubID, "tpc_first") && field == "name" {
				if value != "First, renamed" {
					t.Fatalf("renamed entry: %v", entry)
				}
				continue
			}
			if was[field] != value {
				t.Fatalf("entry %s field %s changed from %v to %v", id, field, was[field], value)
			}
		}
	}

	// An unchanged hub writes nothing: same file, same modification time.
	stat, err := os.Stat(paths.Settings())
	if err != nil {
		t.Fatal(err)
	}
	syncer.Once(t.Context())
	again, err := os.Stat(paths.Settings())
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(stat, again) || !stat.ModTime().Equal(again.ModTime()) {
		t.Fatal("an unchanged hub rewrote settings.json")
	}

	// Logout removes the helper's entries and nothing else.
	if err := Logout(t.Context(), paths, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if out := readFile(t, paths.Settings()); out != foreignSettings {
		t.Fatalf("after logout the settings are not the operator's:\n%s", out)
	}
}

func TestSyncLeavesInvalidSettingsAlone(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"not JSON":            "{\"sshConfigs\": [,\n",
		"not an object":       "[1, 2]\n",
		"sshConfigs no array": "{\"sshConfigs\": {\"id\": \"x\"}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub := newTestHub(t)
			hub.topic("tpc_one", "One")
			paths := testPaths(t)
			creds := loggedIn(t, paths, hub.url)
			creds.Token = hubSession(t, hub)
			if err := writeJSON(paths.Credentials(), creds); err != nil {
				t.Fatal(err)
			}
			writeSettingsFile(t, paths, content)
			before, err := os.Stat(paths.Settings())
			if err != nil {
				t.Fatal(err)
			}
			log := &logBuffer{}
			syncer := newSyncer(t, paths)
			syncer.Logger = slog.New(slog.NewTextHandler(log, nil))
			syncer.Once(t.Context())
			syncer.Once(t.Context())
			after, err := os.Stat(paths.Settings())
			if err != nil {
				t.Fatal(err)
			}
			if got := readFile(t, paths.Settings()); got != content || !os.SameFile(before, after) {
				t.Fatalf("invalid settings were rewritten: %q", got)
			}
			if strings.Count(log.String(), "Could not update Claude Desktop's settings") != 1 {
				t.Fatalf("want the problem logged once:\n%s", log.String())
			}
			// The SSH configuration is still written.
			if !strings.Contains(readFile(t, paths.SSHConfig()), "Host "+Alias(HubID(hub.url), "tpc_one")) {
				t.Fatal("ssh_config lacks the topic")
			}
		})
	}
}

// A settings file without the owner's write permission is one the operator
// froze: sync does not replace it through the rename and logs that once.
func TestSyncLeavesAReadOnlySettingsFileAlone(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	hub.topic("tpc_one", "One")
	paths := testPaths(t)
	creds := loggedIn(t, paths, hub.url)
	creds.Token = hubSession(t, hub)
	if err := writeJSON(paths.Credentials(), creds); err != nil {
		t.Fatal(err)
	}
	writeSettingsFile(t, paths, foreignSettings)
	if err := os.Chmod(paths.Settings(), 0o444); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(paths.Settings())
	if err != nil {
		t.Fatal(err)
	}
	log := &logBuffer{}
	syncer := newSyncer(t, paths)
	syncer.Logger = slog.New(slog.NewTextHandler(log, nil))
	syncer.Once(t.Context())
	syncer.Once(t.Context())
	after, err := os.Stat(paths.Settings())
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, paths.Settings()); got != foreignSettings || !os.SameFile(before, after) || after.Mode().Perm() != 0o444 {
		t.Fatalf("a read-only settings file was replaced: mode %v\n%s", after.Mode().Perm(), got)
	}
	if strings.Count(log.String(), "must be writable by its owner") != 1 {
		t.Fatalf("want the refusal logged once:\n%s", log.String())
	}
}

func TestSyncDoesNotCreateTheClaudeDirectory(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	hub.topic("tpc_one", "One")
	paths := testPaths(t)
	creds := loggedIn(t, paths, hub.url)
	creds.Token = hubSession(t, hub)
	if err := writeJSON(paths.Credentials(), creds); err != nil {
		t.Fatal(err)
	}
	newSyncer(t, paths).Once(t.Context())
	if _, err := os.Stat(paths.ClaudeDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("~/.claude: %v, want it absent", err)
	}
	if _, err := os.Stat(paths.SSHConfig()); err != nil {
		t.Fatalf("ssh_config: %v", err)
	}
}

func TestSettingsWriteKeepsAConcurrentEdit(t *testing.T) {
	t.Parallel()
	paths := testPaths(t)
	writeSettingsFile(t, paths, "{\n  \"theme\": \"dark\"\n}\n")
	edits := 0
	entries := []Entry{{ID: EntryID("abcd0123", "tpc_one"), Name: "One", SSHHost: Alias("abcd0123", "tpc_one")}}
	wrote, err := writeSettings(paths, EntryPrefix("abcd0123"), entries, func() {
		// Claude Desktop saves the operator's change between the helper's
		// read and its write.
		if edits == 0 {
			if err := os.WriteFile(paths.Settings(), []byte("{\n  \"theme\": \"light\",\n  \"model\": \"opus\"\n}\n"), 0o640); err != nil {
				t.Error(err)
			}
		}
		edits++
	})
	if err != nil || !wrote {
		t.Fatalf("write: %v, %v", wrote, err)
	}
	want := "{\n  \"theme\": \"light\",\n  \"model\": \"opus\",\n  \"sshConfigs\": [\n    {\n      \"id\": \"distributed-sbx/abcd0123/tpc_one\",\n      \"name\": \"One\",\n      \"sshHost\": \"dsbx-abcd0123-tpc_one\"\n    }\n  ]\n}\n"
	if got := readFile(t, paths.Settings()); got != want {
		t.Fatalf("settings = %q, want the edit and the entry %q", got, want)
	}
	if edits != 2 {
		t.Fatalf("recomputed %d times, want once after the edit", edits)
	}
}

// The file is read again after the new content is staged on disk, right
// before the rename: an edit saved while the temporary file was written is
// kept, and the abandoned temporary file is removed.
func TestSettingsWriteKeepsAnEditSavedAfterTheTemporaryFile(t *testing.T) {
	t.Parallel()
	paths := testPaths(t)
	writeSettingsFile(t, paths, "{\n  \"theme\": \"dark\"\n}\n")
	entries := []Entry{{ID: EntryID("abcd0123", "tpc_one"), Name: "One", SSHHost: Alias("abcd0123", "tpc_one")}}
	staged := 0
	wrote, err := writeSettings(paths, EntryPrefix("abcd0123"), entries, func() {
		staged++
		temporary, err := filepath.Glob(filepath.Join(paths.ClaudeDir(), ".settings.json.*"))
		if err != nil || len(temporary) != 1 {
			t.Errorf("temporary files when the rename is due: %v, %v; want one, written", temporary, err)
		} else if got := readFile(t, temporary[0]); !strings.Contains(got, "tpc_one") {
			t.Errorf("the temporary file holds %q, want the new content", got)
		}
		if staged == 1 {
			if err := os.WriteFile(paths.Settings(), []byte("{\n  \"theme\": \"light\"\n}\n"), 0o640); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil || !wrote {
		t.Fatalf("write: %v, %v", wrote, err)
	}
	want := "{\n  \"theme\": \"light\",\n  \"sshConfigs\": [\n    {\n      \"id\": \"distributed-sbx/abcd0123/tpc_one\",\n      \"name\": \"One\",\n      \"sshHost\": \"dsbx-abcd0123-tpc_one\"\n    }\n  ]\n}\n"
	if got := readFile(t, paths.Settings()); got != want {
		t.Fatalf("settings = %q, want the edit and the entry %q", got, want)
	}
	if staged != 2 {
		t.Fatalf("staged %d times, want twice: once before the edit, once after", staged)
	}
	if left, err := filepath.Glob(filepath.Join(paths.ClaudeDir(), ".settings.json.*")); err != nil || len(left) != 0 {
		t.Fatalf("temporary files left: %v, %v", left, err)
	}
}

func TestSettingsSpliceFormats(t *testing.T) {
	t.Parallel()
	entry := []Entry{{ID: "distributed-sbx/h/t", Name: "A <b>", SSHHost: "dsbx-h-t"}}
	for name, tc := range map[string]struct{ in, want string }{
		"empty object": {"{}\n", "{\n  \"sshConfigs\": [\n    {\n      \"id\": \"distributed-sbx/h/t\",\n      \"name\": \"A <b>\",\n      \"sshHost\": \"dsbx-h-t\"\n    }\n  ]\n}\n"},
		"compact":      {`{"a":1}`, `{"a":1,"sshConfigs":[{"id":"distributed-sbx/h/t","name":"A <b>","sshHost":"dsbx-h-t"}]}`},
		"null":         {"{\n  \"sshConfigs\": null\n}\n", "{\n  \"sshConfigs\": [\n    {\n      \"id\": \"distributed-sbx/h/t\",\n      \"name\": \"A <b>\",\n      \"sshHost\": \"dsbx-h-t\"\n    }\n  ]\n}\n"},
		"crlf":         {"{\r\n  \"a\": 1\r\n}\r\n", "{\r\n  \"a\": 1,\r\n  \"sshConfigs\": [\r\n    {\r\n      \"id\": \"distributed-sbx/h/t\",\r\n      \"name\": \"A <b>\",\r\n      \"sshHost\": \"dsbx-h-t\"\r\n    }\r\n  ]\r\n}\r\n"},
		"crlf array":   {"{\r\n  \"sshConfigs\": [\r\n    {\"id\": \"mine\"}\r\n  ]\r\n}", "{\r\n  \"sshConfigs\": [\r\n    {\"id\": \"mine\"},\r\n    {\r\n      \"id\": \"distributed-sbx/h/t\",\r\n      \"name\": \"A <b>\",\r\n      \"sshHost\": \"dsbx-h-t\"\r\n    }\r\n  ]\r\n}"},
		"empty array":  {"{\n  \"sshConfigs\": []\n}", "{\n  \"sshConfigs\": [\n    {\n      \"id\": \"distributed-sbx/h/t\",\n      \"name\": \"A <b>\",\n      \"sshHost\": \"dsbx-h-t\"\n    }\n  ]\n}"},
	} {
		got, changed, err := spliceEntries([]byte(tc.in), "distributed-sbx/h/", entry)
		if err != nil || !changed || string(got) != tc.want {
			t.Errorf("%s: %q, %v, %v; want %q", name, got, changed, err, tc.want)
		}
	}
}

// A null sshConfigs holds no host: removing nothing from it leaves the file
// as it is.
func TestSettingsSpliceLeavesANullWithoutEntries(t *testing.T) {
	t.Parallel()
	in := "{\n  \"sshConfigs\": null\n}\n"
	got, changed, err := spliceEntries([]byte(in), "distributed-sbx/h/", nil)
	if err != nil || changed || string(got) != in {
		t.Fatalf("%q, %v, %v; want the file unchanged", got, changed, err)
	}
}

// Logout leaves an empty sshConfigs array behind when the helper added the
// key: the helper keeps no record of whether the key existed before.
func TestLogoutLeavesAnEmptyArrayInSettingsWithoutTheKeyBefore(t *testing.T) {
	t.Parallel()
	hub := newTestHub(t)
	hub.topic("tpc_one", "One")
	paths := testPaths(t)
	writeSettingsFile(t, paths, "{\n  \"theme\": \"dark\"\n}\n")
	if _, err := Login(t.Context(), paths, hub.url, knownPassword(testPassword), time.Now(), noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	newSyncer(t, paths).Once(t.Context())
	if len(sshConfigs(t, readFile(t, paths.Settings()))) != 1 {
		t.Fatalf("precondition: sync did not list the topic:\n%s", readFile(t, paths.Settings()))
	}
	if err := Logout(t.Context(), paths, noWarnings(t)); err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, paths.Settings()), "{\n  \"theme\": \"dark\",\n  \"sshConfigs\": []\n}\n"; got != want {
		t.Fatalf("settings after logout = %q, want %q", got, want)
	}
}
