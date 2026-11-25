package vault

import (
	"strings"
	"testing"
)

func TestCheckDeclaredGrants(t *testing.T) {
	t.Parallel()
	identity := GCPIdentity{ServiceAccount: "declared@sample-project.iam.gserviceaccount.com", DefaultProject: "sample-project"}
	provisioned := identity
	provisioned.Create = true
	provisioned.Bindings = []IAMBinding{{Role: "roles/storage.objectViewer", Bucket: "sample-bucket"}}
	terraform := Terraform{Output: "vault.tf"}
	declared := Config{
		Profiles: map[string]Profile{"dev": {
			GCP: provisioned, Terraform: terraform,
			Network: Network{Allow: []string{"storage.googleapis.com:00443", "IAM.GOOGLEAPIS.COM"}},
		}},
		Registries: []Registry{{Host: "registry-1.docker.io:443", GCP: provisioned, Guest: true, Terraform: terraform}},
		Secrets:    []Secret{{Name: "NPM_TOKEN", GCP: provisioned, Terraform: terraform}},
	}
	selection := func() Selection {
		return Selection{
			Profiles: []ProfileSelection{{Name: "dev", Profile: Profile{
				GCP: identity, Network: Network{Allow: []string{"iam.googleapis.com", "STORAGE.GOOGLEAPIS.COM:443", "iam.googleapis.com"}},
			}}},
			Registries: []Registry{{Host: "INDEX.DOCKER.IO", GCP: identity, Guest: true}},
			Secrets:    []SecretSelection{{Name: "NPM_TOKEN", GCP: identity}},
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*Selection)
		want   string
	}{
		{name: "all match"},
		{"unknown profile", func(s *Selection) { s.Profiles[0].Name = "unknown" }, `profile "unknown"`},
		{"profile service account", func(s *Selection) {
			s.Profiles[0].Profile.GCP.ServiceAccount = "other-reader@sample-project.iam.gserviceaccount.com"
		}, `profile "dev" does not match the declared GCP identity`},
		{"profile default project", func(s *Selection) {
			s.Profiles[0].Profile.GCP.DefaultProject = "other-project"
		}, `profile "dev" does not match the declared GCP identity`},
		{"profile extra host", func(s *Selection) {
			s.Profiles[0].Profile.Network.Allow = append(s.Profiles[0].Profile.Network.Allow, "other.example.com")
		}, `profile "dev" does not match the declared hosts`},
		{"profile missing host", func(s *Selection) {
			s.Profiles[0].Profile.Network.Allow = []string{"iam.googleapis.com"}
		}, `profile "dev" does not match the declared hosts`},
		{"unknown registry", func(s *Selection) { s.Registries[0].Host = "elsewhere.example.com" }, `registry "elsewhere.example.com"`},
		{"registry guest", func(s *Selection) { s.Registries[0].Guest = false }, `registry "docker.io"`},
		{"registry service account", func(s *Selection) {
			s.Registries[0].GCP.ServiceAccount = "other-reader@sample-project.iam.gserviceaccount.com"
		}, `registry "docker.io"`},
		{"registry default project", func(s *Selection) {
			s.Registries[0].GCP.DefaultProject = "other-project"
		}, `registry "docker.io"`},
		{"unknown secret", func(s *Selection) { s.Secrets[0].Name = "OTHER_TOKEN" }, `secret "OTHER_TOKEN"`},
		{"secret identity", func(s *Selection) {
			s.Secrets[0].GCP.ServiceAccount = "other-reader@sample-project.iam.gserviceaccount.com"
		}, `secret "NPM_TOKEN" does not match the declared GCP identity`},
		{"secret hosts", func(s *Selection) { s.Secrets[0].Hosts = []string{"elsewhere.example.com"} }, `secret "NPM_TOKEN" does not match the declared hosts`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := selection()
			if tc.change != nil {
				tc.change(&asked)
			}
			grants, err := asked.ApprovedGrants()
			if err != nil {
				t.Fatalf("selection should pass shape validation: %v", err)
			}
			err = CheckDeclaredGrants(grants, declared)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("CheckDeclaredGrants = %v, want %q", err, tc.want)
			}
		})
	}
}
