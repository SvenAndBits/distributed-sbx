package vault_test

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

const testOperator = "operator@example.com"

func TestTerraformGeneratesDeterministicCombinedAndSeparateFiles(t *testing.T) {
	external := filepath.Join(t.TempDir(), "production.tf")
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := sandbox.Parse([]byte(sandboxIntegrations), catalog)
	if err != nil {
		t.Fatal(err)
	}
	cfg := parsed.Integrations
	production := cfg.Profiles["production"]
	production.Terraform.Output = external
	cfg.Profiles["production"] = production
	files := renderTerraform(t, cfg, testOperator)
	shared := filepath.Join("infra", "staging.tf")
	wantPaths := []string{shared, external}
	slices.Sort(wantPaths)
	if !reflect.DeepEqual(terraformPaths(files), wantPaths) {
		t.Fatalf("paths = %v, want %v", terraformPaths(files), wantPaths)
	}
	stagingText := terraformContent(t, files, shared)
	productionText := terraformContent(t, files, external)
	blocks := parseTerraform(t, stagingText)
	var accountNames []string
	for _, block := range blocks {
		if block.Labels[0] == "google_service_account" {
			accountNames = append(accountNames, block.Labels[1])
		}
	}
	if len(accountNames) != 1 {
		t.Fatalf("expected exactly one created account, got %v", accountNames)
	}
	const (
		accountEmail  = "deployer@identity-home.iam.gserviceaccount.com"
		accountID     = "projects/identity-home/serviceAccounts/" + accountEmail
		member        = "serviceAccount:" + accountEmail
		registryEmail = "image-reader@registry-identity.iam.gserviceaccount.com"
	)
	// This evaluation context supplies resource outputs, not a provider mock.
	// The source traversals are asserted separately, so literal substitutions
	// cannot pass merely because their resulting strings happen to match.
	context := &hcl.EvalContext{Variables: map[string]cty.Value{
		"google_service_account": cty.ObjectVal(map[string]cty.Value{
			accountNames[0]: cty.ObjectVal(map[string]cty.Value{
				"email": cty.StringVal(accountEmail), "name": cty.StringVal(accountID),
			}),
		}),
	}}
	accountRef := "google_service_account." + accountNames[0]
	assertTerraformResources(t, blocks, context, []terraformResource{
		{kind: "google_service_account", attributes: map[string]string{
			"account_id": "deployer", "project": "identity-home",
		}},
		{kind: "google_service_account_iam_member", attributes: map[string]string{
			"service_account_id": accountID, "role": "roles/iam.serviceAccountTokenCreator", "member": "user:" + testOperator,
		}, references: map[string][]string{"service_account_id": {accountRef + ".name"}}},
		{kind: "google_service_account_iam_member", attributes: map[string]string{
			"service_account_id": "projects/-/serviceAccounts/" + registryEmail,
			"role":               "roles/iam.serviceAccountTokenCreator", "member": "user:" + testOperator,
		}},
		{kind: "google_project_iam_member", attributes: map[string]string{
			"project": "project-binding", "role": "roles/viewer", "member": member,
		}, references: map[string][]string{"member": {accountRef + ".email"}}},
		{kind: "google_artifact_registry_repository_iam_member", attributes: map[string]string{
			"project": "repository-binding", "location": "europe-west1", "repository": "images",
			"role": "roles/artifactregistry.reader", "member": member,
		}, references: map[string][]string{"member": {accountRef + ".email"}}},
		{kind: "google_artifact_registry_repository_iam_member", attributes: map[string]string{
			"project": "registry-target", "location": "europe", "repository": "eu.gcr.io",
			"role": "roles/artifactregistry.reader", "member": "serviceAccount:" + registryEmail,
		}},
		{kind: "google_storage_bucket_iam_member", attributes: map[string]string{
			"bucket": "staging-state", "role": "roles/storage.objectViewer", "member": member,
		}, references: map[string][]string{"member": {accountRef + ".email"}}},
	})
	assertTerraformResources(t, parseTerraform(t, productionText), nil, []terraformResource{
		{kind: "google_service_account_iam_member", attributes: map[string]string{
			"service_account_id": "projects/-/serviceAccounts/123456789-compute@developer.gserviceaccount.com",
			"role":               "roles/iam.serviceAccountTokenCreator", "member": "user:" + testOperator,
		}},
	})
	// Reordering declarations and renaming a profile does not churn Terraform.
	staging := cfg.Profiles["staging"]
	slices.Reverse(staging.GCP.Bindings)
	cfg.Profiles = map[string]vault.Profile{"renamed": staging, "production": production}
	if !reflect.DeepEqual(renderTerraform(t, cfg, testOperator), files) {
		t.Fatal("regeneration changed paths, resource addresses, or ordering")
	}
}

