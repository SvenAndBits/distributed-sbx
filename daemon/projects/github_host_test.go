package projects_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func TestGitHubCheckoutUsesTheConfiguredInstanceHost(t *testing.T) {
	t.Setenv("GH_HOST", "unrelated.example.com")
	for _, test := range []struct {
		instance string
		host     string
	}{
		{"https://github.com", "github.com"},
		{"https://ghe.example.com", "ghe.example.com"},
		{"https://ghe.example.com:8443", "ghe.example.com:8443"},
		{"https://ghe.example.com:8443/github", "ghe.example.com:8443"},
	} {
		t.Run(test.instance, func(t *testing.T) {
			argv, log := fakeGh(t, "mkdir \"$2\"\nprintf '%s\\n' \"$GH_HOST\" > \"$2/gh-host\"\n")
			checkout := &projects.Checkout{Dir: t.TempDir(), Argv: argv}
			project := projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: test.instance, Namespace: "acme/api"}
			dir, fetched, err := checkout.Ensure(t.Context(), project, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !fetched {
				t.Fatal("new checkout was not fetched")
			}
			host, err := os.ReadFile(filepath.Join(dir, "gh-host"))
			if err != nil {
				t.Fatal(err)
			}
			if string(host) != test.host+"\n" {
				t.Fatalf("GH_HOST = %q, want %q", host, test.host)
			}
			if got := calls(t, log); len(got) != 1 || got[0] != "acme/api "+dir {
				t.Fatalf("checkout arguments = %v, want namespace and directory", got)
			}
		})
	}
}
