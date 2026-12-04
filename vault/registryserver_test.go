package vault_test

import (
	"slices"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// What the Docker CLI writes to a credential helper's stdin and what an
// approval names are two spellings of one authority.
func TestCanonicalRegistryServerMatchesTheApprovedAuthority(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ server, want string }{
		{"europe-docker.pkg.dev", "europe-docker.pkg.dev"},
		{"EUROPE-DOCKER.PKG.DEV", "europe-docker.pkg.dev"},
		{"https://europe-docker.pkg.dev/v2/", "europe-docker.pkg.dev"},
		{"registry.example.com:0443", "registry.example.com:443"},
		{"https://index.docker.io/v1/", "docker.io"},
		{"registry-1.docker.io", "docker.io"},
		{"registry.hub.docker.com", "docker.io"},
		{" docker.io\n", "docker.io"},
	} {
		got, err := vault.CanonicalRegistryServer(tc.server)
		if err != nil || got != tc.want {
			t.Errorf("CanonicalRegistryServer(%q) = %q, %v; want %q", tc.server, got, err, tc.want)
		}
	}
	for _, server := range []string{"", ".pkg.dev", "127.0.0.1", "ftp://registry.example.com", "localhost:5000"} {
		if got, err := vault.CanonicalRegistryServer(server); err == nil {
			t.Errorf("CanonicalRegistryServer(%q) = %q, want a refusal", server, got)
		}
	}
}

// One rule, applied to a mapping's host and to the host a pull asks for: every
// name of Docker Hub is the authority an approval calls docker.io, and no
// other host moves.
func TestCanonicalRegistryHostCollapsesEveryDockerHubName(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ authority, want string }{
		{"docker.io", "docker.io"},
		{"docker.io:443", "docker.io"},
		{"index.docker.io", "docker.io"},
		{"index.docker.io:443", "docker.io"},
		{"INDEX.DOCKER.IO", "docker.io"},
		{"registry-1.docker.io", "docker.io"},
		{"registry-1.docker.io:0443", "docker.io"},
		{"registry.hub.docker.com", "docker.io"},
		{"registry.hub.docker.com:443", "docker.io"},
		{"index.docker.io:5000", "index.docker.io:5000"},
		{"europe-docker.pkg.dev", "europe-docker.pkg.dev"},
		{"europe-docker.pkg.dev:443", "europe-docker.pkg.dev:443"},
		{"localhost:5000", "localhost:5000"},
		{"127.0.0.1:443", "127.0.0.1:443"},
		{"", ""},
	} {
		if got := vault.CanonicalRegistryHost(tc.authority); got != tc.want {
			t.Errorf("CanonicalRegistryHost(%q) = %q, want %q", tc.authority, got, tc.want)
		}
	}

	hub := vault.RegistryHostNames("registry-1.docker.io")
	want := []string{"docker.io", "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com"}
	if !slices.Equal(hub, want) {
		t.Errorf("RegistryHostNames(Docker Hub) = %v, want %v", hub, want)
	}
	if other := vault.RegistryHostNames("europe-docker.pkg.dev"); !slices.Equal(other, []string{"europe-docker.pkg.dev"}) {
		t.Errorf("RegistryHostNames(other) = %v, want the host alone", other)
	}

	// A mapping written under any of the names is stored, approved and matched
	// as the one authority.
	for _, spelled := range append([]string{"docker.io:443"}, want...) {
		got, err := vault.ExactGrantHost(spelled)
		if err != nil || got != "docker.io" {
			t.Errorf("ExactGrantHost(%q) = %q, %v; want docker.io", spelled, got, err)
		}
	}
}
