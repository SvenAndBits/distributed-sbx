package vault_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

func secretSelection(hosts ...string) vault.Selection {
	return vault.Selection{Secrets: []vault.SecretSelection{{
		Name:  "NPM_TOKEN",
		GCP:   vault.GCPIdentity{ServiceAccount: "minter@sample-project.iam.gserviceaccount.com"},
		Hosts: hosts,
	}}}
}

// An approved injection becomes one grant carrying the name the value is
// substituted for, the runtime identity and the normalized destinations.
func TestSecretApprovalKeepsNameIdentityAndHosts(t *testing.T) {
	t.Parallel()

	selection := secretSelection("EUROPE-NPM.PKG.DEV:0443", "europe-npm.pkg.dev:443", "oauth2.googleapis.com")
	// Provisioning declarations carry no runtime authority, here as anywhere else.
	selection.Secrets[0].GCP.Create = true
	selection.Secrets[0].GCP.Bindings = []vault.IAMBinding{{Role: "roles/viewer", Project: "sample-project"}}

	grants, err := selection.ApprovedGrants()
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	want := []vault.Grant{{
		Kind: vault.SecretGrant,
		Name: "NPM_TOKEN",
		GCP:  vault.GCPIdentity{ServiceAccount: "minter@sample-project.iam.gserviceaccount.com"},
		Network: vault.Network{Allow: []string{
			"europe-npm.pkg.dev:443", "oauth2.googleapis.com",
		}},
	}}
	if !reflect.DeepEqual(grants, want) {
		t.Fatalf("grants = %+v, want %+v", grants, want)
	}
}

// A secret approval is refused for the same reasons the other kinds are: a name
// the harness could not export, two decisions for one name, or no account to
// mint from.
func TestSecretApprovalRefusesUnusableNamesIdentitiesAndHosts(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name      string
		selection vault.Selection
		want      string
	}{
		{"empty name", vault.Selection{Secrets: []vault.SecretSelection{{
			GCP: vault.GCPIdentity{ServiceAccount: "minter@sample-project.iam.gserviceaccount.com"},
		}}}, "environment variable name"},
		{"name with a dash", vault.Selection{Secrets: []vault.SecretSelection{{
			Name: "NPM-TOKEN",
			GCP:  vault.GCPIdentity{ServiceAccount: "minter@sample-project.iam.gserviceaccount.com"},
		}}}, "environment variable name"},
		{"name starting with a digit", vault.Selection{Secrets: []vault.SecretSelection{{
			Name: "1TOKEN",
			GCP:  vault.GCPIdentity{ServiceAccount: "minter@sample-project.iam.gserviceaccount.com"},
		}}}, "environment variable name"},
		{
			"no service account",
			vault.Selection{Secrets: []vault.SecretSelection{{Name: "NPM_TOKEN"}}},
			"is not a GCP service-account email",
		},
		{"an IP destination", secretSelection("10.0.0.1"), "only hostnames are allowed"},
	} {
		if _, err := c.selection.ApprovedGrants(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one mentioning %q", c.name, err, c.want)
		}
	}

	duplicate := secretSelection()
	duplicate.Secrets = append(duplicate.Secrets, duplicate.Secrets[0])
	if _, err := duplicate.ApprovedGrants(); err == nil || !strings.Contains(err.Error(), "duplicate secret name") {
		t.Errorf("duplicate name: err = %v", err)
	}
}

// The three kinds are approved together and come back in one deterministic list.
func TestApprovedGrantsOrdersEveryKind(t *testing.T) {
	t.Parallel()

	selection := secretSelection("europe-npm.pkg.dev:443")
	selection.Enabled = true
	selection.Profiles = []vault.ProfileSelection{{
		Name: "dev",
		Profile: vault.Profile{GCP: vault.GCPIdentity{
			ServiceAccount: "developer@sample-project.iam.gserviceaccount.com",
		}},
	}}
	selection.Registries = []vault.Registry{{
		Host: "us-docker.pkg.dev",
		GCP:  vault.GCPIdentity{ServiceAccount: "builder@sample-project.iam.gserviceaccount.com"},
	}}

	grants, err := selection.ApprovedGrants()
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	var kinds []string
	for _, grant := range grants {
		kinds = append(kinds, grant.Kind)
	}
	if !reflect.DeepEqual(kinds, []string{vault.AgentGrant, vault.BuildGrant, vault.SecretGrant}) {
		t.Fatalf("kinds = %v", kinds)
	}
}

// A registry mapping's guest flag is approved with it and lands on the build
// grant, because that flag is what the guest credential helper is answered by.
func TestRegistryApprovalCarriesGuestAccess(t *testing.T) {
	t.Parallel()

	selection := vault.Selection{Registries: []vault.Registry{
		{
			Host: "EUROPE-DOCKER.PKG.DEV", Guest: true,
			GCP: vault.GCPIdentity{ServiceAccount: "puller@sample-project.iam.gserviceaccount.com"},
		},
		{
			Host: "us-docker.pkg.dev",
			GCP:  vault.GCPIdentity{ServiceAccount: "builder@sample-project.iam.gserviceaccount.com"},
		},
	}}

	grants, err := selection.ApprovedGrants()
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	want := map[string]bool{"europe-docker.pkg.dev": true, "us-docker.pkg.dev": false}
	got := map[string]bool{}
	for _, grant := range grants {
		got[grant.Host] = grant.Guest
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("guest by host = %v, want %v", got, want)
	}
}

// Two mappings for one host that disagree about the guest are two different
// approvals, so collapsing them would approve something neither one says.
func TestRegistryApprovalRefusesConflictingGuestAccess(t *testing.T) {
	t.Parallel()

	selection := vault.Selection{Registries: []vault.Registry{
		{
			Host: "europe-docker.pkg.dev", Guest: true,
			GCP: vault.GCPIdentity{ServiceAccount: "puller@sample-project.iam.gserviceaccount.com"},
		},
		{
			Host: "europe-docker.pkg.dev",
			GCP:  vault.GCPIdentity{ServiceAccount: "puller@sample-project.iam.gserviceaccount.com"},
		},
	}}

	_, err := selection.ApprovedGrants()
	if err == nil || !strings.Contains(err.Error(), "conflicting guest access") {
		t.Fatalf("approve = %v, want conflicting guest access", err)
	}
}