func TestTerraformDeduplicatesSharedFileButAllowsCrossOutputOwnership(t *testing.T) {
	g := vault.GCPIdentity{
		ServiceAccount: testAccount, Create: true,
		Bindings: []vault.IAMBinding{
			{Project: "sample-project", Role: "roles/viewer"},
			{Project: "sample-project", Role: "roles/viewer"},
		},
	}
	cfg := singleProfile(g, "shared.tf")
	reference := g
	reference.Create = false
	cfg.Profiles["reference"] = vault.Profile{GCP: reference, Terraform: vault.Terraform{Output: "./shared.tf"}}
	cfg.Profiles["other-state"] = vault.Profile{GCP: g, Terraform: vault.Terraform{Output: "other.tf"}}
	cfg.Registries = []vault.Registry{{Host: "us-docker.pkg.dev", GCP: g, Terraform: vault.Terraform{Output: "shared.tf"}}}
	files := renderTerraform(t, cfg, testOperator)
	if !reflect.DeepEqual(terraformPaths(files), []string{"other.tf", "shared.tf"}) {
		t.Fatalf("expected two independently owned files: %v", terraformPaths(files))
	}
	shared := terraformContent(t, files, "shared.tf")
	if shared != terraformContent(t, files, "other.tf") {
		t.Fatal("shared-file duplicates differ from independent ownership of the same resources")
	}
	if strings.Count(shared, "resource ") != 3 {
		t.Fatalf("expected one account, one operator member, one project member:\n%s", shared)
	}
	if strings.Contains(shared, "projects/-/serviceAccounts/") || !strings.Contains(shared, ".name\n") {
		t.Fatalf("existing references in a creation file must depend on the account resource:\n%s", shared)
	}
}

func TestTerraformMergesSpellingsOfOneOutput(t *testing.T) {
	cfg := singleProfile(vault.GCPIdentity{ServiceAccount: testAccount}, "infra/iam.tf")
	const other = "other-agent@sample-project.iam.gserviceaccount.com"
	cfg.Profiles["dotted"] = vault.Profile{GCP: vault.GCPIdentity{ServiceAccount: other}, Terraform: vault.Terraform{Output: "./infra/iam.tf"}}
	files := renderTerraform(t, cfg, testOperator)
	if !reflect.DeepEqual(terraformPaths(files), []string{filepath.Join("infra", "iam.tf")}) {
		t.Fatalf("spellings of one output produced separate files: %v", terraformPaths(files))
	}
	content := files[0].Content
	if !strings.Contains(content, testAccount) || !strings.Contains(content, other) {
		t.Fatalf("merged file lacks an identity:\n%s", content)
	}
}

func TestTerraformReferenceWithoutOutputRendersNothing(t *testing.T) {
	cfg := singleProfile(vault.GCPIdentity{ServiceAccount: testAccount}, "")
	files, err := vault.RenderTerraform(cfg, "")
	if err != nil || len(files) != 0 {
		t.Fatalf("reference-only generation: files=%v error=%v", files, err)
	}
	if files, err := vault.RenderTerraform(vault.Config{}, ""); err != nil || len(files) != 0 {
		t.Fatalf("no declarations: files=%v error=%v", files, err)
	}
}

func TestTerraformValidatesEverythingBeforeRendering(t *testing.T) {
	for _, tc := range []struct {
		name, operator string
		invalidProfile bool
	}{
		{name: "missing operator", operator: ""},
		{name: "display name", operator: "Operator <operator@example.com>"},
		{name: "service account operator", operator: testAccount},
		{name: "invalid later profile", operator: testOperator, invalidProfile: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := singleProfile(vault.GCPIdentity{ServiceAccount: testAccount}, "a.tf")
			if tc.invalidProfile {
				cfg.Profiles["z-invalid"] = vault.Profile{Terraform: vault.Terraform{Output: "z.tf"}}
			}
			files, err := vault.RenderTerraform(cfg, tc.operator)
			if err == nil || len(files) != 0 {
				t.Fatalf("validation rendered files: %v, %v", files, err)
			}
		})
	}
}

func TestTerraformQuotesOperatorTemplateSyntax(t *testing.T) {
	cfg := singleProfile(vault.GCPIdentity{ServiceAccount: testAccount}, "identity.tf")
	files := renderTerraform(t, cfg, "operator${name}%{value}@example.com")
	assertTerraformResources(t, parseTerraform(t, terraformContent(t, files, "identity.tf")), nil, []terraformResource{
		{kind: "google_service_account_iam_member", attributes: map[string]string{
			"service_account_id": "projects/-/serviceAccounts/" + testAccount,
			"role":               "roles/iam.serviceAccountTokenCreator", "member": "user:operator${name}%{value}@example.com",
		}},
	})
}

type terraformResource struct {
	kind       string
	attributes map[string]string
	references map[string][]string
}

