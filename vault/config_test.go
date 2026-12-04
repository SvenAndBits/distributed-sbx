package vault_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"go.yaml.in/yaml/v4"
)

const sandboxIntegrations = `
network:
  allow: [github.com]
integrations:
  profiles:
    staging:
      gcp:
        serviceAccount: deployer@identity-home.iam.gserviceaccount.com
        defaultProject: runtime-default
        create: true
        bindings:
          - {project: project-binding, role: roles/viewer}
          - {project: repository-binding, location: europe-west1, repository: images, role: roles/artifactregistry.reader}
          - {bucket: staging-state, role: roles/storage.objectViewer}
      network:
        allow: [".googleapis.com:443"]
      terraform:
        output: infra/staging.tf
    production:
      gcp:
        serviceAccount: 123456789-compute@developer.gserviceaccount.com
  registries:
    - host: europe-west1-docker.pkg.dev
      gcp:
        serviceAccount: image-reader@registry-identity.iam.gserviceaccount.com
        bindings:
          - {project: registry-target, location: europe, repository: eu.gcr.io, role: roles/artifactregistry.reader}
      terraform:
        output: infra/staging.tf
`

func TestSandboxParsesIntegrationsWithoutGrantingNetwork(t *testing.T) {
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := sandbox.Parse([]byte(sandboxIntegrations), catalog)
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.Integrations.Profiles["staging"].GCP
	if g.ServiceAccount != "deployer@identity-home.iam.gserviceaccount.com" || g.DefaultProject != "runtime-default" || !g.Create || len(g.Bindings) != 3 {
		t.Fatalf("lost identity fields: %+v", g)
	}
	if got := cfg.Integrations.Registries; len(got) != 1 || got[0].Host != "europe-west1-docker.pkg.dev" || got[0].Terraform.Output != "infra/staging.tf" {
		t.Fatalf("lost registry mapping: %+v", got)
	}
	if !reflect.DeepEqual(cfg.Network.Allow, []string{"github.com"}) {
		t.Fatalf("parsing enabled unapproved profile egress: %v", cfg.Network.Allow)
	}
	encoded, err := json.Marshal(cfg.Integrations)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"serviceAccount"`) || !strings.Contains(string(encoded), `"defaultProject"`) {
		t.Fatalf("JSON must use camelCase: %s", encoded)
	}
	var roundTrip vault.Config
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Integrations, roundTrip) {
		t.Fatalf("JSON changed config: %+v", roundTrip)
	}
}

func TestSandboxRejectsInvalidIntegrationKeys(t *testing.T) {
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ body, key string }{
		{`integrations: {profiles: {prod: {gcp: {}}}}`, "profiles[prod].gcp.serviceAccount"},
		{`integrations: {profile: {}}`, "field profile"},
		{`integrations: {profiles: {prod: {gcp: {service_account: wrong}}}}`, "field service_account"},
		{strings.Replace(sandboxIntegrations, ".googleapis.com:443", "public", 1), "profiles[staging].network.allow[0]"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			_, err := sandbox.Parse([]byte(tc.body), catalog)
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("got %v, want key %q", err, tc.key)
			}
		})
	}
}

func TestExistingAndCreatedServiceAccountForms(t *testing.T) {
	for _, email := range []string{
		"deployer@sample-project.iam.gserviceaccount.com",
		"123456789-compute@developer.gserviceaccount.com",
		"sample-project@appspot.gserviceaccount.com",
		"123456789@cloudservices.gserviceaccount.com",
		"123456789@cloudbuild.gserviceaccount.com",
		"service-123456789@gcp-sa-cloudbuild.iam.gserviceaccount.com",
		"service-123456789@container-engine-robot.iam.gserviceaccount.com",
	} {
		t.Run(email, func(t *testing.T) {
			cfg := singleProfile(vault.GCPIdentity{ServiceAccount: email}, "")
			if err := cfg.Validate(); err != nil {
				t.Fatalf("existing identity refused: %v", err)
			}
			cfg = singleProfile(vault.GCPIdentity{ServiceAccount: email, Create: true}, "identity.tf")
			err := cfg.Validate()
			if email == "deployer@sample-project.iam.gserviceaccount.com" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "gcp.create") {
				t.Fatalf("Google-managed account creation: %v", err)
			}
		})
	}
}

func TestConfigValidationNamesInvalidKey(t *testing.T) {
	for _, tc := range []struct{ fields, key string }{
		{`serviceAccount: human@example.com`, "gcp.serviceAccount"},
		{`serviceAccount: deployer@@sample-project.iam.gserviceaccount.com`, "gcp.serviceAccount"},
		{`serviceAccount: bad..name@sample-project.iam.gserviceaccount.com`, "gcp.serviceAccount"},
		{`serviceAccount: short@sample-project.iam.gserviceaccount.com`, "gcp.serviceAccount"},
		{`serviceAccount: account-name-is-longer-than-thirty@sample-project.iam.gserviceaccount.com`, "gcp.serviceAccount"},
		{`serviceAccount: projects/-/serviceAccounts/deployer@sample-project.iam.gserviceaccount.com`, "gcp.serviceAccount"},
		{`serviceAccount: " deployer@sample-project.iam.gserviceaccount.com"`, "gcp.serviceAccount"},
		{`defaultProject: "bad/project"`, "gcp.defaultProject"},
		{`bindings: [{role: viewer, project: sample-project}]`, "bindings[0].role"},
		{`bindings: [{role: roles/viewer}]`, "bindings[0].project"},
		{`bindings: [{role: roles/viewer, project: sample-project, bucket: sample-bucket}]`, "bindings[0].bucket"},
		{`bindings: [{role: roles/artifactregistry.reader, project: sample-project, repository: images}]`, "bindings[0].location"},
		{`bindings: [{role: roles/artifactregistry.reader, project: sample-project, location: us}]`, "bindings[0].repository"},
		{`bindings: [{role: roles/storage.objectViewer, bucket: "gs://sample-bucket"}]`, "bindings[0].bucket"},
	} {
		t.Run(tc.fields, func(t *testing.T) {
			identity := "serviceAccount: deployer@sample-project.iam.gserviceaccount.com\n"
			if strings.HasPrefix(tc.fields, "serviceAccount:") {
				identity = ""
			}
			var g vault.GCPIdentity
			if err := yaml.Unmarshal([]byte(identity+tc.fields), &g); err != nil {
				t.Fatal(err)
			}
			err := singleProfile(g, "identity.tf").Validate()
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("got %v, want key %s", err, tc.key)
			}
		})
	}
	for _, g := range []vault.GCPIdentity{
		{ServiceAccount: testAccount, Create: true},
		{ServiceAccount: testAccount, Bindings: []vault.IAMBinding{{Project: "sample-project", Role: "roles/viewer"}}},
	} {
		if err := singleProfile(g, "").Validate(); err == nil || !strings.Contains(err.Error(), "terraform.output") {
			t.Fatalf("setup without output: %v", err)
		}
	}
	if err := (vault.Config{}).Validate(); err != nil {
		t.Fatalf("absent integrations: %v", err)
	}
}

func TestRegistryHostsAreExactAndUnambiguous(t *testing.T) {
	g := vault.GCPIdentity{ServiceAccount: testAccount}
	for _, host := range []string{".pkg.dev", "https://us-docker.pkg.dev", "us-docker.pkg.dev/repo", "US-docker.pkg.dev", "127.0.0.1", "public"} {
		cfg := vault.Config{Registries: []vault.Registry{{Host: host, GCP: g}}}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "registries[0].host") {
			t.Fatalf("host %q: %v", host, err)
		}
	}
	cfg := vault.Config{Registries: []vault.Registry{
		{Host: "us-docker.pkg.dev", GCP: g},
		{Host: "us-docker.pkg.dev", GCP: g},
		{Host: "europe-docker.pkg.dev:443", GCP: g},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("same-identity duplicates and distinct hosts are valid: %v", err)
	}
	cfg.Registries[1].Guest = true
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "registries[1].guest") {
		t.Fatalf("duplicate host disagreeing about guest access: %v", err)
	}
	cfg.Registries[1].Guest = false
	cfg.Registries[1].GCP.ServiceAccount = "another@sample-project.iam.gserviceaccount.com"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "registries[1].host") {
		t.Fatalf("conflicting duplicate host: %v", err)
	}
}

func TestProfileNetworkUsesSandboxDestinationRules(t *testing.T) {
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		host  string
		valid bool
	}{
		{"googleapis.com", true},
		{".googleapis.com:443", true},
		{"api.example.com:00443", true},
		{"public", false},
		{"metadata", false},
		{".com", false},
		{"127.0.0.1", false},
		{"[::1]:443", false},
		{".127.0.0.1", false},
		{"https://googleapis.com", false},
		{"*.googleapis.com", false},
		{"googleapis.com/path", false},
		{"googleapis.com:0", false},
		{"googleapis.com:65536", false},
		{"googleapis.com:", false},
		{"googleapis.com:abc", false},
	} {
		t.Run(tc.host, func(t *testing.T) {
			cfg := singleProfile(vault.GCPIdentity{ServiceAccount: testAccount}, "")
			p := cfg.Profiles["test"]
			p.Network.Allow = []string{tc.host}
			cfg.Profiles["test"] = p
			vaultErr := cfg.Validate()
			_, sandboxErr := sandbox.Parse(fmt.Appendf(nil, "network: {allow: [%q]}", tc.host), catalog)
			if (vaultErr == nil) != tc.valid || (sandboxErr == nil) != tc.valid {
				t.Fatalf("want valid=%v: vault=%v sandbox=%v", tc.valid, vaultErr, sandboxErr)
			}
		})
	}
}

func TestSplitDestinationKnownCases(t *testing.T) {
	for _, tc := range []struct{ entry, host, port string }{
		{"googleapis.com", "googleapis.com", ""},
		{".googleapis.com:443", ".googleapis.com", "443"},
		{"api.example.com:00443", "api.example.com", "00443"},
		{"127.0.0.1:443", "127.0.0.1", "443"},
		{"::1", "::1", ""},
		{"[::1]:443", "::1", "443"},
		{"[::1]", "::1", ""},
		{"[::1]:abc", "[::1]:abc", ""},
		{"https://googleapis.com", "https://googleapis.com", ""},
		{"googleapis.com:", "googleapis.com:", ""},
		{"googleapis.com:abc", "googleapis.com:abc", ""},
	} {
		t.Run(tc.entry, func(t *testing.T) {
			for name, split := range map[string]func(string) (string, string){
				"vault": vault.SplitDestination, "sandbox": sandbox.SplitHost,
			} {
				host, port := split(tc.entry)
				if host != tc.host || port != tc.port {
					t.Errorf("%s: got (%q,%q), want (%q,%q)", name, host, port, tc.host, tc.port)
				}
			}
		})
	}
}

func TestIAMScopePresenceCannotWidenGeneratedAccess(t *testing.T) {
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ fields, key string }{
		{`location: "", repository: ""`, "location"},
		{`location: null, repository: null`, "location"},
		{`location: null`, "location"},
		{`repository: ""`, "repository"},
		{`location: us, repository: null`, "repository"},
		{`location: false, repository: images`, "location"},
		{`bucket: null`, "bucket"},
		{`project: "", bucket: state-bucket`, "project"},
		{`location: &empty "", repository: *empty`, "location"},
		{`<<: {location: null, repository: null}`, "location"},
		{`<<: [{location: ""}, {repository: ""}]`, "location"},
	} {
		t.Run(tc.fields, func(t *testing.T) {
			binding := "role: roles/artifactregistry.reader, "
			if !strings.HasPrefix(tc.fields, "project:") {
				binding += "project: repository-binding, "
			}
			binding += tc.fields
			document := fmt.Sprintf(`integrations:
  profiles:
    narrow:
      gcp:
        serviceAccount: %s
        bindings: [{%s}]
      terraform: {output: access.tf}
`, testAccount, binding)
			// This is the caller's parse-then-generate path: invalid input must
			// never produce a project-wide member in place of repository IAM.
			cfg, parseErr := sandbox.Parse([]byte(document), catalog)
			if parseErr == nil {
				files, generationErr := vault.RenderTerraform(cfg.Integrations, testOperator)
				t.Fatalf("invalid scope parsed: generated files=%v error=%v", files, generationErr)
			}
			if !strings.Contains(parseErr.Error(), tc.key) {
				t.Fatalf("error does not name %s: %v", tc.key, parseErr)
			}
		})
	}
	for _, fields := range []string{
		`"location":"","repository":""`, `"location":null,"repository":null`,
		`"location":"us","repository":null`, `"bucket":null`, `"location":false`, `"project":null`,
		`"location":"us","location":null,"repository":null`,
	} {
		var cfg vault.Config
		data := fmt.Sprintf(`{"profiles":{"narrow":{"gcp":{"serviceAccount":%q,"bindings":[{"role":"roles/artifactregistry.reader","project":"repository-binding",%s}]},"terraform":{"output":"access.tf"}}}}`, testAccount, fields)
		if err := json.Unmarshal([]byte(data), &cfg); err == nil {
			t.Fatalf("JSON scope presence lost: %s", data)
		}
	}
}

func TestIAMBindingDecodingKeepsStrictKeysAndYAMLMerges(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   vault.IAMBinding
	}{
		{
			`role: roles/viewer, project: project-binding`,
			vault.IAMBinding{Role: "roles/viewer", Project: "project-binding"},
		},
		{
			`role: roles/artifactregistry.reader, project: repository-binding, location: &region us, repository: *region`,
			vault.IAMBinding{Role: "roles/artifactregistry.reader", Project: "repository-binding", Location: "us", Repository: "us"},
		},
		{
			`role: roles/artifactregistry.reader, <<: {project: repository-binding, location: us, repository: us.gcr.io}`,
			vault.IAMBinding{Role: "roles/artifactregistry.reader", Project: "repository-binding", Location: "us", Repository: "us.gcr.io"},
		},
		{
			`role: roles/storage.objectViewer, bucket: state-bucket`,
			vault.IAMBinding{Role: "roles/storage.objectViewer", Bucket: "state-bucket"},
		},
	} {
		var binding vault.IAMBinding
		if err := yaml.Unmarshal([]byte("{"+tc.source+"}"), &binding); err != nil {
			t.Fatal(err)
		}
		if binding != tc.want {
			t.Fatalf("YAML scope changed: got %+v, want %+v", binding, tc.want)
		}
		cfg := singleProfile(vault.GCPIdentity{ServiceAccount: testAccount, Bindings: []vault.IAMBinding{binding}}, "access.tf")
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		encoded, err := yaml.Marshal(binding)
		if err != nil {
			t.Fatal(err)
		}
		var decoded vault.IAMBinding
		if err := yaml.Unmarshal(encoded, &decoded); err != nil {
			t.Fatalf("unused scope fields were emitted as empty: %v\n%s", err, encoded)
		}
		if !reflect.DeepEqual(binding, decoded) {
			t.Fatalf("YAML round-trip: got %+v, want %+v", decoded, binding)
		}
	}
	var binding vault.IAMBinding
	if err := yaml.Unmarshal([]byte(`{role: roles/viewer, project: project-binding, locaton: us}`), &binding); err == nil || !strings.Contains(err.Error(), "locaton") {
		t.Fatalf("YAML unknown scope key: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"role":"roles/viewer","project":"project-binding","locaton":"us"}`), &binding); err == nil || !strings.Contains(err.Error(), "locaton") {
		t.Fatalf("JSON unknown scope key: %v", err)
	}
}

