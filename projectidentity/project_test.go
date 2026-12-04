package projectidentity_test

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func TestCanonicalInstance(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{"https://GITLAB.com:443/", "https://gitlab.com"},
		{"https://code.example:8443/apps/gitlab/", "https://code.example:8443/apps/gitlab"},
		{"https://[2001:db8::1]:443/", "https://[2001:db8::1]"},
	} {
		t.Run(test.input, func(t *testing.T) {
			got, err := projectidentity.CanonicalInstance(test.input)
			if err != nil || got != test.want {
				t.Fatalf("CanonicalInstance(%q) = %q, %v; want %q", test.input, got, err, test.want)
			}
		})
	}
	for _, input := range []string{
		"", "http://gitlab.com", "https://token@code.example", "https://code.example?", "https://code.example#",
		"https://code.example/a/../b", "https://code.example/a//b", "https://code.example/a%2fb",
		"https://code.example:", "https://code.example:0", "https://code.example:65536",
		"https://code.example/gitlab/api/v4", "https://code.example/api/v3/repos",
	} {
		t.Run(input, func(t *testing.T) {
			if got, err := projectidentity.CanonicalInstance(input); err == nil {
				t.Fatalf("accepted invalid instance %q as %q", input, got)
			}
		})
	}
}

func TestInstanceFolder(t *testing.T) {
	for _, test := range []struct{ instance, want string }{
		{"https://github.com", "github.com"},
		{"https://git.corp:8443", "git.corp_8443"},
		{"https://git.corp/gitlab", "git.corp_gitlab"},
		{"https://git.corp:8443/gitlab", "git.corp_8443_gitlab"},
		{"https://[::1]:8443/gitlab", "[__1]_8443_gitlab"},
	} {
		t.Run(test.instance, func(t *testing.T) {
			if got := projectidentity.InstanceFolder(test.instance); got != test.want {
				t.Fatalf("InstanceFolder(%q) = %q, want %q", test.instance, got, test.want)
			}
		})
	}
}

func TestDescriptorValidation(t *testing.T) {
	id := int64(71)
	valid := projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: "https://code.example/gitlab", Namespace: "acme/platform/infra", UpstreamID: &id}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*projectidentity.Descriptor){
		func(d *projectidentity.Descriptor) { d.Provider = "unknown" },
		func(d *projectidentity.Descriptor) { d.Provider = projectidentity.GitHub },
		func(d *projectidentity.Descriptor) { d.Instance += "/" },
		func(d *projectidentity.Descriptor) { d.Namespace = "acme/../infra" },
		func(d *projectidentity.Descriptor) { d.Namespace = "acme/-infra" },
		func(d *projectidentity.Descriptor) { d.Namespace = "acme/infra;touch" },
		func(d *projectidentity.Descriptor) { id := int64(0); d.UpstreamID = &id },
	} {
		d := valid
		change(&d)
		if err := d.Validate(); err == nil {
			t.Fatalf("accepted invalid descriptor %+v", d)
		}
	}
	valid.UpstreamID = nil
	if err := valid.Validate(); err != nil {
		t.Fatalf("unverified upstream identity: %v", err)
	}
}

func TestNamespaceComparisonUsesProvider(t *testing.T) {
	d := projectidentity.Descriptor{Provider: projectidentity.GitLab, Namespace: "acme/Infra"}
	if d.SameNamespace("acme/infra") {
		t.Fatal("GitLab namespace was case-folded")
	}
	d.Provider = projectidentity.GitHub
	if !d.SameNamespace("ACME/infra") {
		t.Fatal("GitHub namespace was not case-folded")
	}
}
