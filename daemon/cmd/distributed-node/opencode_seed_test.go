package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodeserver/locatetest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodetest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/internal/testexec"
)

// installStoreCreatingOpenCode installs a scripted opencode that answers
// Locate's queries and, for `api get /api/info --standalone`, records the call and
// creates OpenCode's store from a migrated template when the store is absent,
// as the real CLI does. With $STORE_INIT_EXIT set it exits with that code and
// creates nothing.
func installStoreCreatingOpenCode(t *testing.T, located locatetest.Paths) (path, record string) {
	t.Helper()
	// The test's PATH holds only the scripted opencode.
	tools := map[string]string{}
	for _, name := range []string{"bash", "mkdir", "cp"} {
		found, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		tools[name] = found
	}
	template := filepath.Join(t.TempDir(), "template.db")
	opencodetest.Store(t, template)
	record = filepath.Join(t.TempDir(), "record")
	dir := t.TempDir()
	testexec.Write(t, filepath.Join(dir, "opencode"), "#!"+tools["bash"]+"\n"+locatetest.Answers(t, located)+`if [ "$*" = "api get /api/info --standalone" ]; then
  echo "$*" >> '`+record+`'
	printf '%s' "$STORE_INIT_STDOUT"
  printf '%s' "$STORE_INIT_STDERR" >&2
  if [ -n "$STORE_INIT_EXIT" ]; then exit "$STORE_INIT_EXIT"; fi
  if [ ! -e '`+located.Database+`' ]; then '`+tools["mkdir"]+`' -p '`+filepath.Dir(located.Database)+`' && '`+tools["cp"]+`' '`+template+`' '`+located.Database+`'; fi
  exit 0
fi
echo "scripted opencode does not answer: $*" >&2
exit 2
`)
	return dir, record
}

