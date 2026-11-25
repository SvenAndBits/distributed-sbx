package vault

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/mail"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// TerraformFile is one generated Terraform file. Path is the configured
// terraform.output, cleaned: absolute, or relative to the repository root.
type TerraformFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// TerraformRequest asks hubd, over the node's tunnel, to render the Terraform
// for one of the node's topics from that topic's current effective config.
type TerraformRequest struct {
	TopicID string `json:"topicId"`
}

// TerraformResult is hubd's answer to a TerraformRequest: at least one file.
type TerraformResult struct {
	Files []TerraformFile `json:"files"`
}

// RenderTerraform validates cfg and renders resource-only HCL for every
// configured output, sorted by path. Outputs that differ only in spelling, such
// as infra/iam.tf and ./infra/iam.tf, form one file. No provider, backend,
// state, API activation or apply is managed here. operatorEmail is the human
// granted roles/iam.serviceAccountTokenCreator on each generated identity.
// Entries without an output produce no resources or files.
func RenderTerraform(cfg Config, operatorEmail string) ([]TerraformFile, error) {
	// The caller may construct Config directly; reject all invalid declarations,
	// including entries without generated output.
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	groups := make(map[string][]GCPIdentity)
	add := func(g GCPIdentity, output string) {
		if output == "" {
			return
		}
		path := filepath.Clean(output)
		groups[path] = append(groups[path], g)
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
		p := cfg.Profiles[name]
		add(p.GCP, p.Terraform.Output)
	}
	for _, r := range cfg.Registries {
		add(r.GCP, r.Terraform.Output)
	}
	for _, s := range cfg.Secrets {
		add(s.GCP, s.Terraform.Output)
	}
	if len(groups) == 0 {
		return nil, nil
	}
	operator, err := mail.ParseAddress(operatorEmail)
	// The caller must name a human email explicitly, not a display name, IAM
	// member expression, or service-account identity.
	if err != nil || operator.Address != operatorEmail || strings.HasSuffix(operatorEmail, ".gserviceaccount.com") || strings.ContainsAny(operatorEmail, "\r\n\t") {
		return nil, errors.New("operatorEmail: expected a plain human email address for the Token Creator binding")
	}
	files := make([]TerraformFile, 0, len(groups))
	for _, path := range slices.Sorted(maps.Keys(groups)) {
		files = append(files, TerraformFile{Path: path, Content: terraformResources(groups[path], operatorEmail)})
	}
	return files, nil
}

type tfAttribute struct {
	name  string
	value string // HCL expression; literals are quoted before entering here.
}

func terraformResources(identities []GCPIdentity, operator string) string {
	created := make(map[string]bool)
	for _, g := range identities {
		created[g.ServiceAccount] = created[g.ServiceAccount] || g.Create
	}
	resources := make(map[string]string)
	add := func(kind string, identity []string, attrs ...tfAttribute) {
		name := terraformName(identity...)
		address := kind + "." + name
		var block strings.Builder
		fmt.Fprintf(&block, "resource %q %q {\n", kind, name)
		width := 0
		for _, a := range attrs {
			width = max(width, len(a.name))
		}
		for _, a := range attrs {
			fmt.Fprintf(&block, "  %-*s = %s\n", width, a.name, a.value)
		}
		block.WriteString("}\n")
		resources[address] = block.String()
	}
	for _, g := range identities {
		email := g.ServiceAccount
		accountRef := "google_service_account." + terraformName(email)
		if g.Create {
			account, domain, _ := strings.Cut(email, "@")
			project := strings.TrimSuffix(domain, ".iam.gserviceaccount.com")
			add("google_service_account", []string{email},
				tfAttribute{"account_id", hclString(account)},
				tfAttribute{"project", hclString(project)})
		}
		accountID := hclString("projects/-/serviceAccounts/" + email)
		member := hclString("serviceAccount:" + email)
		if created[email] {
			// A same-file creation must precede every binding, even when a
			// different profile describes that account as an existing reference.
			accountID = accountRef + ".name"
			member = `"serviceAccount:${` + accountRef + `.email}"`
		}
		add("google_service_account_iam_member", []string{email, operator, "roles/iam.serviceAccountTokenCreator"},
			tfAttribute{"service_account_id", accountID},
			tfAttribute{"role", hclString("roles/iam.serviceAccountTokenCreator")},
			tfAttribute{"member", hclString("user:" + operator)})
		for _, b := range g.Bindings {
			attrs := []tfAttribute{{"role", hclString(b.Role)}, {"member", member}}
			switch {
			case b.Bucket != "":
				add("google_storage_bucket_iam_member", []string{email, b.Bucket, b.Role},
					append([]tfAttribute{{"bucket", hclString(b.Bucket)}}, attrs...)...)
			case b.Repository != "":
				add("google_artifact_registry_repository_iam_member", []string{email, b.Project, b.Location, b.Repository, b.Role},
					append([]tfAttribute{{"project", hclString(b.Project)}, {"location", hclString(b.Location)}, {"repository", hclString(b.Repository)}}, attrs...)...)
			default:
				add("google_project_iam_member", []string{email, b.Project, b.Role},
					append([]tfAttribute{{"project", hclString(b.Project)}}, attrs...)...)
			}
		}
	}
	var output strings.Builder
	output.WriteString("# Generated by distributed-vault. Review and apply with your own providers and state.\n\n")
	for i, address := range slices.Sorted(maps.Keys(resources)) {
		if i > 0 {
			output.WriteByte('\n')
		}
		output.WriteString(resources[address])
	}
	return output.String()
}

// Addresses depend on cloud resource identity, not profile names, paths or order.
func terraformName(parts ...string) string {
	return fmt.Sprintf("vault_%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

func hclString(value string) string {
	// Caller-provided literal text must not become a Terraform template.
	return strings.NewReplacer("${", "$${", "%{", "%%{").Replace(strconv.Quote(value))
}
