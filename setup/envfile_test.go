package setup_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The environment file is edited, not generated. The file that ships is mostly
// the paragraphs explaining each setting, and an operator who ran `setup` on a
// machine they had configured by hand should find their own notes still in it.

// shipped is the shape of the file the packages install: comments, commented-out
// examples, and a couple of settings actually made.
const shipped = `# A node's configuration.
#
# Nothing here is required.

# The hub's enrollment endpoint.
#DISTRIBUTED_HUB=wss://hub.example/enroll

# Where checkouts go.
DISTRIBUTED_PROJECT_DIR=/home/you/projects

# Where the node's own API listens.
DISTRIBUTED_ADDR=127.0.0.1:7777
`

func write(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "node.env")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}

	return path
}

func read(t *testing.T, path string) string {
	t.Helper()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	return string(raw)
}

func TestAnExistingSettingIsReplacedWhereItStands(t *testing.T) {
	path := write(t, shipped)

	if err := setup.MergeEnv(path, map[string]string{
		"DISTRIBUTED_PROJECT_DIR": "/srv/work",
	}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	want := `# A node's configuration.
#
# Nothing here is required.

# The hub's enrollment endpoint.
#DISTRIBUTED_HUB=wss://hub.example/enroll

# Where checkouts go.
DISTRIBUTED_PROJECT_DIR=/srv/work

# Where the node's own API listens.
DISTRIBUTED_ADDR=127.0.0.1:7777
`
	if got := read(t, path); got != want {
		t.Errorf("file =\n%s\nwant\n%s", got, want)
	}
}

// A commented-out example is documentation, not configuration. Uncommenting one
// in place would delete the sentence above it that says what the setting is for,
// so the new value is appended and the example stays.
func TestACommentedExampleIsLeftAloneAndTheSettingIsAppended(t *testing.T) {
	path := write(t, shipped)

	if err := setup.MergeEnv(path, map[string]string{
		"DISTRIBUTED_HUB": "wss://hub.internal/enroll",
	}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	got := read(t, path)
	if !strings.Contains(got, "#DISTRIBUTED_HUB=wss://hub.example/enroll") {
		t.Errorf("the example was lost:\n%s", got)
	}
	if !strings.Contains(got, "DISTRIBUTED_HUB=wss://hub.internal/enroll\n") {
		t.Errorf("the setting was not made:\n%s", got)
	}

	values, err := setup.ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}
	if values["DISTRIBUTED_HUB"] != "wss://hub.internal/enroll" {
		t.Errorf("DISTRIBUTED_HUB = %q, want the one just written", values["DISTRIBUTED_HUB"])
	}
}

func TestAFileThatIsNotThereIsWritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "node.env")

	if err := setup.MergeEnv(path, map[string]string{
		"DISTRIBUTED_HUB":  "wss://hub.example/enroll",
		"DISTRIBUTED_NAME": "beefy-vm",
	}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	values, err := setup.ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}
	want := map[string]string{
		"DISTRIBUTED_HUB":  "wss://hub.example/enroll",
		"DISTRIBUTED_NAME": "beefy-vm",
	}
	if !reflect.DeepEqual(values, want) {
		t.Errorf("settings = %v, want %v", values, want)
	}
}

// Written twice with the same values, the file must not grow: a command an
// operator can run again is a command that has to be idempotent.
func TestWritingTheSameSettingsTwiceChangesNothing(t *testing.T) {
	path := write(t, shipped)
	settings := map[string]string{
		"DISTRIBUTED_HUB":         "wss://hub.example/enroll",
		"DISTRIBUTED_PROJECT_DIR": "/srv/work",
	}

	if err := setup.MergeEnv(path, settings); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}
	once := read(t, path)

	if err := setup.MergeEnv(path, settings); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}
	if twice := read(t, path); twice != once {
		t.Errorf("the second write changed the file:\n%s\nwas\n%s", twice, once)
	}
}

// An empty value is a setting removed, not one set to nothing. systemd reads
// `NAME=` as the empty string, and for every setting here that means something
// different from unset — an empty path is not the default path.
func TestAnEmptyValueRemovesTheSetting(t *testing.T) {
	path := write(t, shipped)

	if err := setup.MergeEnv(path, map[string]string{"DISTRIBUTED_ADDR": ""}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	values, err := setup.ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}
	if _, still := values["DISTRIBUTED_ADDR"]; still {
		t.Errorf("DISTRIBUTED_ADDR is still set: %v", values)
	}
	if !strings.Contains(read(t, path), "# Where the node's own API listens.") {
		t.Error("the comment above it went with it")
	}
}

// The system unit runs as another user, so a file this rewrites has to keep the
// mode the package gave it. A daemon that cannot read its own configuration
// comes up with none.
func TestTheModeOfAnExistingFileIsKept(t *testing.T) {
	path := write(t, shipped)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	if err := setup.MergeEnv(path, map[string]string{"DISTRIBUTED_NAME": "beefy"}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o640 {
		t.Errorf("mode = %v, want 0640", got)
	}
}

func TestReadingAFileThatIsNotThereIsNoSettings(t *testing.T) {
	values, err := setup.ReadEnv(filepath.Join(t.TempDir(), "absent.env"))
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}
	if len(values) != 0 {
		t.Errorf("settings = %v, want none", values)
	}
}

