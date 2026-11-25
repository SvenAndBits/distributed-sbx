// Package knowndomains names the hostnames development tooling is known to
// reach — Go's module proxy, npm's registry, a certificate authority's OCSP
// responder — so a denied destination can say which ecosystem it belongs to.
//
// The catalogue is static: catalog.json, compiled by hand from the published
// allowlists it names in its `sources`, and refreshed the same way. Nothing
// here fetches anything.
package knowndomains

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

//go:embed catalog.json
var catalogJSON []byte

// Catalog is the parsed catalogue: every group, and the sources it came from.
type Catalog struct {
	Sources []Source `json:"sources"`
	Groups  []Group  `json:"groups"`
}

// Source is one published allowlist the catalogue was compiled from.
type Source struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Group is one ecosystem and the hostnames it reaches. A domain is an exact
// hostname or a `*.suffix` wildcard, which covers the suffix and every name
// under it.
type Group struct {
	Name    string   `json:"name"`
	Sources []string `json:"sources"`
	Domains []string `json:"domains"`
}

// Match is what the catalogue knows about one hostname.
type Match struct {
	// Groups names every group with an entry covering the host, in catalogue
	// order.
	Groups []string
	// Rule is the allow rule to write: the most specific wildcard covering the
	// host, as the overlay's leading-dot suffix, so one rule opens the
	// ecosystem's family of names; the host itself when only an exact entry
	// names it.
	Rule string
}

// Default is the embedded catalogue, parsed once. A catalogue that does not
// parse is a build defect caught by this package's tests, never an operator's.
var Default = sync.OnceValue(func() *Catalog {
	catalog, err := Parse(catalogJSON)
	if err != nil {
		panic(fmt.Sprintf("knowndomains: embedded catalogue: %v", err))
	}
	return catalog
})

// Parse reads a catalogue and checks every group names known sources and
// well-formed domains.
func Parse(data []byte) (*Catalog, error) {
	var catalog Catalog
	if err := json.Unmarshal(data, &catalog); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	ids := make(map[string]bool, len(catalog.Sources))
	for _, source := range catalog.Sources {
		if source.ID == "" || source.URL == "" {
			return nil, fmt.Errorf("source %q needs an id and a url", source.Name)
		}
		ids[source.ID] = true
	}
	for _, group := range catalog.Groups {
		if group.Name == "" {
			return nil, errors.New("a group has no name")
		}
		if len(group.Sources) == 0 {
			return nil, fmt.Errorf("group %q names no source", group.Name)
		}
		for _, id := range group.Sources {
			if !ids[id] {
				return nil, fmt.Errorf("group %q names unknown source %q", group.Name, id)
			}
		}
		for _, domain := range group.Domains {
			if domain != strings.ToLower(domain) || strings.ContainsAny(domain, ":/ ") ||
				strings.Contains(strings.TrimPrefix(domain, "*."), "*") || domain == "" {
				return nil, fmt.Errorf("group %q: %q is not a lowercase hostname or *.suffix", group.Name, domain)
			}
		}
	}
	return &catalog, nil
}

// Lookup answers what the catalogue knows about host, and false when no entry
// covers it.
func (c *Catalog) Lookup(host string) (Match, bool) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	var match Match
	wildcard := false
	for _, group := range c.Groups {
		covered := false
		for _, domain := range group.Domains {
			suffix, wild := strings.CutPrefix(domain, "*.")
			switch {
			case wild && (host == suffix || strings.HasSuffix(host, "."+suffix)):
				covered = true
				if !wildcard || len(suffix)+1 > len(match.Rule) {
					match.Rule = "." + suffix
				}
				wildcard = true
			case !wild && domain == host:
				covered = true
				if !wildcard {
					match.Rule = host
				}
			}
		}
		if covered && !slices.Contains(match.Groups, group.Name) {
			match.Groups = append(match.Groups, group.Name)
		}
	}
	return match, len(match.Groups) > 0
}
