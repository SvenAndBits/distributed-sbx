package sandbox_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// checkout writes files into a fresh temp directory standing in for the host
// checkout, and answers with its path. A real directory and real files: the
// loaders' whole job is reading an operator's checkout, and a fake filesystem
// would be testing the fake.
func checkout(t *testing.T, files map[string]string) string {
	t.Helper()

	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// config parses a sandbox.yaml body against the shipped catalog, so every test
// below runs on a config that went through the real validation.
func config(t *testing.T, body string) *sandbox.Config {
	t.Helper()

	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := sandbox.Parse([]byte(body), catalog)
	if err != nil {
		t.Fatalf("parse the config under test: %v", err)
	}
	return cfg
}

// TestLoadEnvMergeOrder: files are merged in the order they are declared, and
// inline `env.vars` win over all of them — the precedence SBX-04 states and the
// only one a reader of the file could guess.
func TestLoadEnvMergeOrder(t *testing.T) {
	t.Parallel()

	dir := checkout(t, map[string]string{
		"base.env": "REGION=eu\nTIER=free\nSHARED=from-base\n",
		"prod.env": "TIER=paid\nSHARED=from-prod\n",
	})
	cfg := config(t, `
env:
  vars:
    SHARED: from-vars
  files:
    - path: base.env
    - path: prod.env
`)

	env, err := cfg.LoadEnv(dir)
	if err != nil {
		t.Fatalf("LoadEnv: %v", err)
	}
	if got := env["REGION"]; got != "eu" {
		t.Errorf("REGION = %q, want the value only the first file sets", got)
	}
	if got := env["TIER"]; got != "paid" {
		t.Errorf("TIER = %q, want the later file's value", got)
	}
	if got := env["SHARED"]; got != "from-vars" {
		t.Errorf("SHARED = %q, want the inline value to win over both files", got)
	}
}

// TestLoadEnvRequiredFileMissing: a declared file that is not there fails,
// naming it. The project said the harness needs that environment.
func TestLoadEnvRequiredFileMissing(t *testing.T) {
	t.Parallel()

	dir := checkout(t, nil)
	cfg := config(t, "env:\n  files:\n    - path: config/app.env\n")

	_, err := cfg.LoadEnv(dir)
	if err == nil {
		t.Fatal("LoadEnv accepted a missing required env file")
	}
	if !strings.Contains(err.Error(), "config/app.env") {
		t.Errorf("error %q does not name the missing file", err)
	}
}

// TestLoadEnvOptionalFileMissing: `optional: true` is the project saying the
// file may be absent, and an absent one is skipped without complaint — while
// the files beside it still load.
func TestLoadEnvOptionalFileMissing(t *testing.T) {
	t.Parallel()

	dir := checkout(t, map[string]string{"base.env": "REGION=eu\n"})
	cfg := config(t, `
env:
  files:
    - path: base.env
    - path: local.env
      optional: true
`)

	env, err := cfg.LoadEnv(dir)
	if err != nil {
		t.Fatalf("LoadEnv: %v", err)
	}
	if got := env["REGION"]; got != "eu" {
		t.Errorf("REGION = %q, want the present file still to have been read", got)
	}
	if len(env) != 1 {
		t.Errorf("environment = %v, want only the present file's variable", env)
	}
}

// TestParseEnvFileFormat pins what an operator may write: comments, blanks, an
// `export` prefix, surrounding quotes, and a value with an `=` in it.
func TestParseEnvFileFormat(t *testing.T) {
	t.Parallel()

	vars, err := sandbox.ParseEnvFile("app.env", []byte(`
# the region this topic talks to
REGION=eu

export TOKEN_HINT="a value with spaces"
QUOTED='single'
EQUALS=a=b=c
`))
	if err != nil {
		t.Fatalf("ParseEnvFile: %v", err)
	}
	want := map[string]string{
		"REGION":     "eu",
		"TOKEN_HINT": "a value with spaces",
		"QUOTED":     "single",
		"EQUALS":     "a=b=c",
	}
	for name, value := range want {
		if vars[name] != value {
			t.Errorf("%s = %q, want %q", name, vars[name], value)
		}
	}
	if len(vars) != len(want) {
		t.Errorf("parsed %v, want exactly %v", vars, want)
	}
}

// TestParseEnvFileRejectsGarbage: a line that is not NAME=value is an error
// naming the file and the line number. A typo in a secret source is not
// something to read past.
func TestParseEnvFileRejectsGarbage(t *testing.T) {
	t.Parallel()

	for _, body := range []string{"REGION\n", "not a variable\n", "9LIVES=x\n"} {
		if _, err := sandbox.ParseEnvFile("app.env", []byte(body)); err == nil {
			t.Errorf("ParseEnvFile accepted %q", body)
		} else if !strings.Contains(err.Error(), "app.env:1") {
			t.Errorf("error %q does not name the file and line", err)
		}
	}
}

// TestParseEnvFileErrorHidesTheLine: the error for a malformed line names the
// file and the line number and nothing else. A `secrets.sources` line with a
// fumbled `=` is a secret, and this error reaches the node's log, the
// operation's diagnostics file and the hub.
func TestParseEnvFileErrorHidesTheLine(t *testing.T) {
	t.Parallel()

	const secret = "ghp_notarealtokenbutlooksliketone"
	for _, body := range []string{
		// No `=` at all, and one where the fumbled space puts the secret in
		// front of a later `=` — so it lands in the name the second branch
		// rejects, which used to be quoted too.
		"MY_TOKEN " + secret + "\n",
		"MY_TOKEN " + secret + "=trailing\n",
	} {
		_, err := sandbox.ParseEnvFile(".secrets.env", []byte(body))
		if err == nil {
			t.Fatalf("ParseEnvFile accepted %q", body)
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error %q carries the secret value", err)
		}
		if !strings.Contains(err.Error(), ".secrets.env:1") {
			t.Errorf("error %q does not name the file and line", err)
		}
	}
}

// TestLoadSecretsDeclaredValues: the declared names get their values from the
// sources, merged in order like env files are.
func TestLoadSecretsDeclaredValues(t *testing.T) {
	t.Parallel()

	dir := checkout(t, map[string]string{
		".secrets.env":       "STRIPE_KEY=sk_live_first\nOPENAI_KEY=sk-openai\n",
		".secrets.local.env": "STRIPE_KEY=sk_live_second\n",
	})
	cfg := config(t, `
secrets:
  sources:
    - .secrets.env
    - .secrets.local.env
  allow:
    STRIPE_KEY: [api.stripe.com]
    OPENAI_KEY: [api.openai.com]
`)

	values, undeclared, err := cfg.LoadSecrets(dir)
	if err != nil {
		t.Fatalf("LoadSecrets: %v", err)
	}
	if got := values["STRIPE_KEY"]; got != "sk_live_second" {
		t.Errorf("STRIPE_KEY = %q, want the later source's value", got)
	}
	if got := values["OPENAI_KEY"]; got != "sk-openai" {
		t.Errorf("OPENAI_KEY = %q, want the first source's value", got)
	}
	if len(undeclared) != 0 {
		t.Errorf("undeclared = %v, want none — every value in the sources was declared", undeclared)
	}
}

// TestLoadSecretsUndeclaredValueIsWarnedNotInjected: a value the source holds
// that nobody declared is reported by name and left behind. Not an error, and
// not injected — SBX-04 says both halves.
func TestLoadSecretsUndeclaredValueIsWarnedNotInjected(t *testing.T) {
	t.Parallel()

	dir := checkout(t, map[string]string{
		".secrets.env": "STRIPE_KEY=sk_live\nPERSONAL_KEY=not-for-this-topic\n",
	})
	cfg := config(t, `
secrets:
  sources: [.secrets.env]
  allow:
    STRIPE_KEY: [api.stripe.com]
`)

	values, undeclared, err := cfg.LoadSecrets(dir)
	if err != nil {
		t.Fatalf("LoadSecrets refused an undeclared value instead of warning: %v", err)
	}
	if _, ok := values["PERSONAL_KEY"]; ok {
		t.Error("the undeclared value was loaded for injection")
	}
	if len(undeclared) != 1 || undeclared[0] != "PERSONAL_KEY" {
		t.Errorf("undeclared = %v, want exactly [PERSONAL_KEY]", undeclared)
	}
}

// TestLoadSecretsDeclaredWithoutValue: a name in `secrets.allow` with nothing
// behind it fails, naming the name and the files the operator has to write it
// into. A VM booted with a placeholder standing for nothing fails much later,
// somewhere unrelated.
func TestLoadSecretsDeclaredWithoutValue(t *testing.T) {
	t.Parallel()

	dir := checkout(t, map[string]string{".secrets.env": "OTHER=x\n"})
	cfg := config(t, `
secrets:
  sources: [.secrets.env]
  allow:
    STRIPE_KEY: [api.stripe.com]
`)

	_, _, err := cfg.LoadSecrets(dir)
	if err == nil {
		t.Fatal("LoadSecrets accepted a declared name with no value")
	}
	if !strings.Contains(err.Error(), "STRIPE_KEY") || !strings.Contains(err.Error(), ".secrets.env") {
		t.Errorf("error %q names neither the missing name nor where it belongs", err)
	}
}

// TestLoadSecretsMissingSource: sources are gitignored, so an absent one is the
// normal shape of a checkout nobody provisioned. The honest answer names the
// file the operator has to write, rather than a missing value from a file
// nobody mentioned.
func TestLoadSecretsMissingSource(t *testing.T) {
	t.Parallel()

	dir := checkout(t, nil)
	cfg := config(t, "secrets:\n  sources: [.secrets.env]\n  allow:\n    STRIPE_KEY: [api.stripe.com]\n")

	_, _, err := cfg.LoadSecrets(dir)
	if err == nil {
		t.Fatal("LoadSecrets accepted a missing source file")
	}
	if !strings.Contains(err.Error(), ".secrets.env") {
		t.Errorf("error %q does not name the missing source", err)
	}
}

// TestLoadSecretsMissingServiceValueNamesTheService: a name a selected service
// contributed appears in no file the operator wrote, so the failure has to say
// which service asked for it. Naming the variable alone sends them looking
// through a sandbox.yaml that never mentions it.
func TestLoadSecretsMissingServiceValueNamesTheService(t *testing.T) {
	t.Parallel()

	dir := checkout(t, map[string]string{".secrets.env": "OTHER=x\n"})
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	catalog.Services["sentry"] = sandbox.Service{Static: &sandbox.StaticService{
		Env: "SENTRY_AUTH_TOKEN", Inject: []sandbox.Inject{{Domain: "sentry.io", Scheme: sandbox.SchemeBearer}},
	}}
	if err := catalog.Validate(); err != nil {
		t.Fatalf("fixture catalog: %v", err)
	}
	cfg, err := sandbox.Parse([]byte("secrets:\n  sources: [.secrets.env]\n  services: [sentry]\n"), catalog)
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = cfg.LoadSecrets(dir)
	if err == nil {
		t.Fatal("LoadSecrets accepted a selected service with no value behind it")
	}
	for _, want := range []string{"SENTRY_AUTH_TOKEN", "sentry", ".secrets.env"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

// TestOneFileOneRoleIsAlreadyRefused confirms — rather than re-implements —
// the two conflicts validation already catches, so the loaders above never see
// a file wearing two hats: an env file that is also a secret source, and a
// secret source exposed to the VM through host.expose.
func TestOneFileOneRoleIsAlreadyRefused(t *testing.T) {
	t.Parallel()

	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"env file that is also a source": `
env:
  files:
    - path: .secrets.env
secrets:
  sources: [.secrets.env]
`,
		"source exposed to the VM": `
host:
  expose: [.secrets.env]
secrets:
  sources: [.secrets.env]
`,
	} {
		if _, err := sandbox.Parse([]byte(body), catalog); err == nil {
			t.Errorf("%s: the config was accepted", name)
		}
	}
}

// TestLoadSecretsLeavesMintedNamesToTheHub: a name `integrations.secrets`
// declares has no value in the checkout by design — the hub mints it against
// an approved identity and the node fills it in before the boot. It is neither
// missing nor undeclared, and the declared names beside it still load.
func TestLoadSecretsLeavesMintedNamesToTheHub(t *testing.T) {
	t.Parallel()

	dir := checkout(t, map[string]string{".secrets.env": "STRIPE_KEY=sk_live\n"})
	cfg := config(t, `
secrets:
  sources: [.secrets.env]
  allow:
    STRIPE_KEY: [api.stripe.com]
    NPM_TOKEN: [europe-npm.pkg.dev]
integrations:
  secrets:
    - name: NPM_TOKEN
      gcp:
        serviceAccount: npm-reader@artifacts-home.iam.gserviceaccount.com
`)

	values, undeclared, err := cfg.LoadSecrets(dir)
	if err != nil {
		t.Fatalf("LoadSecrets called a minted name missing: %v", err)
	}
	if _, ok := values["NPM_TOKEN"]; ok {
		t.Error("a minted name was loaded from the checkout")
	}
	if values["STRIPE_KEY"] != "sk_live" {
		t.Errorf("values = %v, want the provisioned secret beside the minted one", values)
	}
	if len(undeclared) != 0 {
		t.Errorf("undeclared = %v, want none", undeclared)
	}
	if got := cfg.MintedSecrets(); len(got) != 1 || got[0] != "NPM_TOKEN" {
		t.Errorf("MintedSecrets = %v, want [NPM_TOKEN]", got)
	}
	// The approval pins where the value may travel, so the declaration carries
	// the `secrets.allow` entry rather than whoever offers it reading it again.
	if got := cfg.Integrations.Secrets[0].Hosts; len(got) != 1 || got[0] != "europe-npm.pkg.dev" {
		t.Errorf("declared hosts = %v, want the secrets.allow entry", got)
	}
}

// TestLoadSecretsRefusesAMintedNameWithASourceValue: two credentials under one
// name is a topic where nobody can say which one the guest is using, so the
// preparation fails naming the name and the file.
func TestLoadSecretsRefusesAMintedNameWithASourceValue(t *testing.T) {
	t.Parallel()

	dir := checkout(t, map[string]string{".secrets.env": "NPM_TOKEN=written-by-hand\n"})
	cfg := config(t, `
secrets:
  sources: [.secrets.env]
  allow:
    STRIPE_KEY: [api.stripe.com]
    NPM_TOKEN: [europe-npm.pkg.dev]
integrations:
  secrets:
    - name: NPM_TOKEN
      gcp:
        serviceAccount: npm-reader@artifacts-home.iam.gserviceaccount.com
`)

	_, _, err := cfg.LoadSecrets(dir)
	if err == nil {
		t.Fatal("LoadSecrets accepted a minted name with a value in a source")
	}
	for _, want := range []string{"NPM_TOKEN", ".secrets.env"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "written-by-hand") {
		t.Error("the error carries the secret's value")
	}
}