func TestArtifactRegistryRepositoryIDs(t *testing.T) {
	for _, tc := range []struct {
		repository string
		valid      bool
	}{
		{"images", true},
		{"team-images-1", true},
		{"gcr.io", true},
		{"us.gcr.io", true},
		{"eu.gcr.io", true},
		{"asia.gcr.io", true},
		{"other.gcr.io", false},
		{"images.example.com", false},
		{"us.gcr.io/repository", false},
		{"gcrXio", false},
		{"us-gcr.io", false},
		{"UPPER", false},
		{"_images", false},
	} {
		g := vault.GCPIdentity{ServiceAccount: testAccount, Bindings: []vault.IAMBinding{{Project: "repository-binding", Location: "us", Repository: tc.repository, Role: "roles/artifactregistry.reader"}}}
		err := singleProfile(g, "access.tf").Validate()
		if (err == nil) != tc.valid {
			t.Errorf("repository %q: valid=%v, error=%v", tc.repository, tc.valid, err)
		}
	}
}

func TestTerraformOutputsRequireNativeHCLFilenames(t *testing.T) {
	for _, output := range []string{"access.tf.json", "access.hcl", "access", "access.TF"} {
		t.Run(output, func(t *testing.T) {
			cfg := singleProfile(vault.GCPIdentity{ServiceAccount: testAccount}, output)
			cfg.Profiles["valid-first"] = vault.Profile{GCP: vault.GCPIdentity{ServiceAccount: testAccount}, Terraform: vault.Terraform{Output: "a.tf"}}
			files, err := vault.RenderTerraform(cfg, testOperator)
			if err == nil || !strings.Contains(err.Error(), "terraform.output") || len(files) != 0 {
				t.Fatalf("non-Terraform output accepted: files=%v error=%v", files, err)
			}
		})
	}
	for _, output := range []string{"", "access.tf", filepath.Join(t.TempDir(), "access.tf")} {
		if err := singleProfile(vault.GCPIdentity{ServiceAccount: testAccount}, output).Validate(); err != nil {
			t.Fatalf("valid output %q refused: %v", output, err)
		}
	}
}

