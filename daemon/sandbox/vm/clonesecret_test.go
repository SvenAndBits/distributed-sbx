package vm

import (
	"fmt"
	"strings"
	"testing"
)

func TestNewCloneSecretShapesTheRepositoryURL(t *testing.T) {
	secret, err := NewCloneSecret("https://GitHub.com/acme/topic.git", "the-pat")
	if err != nil {
		t.Fatal(err)
	}
	if secret.token != "the-pat" {
		t.Errorf("token = %q, want the PAT handed in", secret.token)
	}
	// Lowercased, because the runtime's proxy compares the substitution host
	// against the request's lowercased Host header, byte for byte.
	if secret.host != "github.com" || secret.egress != "github.com" {
		t.Errorf("host = %q, egress = %q, want github.com twice", secret.host, secret.egress)
	}
	if !secret.requireTLS {
		t.Error("an https repository's secret does not require TLS")
	}
}

func TestNewCloneSecretKeepsThePortForEgressAndStripsItForMatching(t *testing.T) {
	secret, err := NewCloneSecret("http://10.0.0.5:8080/topic.git", "the-pat")
	if err != nil {
		t.Fatal(err)
	}
	// The egress rule needs the port the URL named; the proxy's host match
	// strips ports itself, so the match form must not carry one.
	if secret.egress != "10.0.0.5:8080" {
		t.Errorf("egress = %q, want the host and port as the URL wrote them", secret.egress)
	}
	if secret.host != "10.0.0.5" {
		t.Errorf("host = %q, want the bare host", secret.host)
	}
	// The substitution requirement is the URL's own transport: an http
	// repository is substituted on plain HTTP, not silently never.
	if secret.requireTLS {
		t.Error("an http repository's secret requires TLS, so it would never substitute")
	}
}

// TestNewCloneSecretKeepsTheRuntimeHostAlias: the secret carries the alias on
// both sides — the name substitution matches, and the destination the URL
// named. What the firewall makes of that destination is the policy's, and
// `policy_test.go` is where the "host" group it becomes is asserted; a secret
// that shaped its own entry is how the clone's path and every other declared
// destination came to disagree.
func TestNewCloneSecretKeepsTheRuntimeHostAlias(t *testing.T) {
	secret, err := NewCloneSecret("http://"+RuntimeHostAlias+":38535/topic.git", "the-pat")
	if err != nil {
		t.Fatal(err)
	}
	if secret.host != RuntimeHostAlias {
		t.Errorf("host = %q, want the alias for substitution to match", secret.host)
	}
	if secret.egress != RuntimeHostAlias+":38535" {
		t.Errorf("egress = %q, want the host and port as the URL wrote them", secret.egress)
	}
}

func TestNewCloneSecretPlaceholdersAreUniquePerPreparation(t *testing.T) {
	first, err := NewCloneSecret("https://github.com/acme/topic.git", "the-pat")
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewCloneSecret("https://github.com/acme/topic.git", "the-pat")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*CloneSecret{first, second} {
		if !strings.HasPrefix(s.Placeholder(), "distributed-clone-") || len(s.Placeholder()) < 40 {
			t.Errorf("placeholder %q is not the named random form", s.Placeholder())
		}
	}
	if first.Placeholder() == second.Placeholder() {
		t.Error("two preparations minted the same placeholder — it is not per-topic random")
	}
}

func TestNewCloneSecretRefusesIncompleteSources(t *testing.T) {
	for name, in := range map[string]struct{ url, token string }{
		"no repository": {"", "the-pat"},
		"no host":       {"/just/a/path.git", "the-pat"},
		"no credential": {"https://github.com/acme/topic.git", ""},
	} {
		if _, err := NewCloneSecret(in.url, in.token); err == nil {
			t.Errorf("%s: a secret was minted from url %q, token %q", name, in.url, in.token)
		}
	}
}

// TestNewCloneSecretRefusesCredentialsInTheURL: a userinfo-bearing origin
// would land on the guest git's command line and in the clone's .git/config
// verbatim — the at-rest leak this mechanism exists to kill — so it is
// refused, and the refusal itself repeats no part of the userinfo.
func TestNewCloneSecretRefusesCredentialsInTheURL(t *testing.T) {
	for name, repoURL := range map[string]string{
		"user and password": "https://x-access-token:ghp_secret123@github.com/acme/topic.git",
		"bare token user":   "https://ghp_secret123@github.com/acme/topic.git",
	} {
		_, err := NewCloneSecret(repoURL, "the-pat")
		if err == nil {
			t.Errorf("%s: a secret was minted from %q", name, repoURL)
			continue
		}
		if strings.Contains(err.Error(), "ghp_secret123") || strings.Contains(err.Error(), "x-access-token") {
			t.Errorf("%s: the refusal repeats the URL's credentials: %v", name, err)
		}
	}
}

// TestCloneSecretFormatsWithoutTheToken: a %v, %+v or %#v of the secret — the
// classic credential-in-a-log-line accident — prints the host and never the
// PAT, dereferenced or not.
func TestCloneSecretFormatsWithoutTheToken(t *testing.T) {
	secret, err := NewCloneSecret("https://github.com/acme/topic.git", "the-real-pat")
	if err != nil {
		t.Fatal(err)
	}
	for _, formatted := range []string{
		fmt.Sprintf("%v", secret),
		fmt.Sprintf("%+v", secret),
		fmt.Sprintf("%#v", secret),
		fmt.Sprintf("%+v", *secret),
	} {
		if strings.Contains(formatted, "the-real-pat") {
			t.Errorf("the PAT leaked into a formatted secret: %s", formatted)
		}
		if !strings.Contains(formatted, "github.com") {
			t.Errorf("the formatted secret does not even name the host: %s", formatted)
		}
	}
}