func TestOpenCodeSeedCommandSeedsTheStoreOpenCodeCreated(t *testing.T) {
	home := t.TempDir()
	located := locatetest.InHome(home)
	t.Setenv("HOME", home)
	path, record := installStoreCreatingOpenCode(t, located)
	t.Setenv("PATH", path)
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"chatgpt_account_id":"fixture-account"}`))
	host := oauthgrant.Grant{Access: header + "." + claims + "." + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x51}, 64)), Refresh: "host-fixture-refresh-never-forwarded"}
	registry, err := oauthgrant.NewSentinelStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pair, err := registry.For("topic-cli-fixture", "openai", sandbox.TokenShapeJWT, host)
	if err != nil {
		t.Fatal("register native JWT fixture failed")
	}
	held, err := registry.Held("topic-cli-fixture")
	if err != nil || !slices.Contains(held, pair.Access) || !slices.Contains(held, pair.Refresh) {
		t.Fatal("fixture sentinels were not registered")
	}
	seed, err := vm.OpenCodeSeedFor(sandbox.OAuthGrant{OAuth: sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: "openai"}}, CredentialID: "cred_0123456789abABCDEFGHIJKLMN", MethodID: "chatgpt-headless", AccessSentinel: pair.Access, RefreshSentinel: pair.Refresh, ExpiresAt: uint64(time.Now().Add(time.Hour).UnixMilli()), HostFields: map[string]any{"accountID": "fixture-account"}})
	if err != nil {
		t.Fatal(err)
	}
	request := vm.OpenCodeGuestRequest{Seeds: []vm.OpenCodeSeed{seed}}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte(host.Access)) || bytes.Contains(body, []byte(host.Refresh)) {
		t.Fatal("host fixture credential reached command stdin")
	}
	database := located.Database
	command := opencodeSeedCommand()
	var output bytes.Buffer
	command.SilenceErrors, command.SilenceUsage = true, true
	command.SetIn(bytes.NewReader(body))
	command.SetOut(&output)
	command.SetErr(&output)
	// OpenCode fails, or exits without creating its store: the initializer
	// fails and never creates the store itself.
	if err := os.MkdirAll(filepath.Dir(database), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, exit := range []string{"3", "0"} {
		output.Reset()
		const nativeDiagnostic = "unexpected native initializer failure: opening '/fixture/store': permission denied"
		const password = "fixture-native-service-password"
		t.Setenv("OPENCODE_PASSWORD", password)
		t.Setenv("STORE_INIT_STDERR", strings.Repeat("native startup context\n", 4096)+nativeDiagnostic+" password="+password)
		t.Setenv("STORE_INIT_STDOUT", `native context: {"message":"quoted stdout"}`)
		t.Setenv("STORE_INIT_EXIT", exit)
		command := opencodeSeedCommand()
		command.SilenceErrors, command.SilenceUsage = true, true
		command.SetIn(bytes.NewReader(body))
		command.SetOut(&output)
		command.SetErr(&output)
		failed := command.ExecuteContext(t.Context())
		if failed == nil || !strings.Contains(failed.Error(), "create OpenCode guest store: ") {
			t.Fatalf("store initializer exit %s: seeded a store OpenCode has not created: %v", exit, failed)
		}
		if strings.Contains(failed.Error(), password) || output.Len() != 0 {
			t.Fatal("initializer exposed the native service password or emitted a separate diagnostic payload")
		}
		for _, detail := range []string{"api get /api/info --standalone", "stdout", `{"message":"quoted stdout"}`} {
			if !strings.Contains(failed.Error(), detail) {
				t.Fatalf("initializer omitted %q: %v", detail, failed)
			}
		}
		if !strings.Contains(failed.Error(), nativeDiagnostic) || !strings.Contains(failed.Error(), "[REDACTED]") || !strings.Contains(failed.Error(), "output truncated") {
			t.Fatalf("initializer lost the native failure: %v", failed)
		}
		const diagnosticLimit = 64 << 10
		if len(failed.Error()) > diagnosticLimit+4096 {
			t.Fatal("initializer did not bound native stderr")
		}
		if exit == "3" && !strings.Contains(failed.Error(), "exit status 3") {
			t.Fatalf("initializer lost the failed native exit status: %v", failed)
		}
		if exit == "0" && (!strings.Contains(failed.Error(), "exited 0") || !strings.Contains(failed.Error(), database)) {
			t.Fatalf("store validation failure lost the native result: %v", failed)
		}
		if _, err := os.Stat(database); !os.IsNotExist(err) {
			t.Fatalf("initializer created the native store: %v", err)
		}
	}
	t.Setenv("STORE_INIT_EXIT", "")
	output.Reset()
	command = opencodeSeedCommand()
	command.SetIn(bytes.NewReader(body))
	command.SetOut(&output)
	command.SetErr(&output)
	if err := command.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatal("initializer wrote credential output")
	}
	store, err := opencodecredentials.Open(t.Context(), database, opencodecredentials.ReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	selected, readErr := store.Active(t.Context(), "openai")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if readErr != nil || selected.ID != seed.CredentialID {
		t.Fatal("stdin seed not selected", readErr)
	}
	value, err := selected.Value.OAuth()
	if err != nil {
		t.Fatal(err)
	}
	if value.Access != pair.Access || value.Refresh != pair.Refresh || strings.Count(value.Access, ".") != 2 {
		t.Fatal("command changed registered JWT sentinel values")
	}
	if strings.Contains(selected.Value.Raw(), host.Access) || strings.Contains(selected.Value.Raw(), host.Refresh) {
		t.Fatal("host fixture credential reached guest SQLite")
	}
	command = opencodeSeedCommand()
	command.SetIn(strings.NewReader(`{"configure":true,"seeds":[]}`))
	command.SetOut(&output)
	command.SetErr(&output)
	if err := command.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, err = opencodecredentials.Open(t.Context(), database, opencodecredentials.ReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	retained, readErr := store.Active(t.Context(), "openai")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if readErr != nil || retained.ID != selected.ID || retained.Value.Raw() != selected.Value.Raw() || retained.TimeUpdated != selected.TimeUpdated {
		t.Fatal("configuration-only refresh changed the bound native account", readErr)
	}
	// Every run, seeding and configuration-only alike, has OpenCode open its store.
	calls, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Repeat("api get /api/info --standalone\n", 4); string(calls) != want {
		t.Fatalf("opencode store calls = %q, want %q", calls, want)
	}
}

func TestOpenCodeSeedVersionCheckDoesNotReadInputOrCreateStore(t *testing.T) {
	home := t.TempDir()
	located := locatetest.InHome(home)
	t.Setenv("HOME", home)
	path, record := installStoreCreatingOpenCode(t, located)
	t.Setenv("PATH", path)
	command := opencodeSeedCommand()
	command.SetArgs([]string{"--check-version"})
	command.SetIn(strings.NewReader("not an initialization request"))
	if err := command.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{record, located.Database} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("version check initialized the store: %v", err)
		}
	}
}

func TestOpenCodeSeedVersionCheckUsesNativeVersionPolicy(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	testexec.Write(t, filepath.Join(dir, "opencode"), "#!"+bash+"\n"+`[ "$*" = --version ] || exit 9
printf '%s' "$VERSION_OUTPUT"
`)
	t.Setenv("PATH", dir)
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		output string
		valid  bool
	}{
		{"opencode v2.2.6\n", true},
		{"2.2.6\n", true},
		{"v2.2.6\n", true},
		{"opencode v2.3.0\n", true},
		{"opencode v2.2.4\n", false},
		{"opencode v2.2.6-beta.1\n", false},
		{"opencode v2.2.6\nunexpected output", false},
		{"unknown", false},
	} {
		t.Run(tc.output, func(t *testing.T) {
			t.Setenv("VERSION_OUTPUT", tc.output)
			command := opencodeSeedCommand()
			command.SetArgs([]string{"--check-version"})
			command.SetIn(strings.NewReader("not an initialization request"))
			err := command.ExecuteContext(t.Context())
			if (err == nil) != tc.valid {
				t.Fatalf("guest version check for %q: %v, want supported=%v", tc.output, err, tc.valid)
			}
		})
	}
}

func TestOpenCodeSeedCommandRejectsMalformedInputWithoutEcho(t *testing.T) {
	const secret = "real-secret-must-not-appear"
	command := opencodeSeedCommand()
	var output bytes.Buffer
	command.SilenceErrors = true
	command.SilenceUsage = true
	command.SetOut(&output)
	command.SetErr(&output)
	command.SetIn(strings.NewReader(`{"seeds":[{"access":"` + secret + `"}]}`))
	err := command.ExecuteContext(t.Context())
	if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(output.String(), secret) {
		t.Fatal("malformed input was accepted or echoed")
	}
}

// A topic that gains OpenCode work after its first preparation reaches the
// initializer first through a configuration refresh, with no store yet.
func TestOpenCodeSeedCommandConfigRefreshHasOpenCodeCreateTheStore(t *testing.T) {
	home := t.TempDir()
	located := locatetest.InHome(home)
	t.Setenv("HOME", home)
	path, record := installStoreCreatingOpenCode(t, located)
	t.Setenv("PATH", path)
	config, database := located.Config, located.Database
	routing := filepath.Join(config, vm.OpenCodeGuestPackageDirectory, "oauth-routing.json")
	if err := os.MkdirAll(filepath.Dir(routing), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(routing, []byte(`{"anthropicGrant":"withdrawn-sentinel"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(config, "opencode.json")
	if err := os.WriteFile(global, []byte(`{"model":"other/chosen","plugins":["@private/plugin","-opencode.tool.shell"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	command := opencodeSeedCommand()
	var output bytes.Buffer
	command.SilenceErrors, command.SilenceUsage = true, true
	command.SetIn(strings.NewReader(`{"configure":true,"seeds":[]}`))
	command.SetOut(&output)
	command.SetErr(&output)
	if err := command.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatal("configuration reconciliation wrote credential output")
	}
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("configuration refresh did not have OpenCode open its store: %v", err)
	}
	if err := vm.PrepareOpenCodeGuestStore(t.Context(), database); err != nil {
		t.Fatalf("configuration refresh left no valid native store: %v", err)
	}
	if _, err := os.Stat(routing); !os.IsNotExist(err) {
		t.Fatal("configuration refresh retained withdrawn routing")
	}
	body, err := os.ReadFile(global)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Model   string `json:"model"`
		Plugins []any  `json:"plugins"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	declared := map[string]any{"package": filepath.Dir(routing)}
	if document.Model != "other/chosen" || len(document.Plugins) != 3 || document.Plugins[0] != "@private/plugin" || document.Plugins[1] != "-opencode.tool.shell" || !reflect.DeepEqual(document.Plugins[2], declared) {
		t.Fatalf("configuration reconciliation changed operator settings: %s", body)
	}
}

func TestOpenCodeSeedConfigDirRejectsAnAbsentOrUnsupportedOpenCode(t *testing.T) {
	home := t.TempDir()
	located := locatetest.InHome(home)
	t.Setenv("HOME", home)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	unsupported := t.TempDir()
	testexec.Write(t, filepath.Join(unsupported, "opencode"), "#!"+bash+"\necho 'opencode v1.4.0'\n")
	for _, tc := range []struct {
		name, path, want, err string
	}{
		{"present", locatetest.Install(t, located), located.Config, ""},
		{"absent", t.TempDir(), "", "resolve OpenCode guest store"},
		{"unsupported", unsupported, "", "is not supported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PATH", tc.path)
			command := opencodeSeedCommand()
			var stdout, stderr bytes.Buffer
			command.SilenceErrors, command.SilenceUsage = true, true
			command.SetArgs([]string{"--config-dir"})
			command.SetOut(&stdout)
			command.SetErr(&stderr)
			err := command.ExecuteContext(t.Context())
			if tc.err == "" && err != nil {
				t.Fatal(err)
			}
			if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("error %v, want one containing %q", err, tc.err)
			}
			if stdout.String() != tc.want {
				t.Fatalf("stdout %q, want %q", stdout.String(), tc.want)
			}
		})
	}
}
