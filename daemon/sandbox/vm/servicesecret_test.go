package vm

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

func staticEntry() sandbox.StaticService {
	return sandbox.StaticService{
		Env: "GITHUB_TOKEN",
		Inject: []sandbox.Inject{
			{Domain: "GitHub.com"},
			{Domain: "api.github.com"},
		},
	}
}

func TestServiceSecretCarriesTheCatalogEntryOverTheClonesCredential(t *testing.T) {
	clone, err := NewCloneSecret("https://github.com/acme/topic.git", "the-pat")
	if err != nil {
		t.Fatal(err)
	}
	secret := clone.ServiceSecret(staticEntry())

	if secret.token != "the-pat" {
		t.Errorf("token = %q, want the clone's PAT", secret.token)
	}
	if secret.envVar != "GITHUB_TOKEN" {
		t.Errorf("env var = %q, want the entry's", secret.envVar)
	}
	// Lowercased, for the reason the clone secret's host is: the proxy
	// compares against the request's lowercased Host, byte for byte.
	if !slices.Equal(secret.hosts, []string{"github.com", "api.github.com"}) {
		t.Errorf("hosts = %v, want the entry's inject domains, lowercased", secret.hosts)
	}
	// Fixed rather than random: GuestEnv already hands every guest terminal
	// this exact value in GH_TOKEN, granted or not — the grant injects the
	// entry's env var with the same string, so the value a terminal already
	// holds becomes live along with it.
	if secret.placeholder != GuestGitHubTokenPlaceholder {
		t.Errorf("placeholder = %q, want %q", secret.placeholder, GuestGitHubTokenPlaceholder)
	}
	if !secret.requireTLS {
		t.Error("require TLS = false for an https repository, want the clone's own true")
	}
}

func TestServiceSecretMirrorsTheClonesTransport(t *testing.T) {
	clone, err := NewCloneSecret("http://host.microsandbox.internal:8080/topic.git", "the-pat")
	if err != nil {
		t.Fatal(err)
	}
	if secret := clone.ServiceSecret(staticEntry()); secret.requireTLS {
		t.Error("require TLS = true for the loopback http fixture, want the clone's own false")
	}
}

func TestServiceSecretFormatsWithoutTheToken(t *testing.T) {
	clone, err := NewCloneSecret("https://github.com/acme/topic.git", "the-pat")
	if err != nil {
		t.Fatal(err)
	}
	secret := clone.ServiceSecret(staticEntry())

	for _, formatted := range []string{
		fmt.Sprintf("%v", secret),
		fmt.Sprintf("%+v", secret),
		fmt.Sprintf("%#v", secret),
		fmt.Sprintf("%+v", *secret),
	} {
		if strings.Contains(formatted, "the-pat") {
			t.Fatalf("a format leaked the PAT: %s", formatted)
		}
		if !strings.Contains(formatted, "REDACTED") {
			t.Errorf("formatting did not go through the redaction: %s", formatted)
		}
	}
}