// TestMintedSecretDeclarations: a minted secret names the environment variable
// its value stands for and the identity the hub impersonates to mint it. One
// name, one identity — and minting is impersonation, so there is nothing to
// mint from without an account.
func TestMintedSecretDeclarations(t *testing.T) {
	g := vault.GCPIdentity{ServiceAccount: testAccount}
	for _, tc := range []struct {
		name string
		cfg  vault.Config
		key  string
	}{
		{"not an environment variable name", vault.Config{Secrets: []vault.Secret{{Name: "npm-token", GCP: g}}}, "secrets[0].name"},
		{"no name", vault.Config{Secrets: []vault.Secret{{GCP: g}}}, "secrets[0].name"},
		{"declared twice", vault.Config{Secrets: []vault.Secret{{Name: "NPM_TOKEN", GCP: g}, {Name: "NPM_TOKEN", GCP: g}}}, "secrets[1].name"},
		{"no identity", vault.Config{Secrets: []vault.Secret{{Name: "NPM_TOKEN"}}}, "secrets[0].gcp.serviceAccount"},
		{"setup without output", vault.Config{Secrets: []vault.Secret{{Name: "NPM_TOKEN", GCP: vault.GCPIdentity{ServiceAccount: testAccount, Create: true}}}}, "secrets[0].terraform.output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("got %v, want key %s", err, tc.key)
			}
		})
	}
	valid := vault.Config{Secrets: []vault.Secret{{Name: "NPM_TOKEN", GCP: g}, {Name: "_OTHER1", GCP: g}}}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid minted secrets: %v", err)
	}
}

const testAccount = "deployer@sample-project.iam.gserviceaccount.com"

func singleProfile(g vault.GCPIdentity, output string) vault.Config {
	return vault.Config{Profiles: map[string]vault.Profile{
		"test": {GCP: g, Terraform: vault.Terraform{Output: output}},
	}}
}
