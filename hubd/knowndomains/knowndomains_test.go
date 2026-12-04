package knowndomains_test

import (
	"slices"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/knowndomains"
)

const sample = `{
  "sources": [{"id": "s", "name": "Sample", "url": "https://example.test/list"}],
  "groups": [
    {"name": "Go", "sources": ["s"], "domains": ["proxy.golang.org", "storage.googleapis.com"]},
    {"name": "Dart", "sources": ["s"], "domains": ["pub.dev", "storage.googleapis.com"]},
    {"name": "GitHub", "sources": ["s"], "domains": ["*.githubusercontent.com", "github.com", "raw.githubusercontent.com"]},
    {"name": "Deep", "sources": ["s"], "domains": ["*.objects.githubusercontent.com"]}
  ]
}`

func TestLookupNamesEveryGroupAndTheRuleToWrite(t *testing.T) {
	t.Parallel()

	catalog, err := knowndomains.Parse([]byte(sample))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for _, tc := range []struct {
		host   string
		groups []string
		rule   string
	}{
		{"proxy.golang.org", []string{"Go"}, "proxy.golang.org"},
		{"PROXY.golang.org.", []string{"Go"}, "proxy.golang.org"},
		{"storage.googleapis.com", []string{"Go", "Dart"}, "storage.googleapis.com"},
		// A wildcard beats an exact entry for the same name.
		{"raw.githubusercontent.com", []string{"GitHub"}, ".githubusercontent.com"},
		{"githubusercontent.com", []string{"GitHub"}, ".githubusercontent.com"},
		// The most specific wildcard is the rule; both groups still name it.
		{"a.objects.githubusercontent.com", []string{"GitHub", "Deep"}, ".objects.githubusercontent.com"},
	} {
		match, ok := catalog.Lookup(tc.host)
		if !ok || !slices.Equal(match.Groups, tc.groups) || match.Rule != tc.rule {
			t.Errorf("Lookup(%q) = %+v, %v; want groups %v rule %q", tc.host, match, ok, tc.groups, tc.rule)
		}
	}
	for _, host := range []string{"golang.org", "notgithubusercontent.com", "api.github.com", ""} {
		if match, ok := catalog.Lookup(host); ok {
			t.Errorf("Lookup(%q) = %+v, want unknown", host, match)
		}
	}
}

func TestParseRefusesAMalformedCatalogue(t *testing.T) {
	t.Parallel()

	for name, data := range map[string]string{
		"unknown source": `{"sources": [], "groups": [{"name": "Go", "sources": ["s"], "domains": ["a.test"]}]}`,
		"no source":      `{"sources": [], "groups": [{"name": "Go", "sources": [], "domains": ["a.test"]}]}`,
		"uppercase":      `{"sources": [{"id": "s", "url": "u"}], "groups": [{"name": "Go", "sources": ["s"], "domains": ["A.test"]}]}`,
		"port":           `{"sources": [{"id": "s", "url": "u"}], "groups": [{"name": "Go", "sources": ["s"], "domains": ["a.test:443"]}]}`,
		"inner star":     `{"sources": [{"id": "s", "url": "u"}], "groups": [{"name": "Go", "sources": ["s"], "domains": ["a.*.test"]}]}`,
		"no url":         `{"sources": [{"id": "s"}], "groups": []}`,
	} {
		if _, err := knowndomains.Parse([]byte(data)); err == nil {
			t.Errorf("%s: Parse accepted %s", name, data)
		}
	}
}

// The shipped catalogue parses, and names the destination the feature exists
// for: Go's module proxy, under Go's wildcard.
func TestTheEmbeddedCatalogueParses(t *testing.T) {
	t.Parallel()

	catalog := knowndomains.Default()
	if len(catalog.Groups) == 0 || len(catalog.Sources) == 0 {
		t.Fatalf("embedded catalogue is empty: %d groups, %d sources", len(catalog.Groups), len(catalog.Sources))
	}
	match, ok := catalog.Lookup("proxy.golang.org")
	if !ok || !slices.Contains(match.Groups, "Go") || match.Rule != ".golang.org" {
		t.Fatalf("proxy.golang.org = %+v, %v; want the Go group and its wildcard rule", match, ok)
	}
}
