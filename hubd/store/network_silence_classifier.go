package store

import (
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

type silenceRule struct {
	match  NetworkSilenceMatch
	parsed vault.NetworkRule
}

// NetworkSilenceClassifier is a request-local index, built after releasing DB
// rows. Rules are parsed once and project lookups never scan other checkouts.
type NetworkSilenceClassifier struct {
	global       []silenceRule
	projects     map[string][]silenceRule
	rules        map[string]vault.NetworkRule
	destinations map[DenialDestination]vault.NetworkRule
}

func (r NetworkSilenceRules) Classifier() (*NetworkSilenceClassifier, error) {
	c := &NetworkSilenceClassifier{projects: map[string][]silenceRule{}, rules: map[string]vault.NetworkRule{}, destinations: map[DenialDestination]vault.NetworkRule{}}
	parse := func(raw, source string) (silenceRule, error) {
		parsed, exists := c.rules[raw]
		if !exists {
			var err error
			parsed, err = vault.ParseNetworkRule(raw)
			if err != nil {
				return silenceRule{}, fmt.Errorf("parse stored %s silence rule: %w", source, err)
			}
			c.rules[raw] = parsed
		}
		return silenceRule{match: NetworkSilenceMatch{Rule: raw, Source: source}, parsed: parsed}, nil
	}
	for _, raw := range r.Global {
		rule, err := parse(raw, "global")
		if err != nil {
			return nil, err
		}
		c.global = append(c.global, rule)
	}
	for _, project := range r.Projects {
		for _, raw := range project.Rules {
			rule, err := parse(raw, "project")
			if err != nil {
				return nil, err
			}
			c.projects[project.TopicID] = append(c.projects[project.TopicID], rule)
		}
	}
	return c, nil
}

func (c *NetworkSilenceClassifier) destination(dest DenialDestination) vault.NetworkRule {
	parsed, exists := c.destinations[dest]
	if !exists {
		parsed = dest.ParsedNetworkRule()
		c.destinations[dest] = parsed
	}
	return parsed
}

func (c *NetworkSilenceClassifier) Matches(topic string, dest DenialDestination) []NetworkSilenceMatch {
	if len(c.global) == 0 && len(c.projects[topic]) == 0 {
		return nil
	} // No declarations can classify this checkout as silenced.
	exact := c.destination(dest)
	var matches []NetworkSilenceMatch
	for _, rules := range [][]silenceRule{c.global, c.projects[topic]} {
		for _, rule := range rules {
			if rule.parsed.Covers(exact) {
				matches = append(matches, rule.match)
			}
		}
	}
	return matches
}

// Silenced avoids allocating attribution lists for the sidebar count.
func (c *NetworkSilenceClassifier) Silenced(topic string, dest DenialDestination) bool {
	if len(c.global) == 0 && len(c.projects[topic]) == 0 {
		return false
	} // No declarations: retain every historical destination in the count.
	exact := c.destination(dest)
	for _, rules := range [][]silenceRule{c.global, c.projects[topic]} {
		for _, rule := range rules {
			if rule.parsed.Covers(exact) {
				return true
			}
		}
	}
	return false
}

// Overlaps checks the complete project scope because batch writes are node-wide.
func (c *NetworkSilenceClassifier) Overlaps(rule string) bool {
	parsed, err := vault.ParseNetworkRule(rule)
	if err != nil {
		return true
	} // Unsafe batch candidates must not be offered.
	for _, silence := range c.rules {
		if silence.Overlaps(parsed) {
			return true
		}
	}
	return false
}