// A file that sets one name twice is what hand-editing produces, and systemd
// takes the last assignment. Replacing the first and leaving the second would
// write the new value, report it, and leave the daemon reading the old one.
func TestANameAssignedTwiceEndsUpSaidOnce(t *testing.T) {
	path := write(t, `DISTRIBUTED_HUB=wss://old/enroll
# something in between
DISTRIBUTED_HUB=wss://older/enroll
DISTRIBUTED_NAME=beefy
`)

	if err := setup.MergeEnv(path, map[string]string{
		"DISTRIBUTED_HUB": "wss://new/enroll",
	}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	if got := strings.Count(read(t, path), "DISTRIBUTED_HUB="); got != 1 {
		t.Errorf("DISTRIBUTED_HUB is assigned %d times:\n%s", got, read(t, path))
	}

	values, err := setup.ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}
	if values["DISTRIBUTED_HUB"] != "wss://new/enroll" {
		t.Errorf("DISTRIBUTED_HUB = %q, want the new one", values["DISTRIBUTED_HUB"])
	}
	if values["DISTRIBUTED_NAME"] != "beefy" {
		t.Errorf("DISTRIBUTED_NAME = %q, want the setting beside it untouched",
			values["DISTRIBUTED_NAME"])
	}
}

// Removing one has to take every assignment of it too, or the survivor becomes
// the setting.
func TestRemovingANameAssignedTwiceRemovesBoth(t *testing.T) {
	path := write(t, "DISTRIBUTED_ADDR=127.0.0.1:7777\nDISTRIBUTED_ADDR=0.0.0.0:7777\n")

	if err := setup.MergeEnv(path, map[string]string{"DISTRIBUTED_ADDR": ""}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	values, err := setup.ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}
	if _, still := values["DISTRIBUTED_ADDR"]; still {
		t.Errorf("DISTRIBUTED_ADDR survived: %v", values)
	}
}

// A value that would not survive being read back plainly is quoted, and one that
// was already quoted reads without them — otherwise a configured origin comes
// back with quotes on it and matches no browser.
func TestValuesThatNeedQuotingSurviveARoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.env")

	for _, value := range []string{
		"/home/some one/projects",
		"a#b",
		`say "hello"`,
		`a\\backslash`,
		"plain",
	} {
		if err := setup.MergeEnv(path, map[string]string{
			"DISTRIBUTED_PROJECT_DIR": value,
		}); err != nil {
			t.Fatalf("MergeEnv %q: %v", value, err)
		}

		values, err := setup.ReadEnv(path)
		if err != nil {
			t.Fatalf("ReadEnv: %v", err)
		}
		if got := values["DISTRIBUTED_PROJECT_DIR"]; got != value {
			t.Errorf("round trip of %q gave %q\n%s", value, got, read(t, path))
		}
	}
}

func TestAnAlreadyQuotedValueReadsWithoutTheQuotes(t *testing.T) {
	path := write(t, "DISTRIBUTED_ORIGINS=\"https://app.example\"\nDISTRIBUTED_NAME='beefy'\n")

	values, err := setup.ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}
	if values["DISTRIBUTED_ORIGINS"] != "https://app.example" {
		t.Errorf("DISTRIBUTED_ORIGINS = %q, want it unquoted", values["DISTRIBUTED_ORIGINS"])
	}
	if values["DISTRIBUTED_NAME"] != "beefy" {
		t.Errorf("DISTRIBUTED_NAME = %q, want it unquoted", values["DISTRIBUTED_NAME"])
	}
}

// `export NAME=value` is shell habit rather than this format, and systemd reads
// neither the export nor a second assignment appended below it. Taking the name
// as written is what keeps one line saying what the setting is.
func TestAnExportedSettingIsStillThatSetting(t *testing.T) {
	path := write(t, "export DISTRIBUTED_HUB=wss://old/enroll\n")

	if err := setup.MergeEnv(path, map[string]string{
		"DISTRIBUTED_HUB": "wss://new/enroll",
	}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	if got := strings.Count(read(t, path), "DISTRIBUTED_HUB="); got != 1 {
		t.Errorf("DISTRIBUTED_HUB is assigned %d times:\n%s", got, read(t, path))
	}
	values, err := setup.ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}
	if values["DISTRIBUTED_HUB"] != "wss://new/enroll" {
		t.Errorf("DISTRIBUTED_HUB = %q, want the new one", values["DISTRIBUTED_HUB"])
	}
}

// systemd treats a backslash as an escape outside quotes as well as inside — its
// parser reaches VALUE_ESCAPE straight from VALUE — so a hand-written
// `FOO=C:\work` reaches the daemon as `C:work`. This package has to read it the
// same way, or the two disagree about a file they are both looking at.
//
// Nothing written here is ever in that shape: `quoted` puts a backslash in
// quotes. This is only about reading what somebody typed.
func TestABackslashIsReadTheWaySystemdReadsIt(t *testing.T) {
	path := write(t, "DISTRIBUTED_PROJECT_DIR=C:\\work\nDISTRIBUTED_NAME=\"kept\\\\safe\"\n")

	values, err := setup.ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}
	if got := values["DISTRIBUTED_PROJECT_DIR"]; got != "C:work" {
		t.Errorf("unquoted value = %q, want %q — what the daemon will see", got, "C:work")
	}
	if got := values["DISTRIBUTED_NAME"]; got != `kept\safe` {
		t.Errorf("quoted value = %q, want %q", got, `kept\safe`)
	}
}
