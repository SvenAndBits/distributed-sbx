package sandbox

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestMergeDocuments(t *testing.T) {
	file := []byte(`
image: first/image
harnesses: [claude-code]
build:
  dockerfile: Dockerfile
  args:
    FIRST: old
    SECOND: keep
network:
  allow: [API.Example.com, keep.example.com]
env:
  vars: {FIRST: old, SECOND: keep}
  files:
    - {path: .env, optional: false}
    - {path: other.env}
secrets:
  allow:
    TOKEN: [api.example.com, other.example.com]
integrations:
  secrets:
    - name: TOKEN
      gcp: {serviceAccount: first@sample-project.iam.gserviceaccount.com}
`)
	hub := []byte(`
image: later/image
harnesses: [claude-code, opencode]
build:
  target: release
  args: {FIRST: new, THIRD: added}
network:
  allow: [api.example.com:443, new.example.com]
env:
  vars: {FIRST: new}
  files:
    - {path: .env, optional: true}
    - {path: last.env}
secrets:
  allow:
    TOKEN: [API.example.com:443, new.example.com]
integrations:
  secrets:
    - name: TOKEN
      gcp: {serviceAccount: second@sample-project.iam.gserviceaccount.com}
`)
	cfg, err := Merge(file, hub)
	if err != nil {
		t.Fatal(err)
	}
	first, second := cfg.Build.Args["FIRST"], cfg.Build.Args["SECOND"]
	if cfg.Image.Const() != "later/image" || cfg.Build.Dockerfile != "Dockerfile" || cfg.Build.Target != "release" || first.Const() != "new" || second.Const() != "keep" {
		t.Fatalf("recursive build and image merge: %+v", cfg)
	}
	if !slices.Equal(cfg.Network.Allow, []string{"API.Example.com", "keep.example.com", "new.example.com"}) || !slices.Equal(cfg.Secrets.Allow["TOKEN"], []string{"api.example.com", "other.example.com", "new.example.com"}) {
		t.Fatalf("hostname dedupe: network=%v secrets=%v", cfg.Network.Allow, cfg.Secrets.Allow)
	}
	if len(cfg.Env.Files) != 3 || !cfg.Env.Files[0].Optional || cfg.Env.Files[1].Path != "other.env" || cfg.Env.Files[2].Path != "last.env" {
		t.Fatalf("env files replace in place: %+v", cfg.Env.Files)
	}
	if len(cfg.Integrations.Secrets) != 1 || cfg.Integrations.Secrets[0].GCP.ServiceAccount != "second@sample-project.iam.gserviceaccount.com" {
		t.Fatalf("minted secret replacement: %+v", cfg.Integrations.Secrets)
	}
	base, err := Merge(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(base.Network.Allow, []string{"API.Example.com", "keep.example.com"}) || base.Image.Const() != "first/image" {
		t.Fatalf("absent hub changed base: %+v", base)
	}
}

func TestCheckAndComposeValidationOrder(t *testing.T) {
	if len(SandboxSchema) == 0 || !bytes.Contains(SandboxSchema, []byte(`"$schema"`)) {
		t.Fatal("embedded sandbox schema missing")
	}
	for _, input := range []string{"unknown: yes", "network: {allow: [localhost]}", "secrets: {services: [custom, custom]}", "---\n{}\n---\n{}"} {
		if err := Check([]byte(input)); err == nil {
			t.Errorf("Check accepted %q", input)
		}
	}
	if err := Check([]byte("secrets: {services: [service-not-in-catalog]}")); err != nil {
		t.Fatalf("catalog-free check: %v", err)
	}
	if err := Check([]byte("build: {target: release}")); err != nil {
		t.Fatalf("a hub layer may supply only a build target: %v", err)
	}
	catalog, err := DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	_, err = Compose([]byte("network: {allow: [bad.example.com]}"), []byte("network: {allow: [localhost]}"), catalog)
	if err == nil || !strings.Contains(err.Error(), "network.allow") {
		t.Fatalf("merged field validation: %v", err)
	}
	_, err = Compose(nil, []byte("secrets: {services: [service-not-in-catalog]}"), catalog)
	if err == nil || !strings.Contains(err.Error(), "service-not-in-catalog") {
		t.Fatalf("catalog validation: %v", err)
	}
	cfg, err := Compose([]byte("build: {dockerfile: Dockerfile}\nharnesses: [claude-code]\n"), []byte("build: {target: release}"), catalog)
	if err != nil || cfg.Build.Dockerfile != "Dockerfile" || cfg.Build.Target != "release" {
		t.Fatalf("validate only after merge: config=%+v error=%v", cfg, err)
	}
}

func TestMergeExpressionIsReplacedAsOneValue(t *testing.T) {
	cfg, err := Merge([]byte("image: {$concat: [old, suffix]}\nbuild: {args: {TAG: {$const: old}}}"), []byte("image: {$hashFiles: {files: [go.mod]}}\nbuild: {args: {TAG: {$concat: [new]}}}"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Image.Validate(); err != nil {
		t.Fatalf("image expression was merged rather than replaced: %v", err)
	}
	tag := cfg.Build.Args["TAG"]
	if err := tag.Validate(); err != nil {
		t.Fatalf("argument expression was merged rather than replaced: %v", err)
	}
}

func TestMergeReplacesRegistryByHost(t *testing.T) {
	file := []byte("integrations:\n  registries:\n    - host: us-docker.pkg.dev\n      guest: false\n      gcp: {serviceAccount: old@project.iam.gserviceaccount.com}\n")
	hub := []byte("integrations:\n  registries:\n    - host: us-docker.pkg.dev\n      guest: true\n      gcp: {serviceAccount: new@project.iam.gserviceaccount.com}\n")
	cfg, err := Merge(file, hub)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Integrations.Registries) != 1 || !cfg.Integrations.Registries[0].Guest || cfg.Integrations.Registries[0].GCP.ServiceAccount != "new@project.iam.gserviceaccount.com" {
		t.Fatalf("registry override = %+v, %v", cfg, err)
	}
}

func TestHubSchemaPermitsPartialBuild(t *testing.T) {
	schema, err := HubSchema()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Properties struct {
			Build struct {
				Required []string `json:"required"`
			} `json:"build"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schema, &doc); err != nil || len(doc.Properties.Build.Required) != 0 {
		t.Fatalf("hub build schema requires dockerfile: %v, %v", doc.Properties.Build.Required, err)
	}
}
