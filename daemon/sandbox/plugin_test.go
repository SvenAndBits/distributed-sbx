package sandbox

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// The Claude Code plugin under plugins/distributed carries a copy of the
// schema, sample, cloud guide and builds guide, because a plugin installed from
// the marketplace has only its own directory. The copies are what a model reads when it writes an
// operator's sandbox.yaml, so they have to be the files the tests above hold
// against the decoder — byte for byte, or the plugin describes a config the
// node refuses.
func TestPluginCarriesTheSchemaAndTheSample(t *testing.T) {
	skill := filepath.Join("..", "..", "plugins", "distributed", "skills", "sandbox-config")
	for _, pair := range []struct{ canonical, copy string }{
		{"sandbox.schema.json", filepath.Join(skill, "sandbox.schema.json")},
		{filepath.Join("testdata", "sample.sandbox.yaml"), filepath.Join(skill, "sample.sandbox.yaml")},
		{filepath.Join("..", "..", "docs", "vault-configuration.md"), filepath.Join(skill, "vault-configuration.md")},
		{
			filepath.Join("..", "..", "docs", "sandbox-builds.md"),
			filepath.Join("..", "..", "plugins", "distributed", "skills", "sandbox-builds", "sandbox-builds.md"),
		},
	} {
		want, err := os.ReadFile(pair.canonical)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(pair.copy)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(want, got) {
			t.Errorf("%s differs from %s: copy the canonical file over the plugin's", pair.copy, pair.canonical)
		}
	}
}

// Exercise the examples a model actually receives with the production decoder
// and the editor schema, rather than maintaining a second test-only example.
func TestPluginAndGuideYAMLExamplesMatchDecoderAndSchema(t *testing.T) {
	skill := filepath.Join("..", "..", "plugins", "distributed", "skills", "sandbox-config")
	schema := loadSchema(t, "sandbox.schema.json")
	cat := testCatalog(t)
	for _, file := range []string{
		filepath.Join(skill, "SKILL.md"),
		filepath.Join("..", "..", "docs", "vault-configuration.md"),
	} {
		t.Run(filepath.Base(file), func(t *testing.T) {
			body, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			blocks := regexp.MustCompile("(?m)^([ ]*)```yaml\\n([\\s\\S]*?)^[ ]*```").FindAllStringSubmatch(string(body), -1)
			if len(blocks) == 0 {
				t.Fatal("precondition: documentation must contain runnable YAML examples")
			}
			for _, block := range blocks {
				lines := strings.Split(block[2], "\n")
				for i := range lines {
					lines[i] = strings.TrimPrefix(lines[i], block[1])
				}
				example := []byte(strings.Join(lines, "\n"))
				cfg, err := Parse(example, cat)
				if err != nil {
					t.Fatalf("documented example must load: %v", err)
				}
				var doc map[string]any
				if err := yaml.Unmarshal(example, &doc); err != nil {
					t.Fatal(err)
				}
				walkDocument(t, file, doc, schema, schema)
				if filepath.Base(file) == "vault-configuration.md" {
					if len(cfg.Integrations.Profiles) != 2 || len(cfg.Integrations.Registries) != 1 || len(cfg.Integrations.Secrets) != 1 {
						t.Fatalf("guide must exercise existing/generated profiles, a build mapping and a minted secret: %+v", cfg.Integrations)
					}
					if name := cfg.Integrations.Secrets[0].Name; len(cfg.Secrets.Allow[name]) == 0 {
						t.Fatalf("guide must declare the minted secret's hosts in secrets.allow: %+v", cfg.Secrets.Allow)
					}
					staging := cfg.Integrations.Profiles["staging"]
					production := cfg.Integrations.Profiles["production"]
					if !staging.GCP.Create || production.GCP.Create || production.Terraform.Output != "" {
						t.Fatalf("guide lost generated vs externally managed ownership: %+v", cfg.Integrations)
					}
					if len(staging.GCP.Bindings) != 2 || staging.GCP.Bindings[0].Repository != "images" || staging.GCP.Bindings[1].Bucket != "staging-state" {
						t.Fatalf("guide must teach resource-scoped IAM: %+v", staging.GCP.Bindings)
					}
				}
			}
		})
	}
}