func parseTerraform(t *testing.T, source string) hcl.Blocks {
	t.Helper()
	file, diagnostics := hclsyntax.ParseConfig([]byte(source), "generated.tf", hcl.InitialPos)
	if diagnostics.HasErrors() {
		t.Fatalf("invalid native HCL: %s", diagnostics.Error())
	}
	content, diagnostics := file.Body.Content(&hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{
		{Type: "resource", LabelNames: []string{"type", "name"}},
	}})
	if diagnostics.HasErrors() {
		t.Fatalf("expected resource-only Terraform: %s", diagnostics.Error())
	}
	return content.Blocks
}

func assertTerraformResources(t *testing.T, blocks hcl.Blocks, context *hcl.EvalContext, expected []terraformResource) {
	t.Helper()
	if len(blocks) != len(expected) {
		t.Fatalf("got %d resources, want %d", len(blocks), len(expected))
	}
	remaining := slices.Clone(expected)
	addresses := make(map[string]bool)
	for _, block := range blocks {
		address := strings.Join(block.Labels, ".")
		if addresses[address] {
			t.Fatalf("duplicate resource address %s", address)
		}
		addresses[address] = true
		attributes, diagnostics := block.Body.JustAttributes()
		if diagnostics.HasErrors() {
			t.Fatalf("unexpected nested blocks in %s: %s", address, diagnostics.Error())
		}
		actual := terraformResource{kind: block.Labels[0], attributes: make(map[string]string)}
		for name, attribute := range attributes {
			value, diagnostics := attribute.Expr.Value(context)
			if diagnostics.HasErrors() || !value.IsKnown() || value.IsNull() || !value.Type().Equals(cty.String) {
				t.Fatalf("%s.%s must evaluate to a string: %s", address, name, diagnostics.Error())
			}
			actual.attributes[name] = value.AsString()
			for _, traversal := range attribute.Expr.Variables() {
				var names []string
				for _, step := range traversal {
					switch step := step.(type) {
					case hcl.TraverseRoot:
						names = append(names, step.Name)
					case hcl.TraverseAttr:
						names = append(names, step.Name)
					default:
						t.Fatalf("%s.%s has unexpected traversal step %T", address, name, step)
					}
				}
				if actual.references == nil {
					actual.references = make(map[string][]string)
				}
				actual.references[name] = append(actual.references[name], strings.Join(names, "."))
			}
		}
		match := slices.IndexFunc(remaining, func(want terraformResource) bool {
			return reflect.DeepEqual(actual, want)
		})
		if match < 0 {
			t.Fatalf("unexpected resource %s: %+v\nremaining expected: %+v", address, actual, remaining)
		}
		remaining = slices.Delete(remaining, match, match+1)
	}
}

func renderTerraform(t *testing.T, cfg vault.Config, operator string) []vault.TerraformFile {
	t.Helper()
	files, err := vault.RenderTerraform(cfg, operator)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func terraformPaths(files []vault.TerraformFile) []string {
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.Path)
	}
	return paths
}

func terraformContent(t *testing.T, files []vault.TerraformFile, path string) string {
	t.Helper()
	index := slices.IndexFunc(files, func(file vault.TerraformFile) bool { return file.Path == path })
	if index < 0 {
		t.Fatalf("no rendered file %s in %v", path, terraformPaths(files))
	}
	return files[index].Content
}

// TestTerraformGeneratesMintedSecretIdentities: a minted secret's identity is
// set up like every other one — the operator gets Token Creator on it, which is
// what makes the hub's impersonation possible at all, and its bindings are what
// the minted token can reach.
func TestTerraformGeneratesMintedSecretIdentities(t *testing.T) {
	const email = "npm-reader@artifacts-home.iam.gserviceaccount.com"
	cfg := vault.Config{Secrets: []vault.Secret{{
		Name: "NPM_TOKEN",
		GCP: vault.GCPIdentity{ServiceAccount: email, Bindings: []vault.IAMBinding{
			{Project: "artifacts-home", Location: "europe", Repository: "npm", Role: "roles/artifactregistry.reader"},
		}},
		Terraform: vault.Terraform{Output: "infra/secrets.tf"},
	}}}
	files := renderTerraform(t, cfg, testOperator)
	want := []string{filepath.Join("infra", "secrets.tf")}
	if !reflect.DeepEqual(terraformPaths(files), want) {
		t.Fatalf("paths = %v, want %v", terraformPaths(files), want)
	}
	blocks := parseTerraform(t, files[0].Content)
	assertTerraformResources(t, blocks, &hcl.EvalContext{}, []terraformResource{
		{kind: "google_service_account_iam_member", attributes: map[string]string{
			"service_account_id": "projects/-/serviceAccounts/" + email,
			"role":               "roles/iam.serviceAccountTokenCreator", "member": "user:" + testOperator,
		}},
		{kind: "google_artifact_registry_repository_iam_member", attributes: map[string]string{
			"project": "artifacts-home", "location": "europe", "repository": "npm",
			"role": "roles/artifactregistry.reader", "member": "serviceAccount:" + email,
		}},
	})
}
