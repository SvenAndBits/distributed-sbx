package auth

import (
	"errors"
	"fmt"
	"net/url"
)

// Who the hub will talk to.
//
// A hub that served its own UI could answer this from the request in front of
// it: the browser was on the hub's origin, so the Host header was the origin.
// This one serves no UI, so the browser is somewhere else — a static host, a
// desktop shell, a developer's Vite server — and the hub has no way to find out
// where. It has to be told.
//
// That is a configuration burden, and it is the honest one. Trusting an
// attacker-supplied header to say who may talk to you is not a boundary.

// Config is who this hub answers.
type Config struct {
	// Origins are the exact origins the web app is served from, as a browser
	// writes them: scheme://host[:port], no path, no trailing slash. A request
	// carrying an Origin header that is not one of these is refused.
	//
	// Empty is legal and means no browser may reach this hub — nodes still
	// enroll, since a node is not a browser and sends no Origin.
	Origins []string
}

// Check reports what is wrong with a configuration, if anything.
func (c Config) Check() error {
	var problems []error

	for _, origin := range c.Origins {
		if err := checkOrigin(origin); err != nil {
			problems = append(problems, err)
		}
	}

	return errors.Join(problems...)
}

func checkOrigin(origin string) error {
	parsed, err := url.Parse(origin)
	if err != nil {
		return fmt.Errorf("origin %q is not a URL: %w", origin, err)
	}

	switch {
	case parsed.Scheme != "http" && parsed.Scheme != "https":
		return fmt.Errorf("origin %q needs an http or https scheme", origin)
	case parsed.Host == "":
		return fmt.Errorf("origin %q needs a host", origin)
	case parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "":
		return fmt.Errorf("origin %q is scheme://host[:port] and nothing else", origin)
	}

	return nil
}
