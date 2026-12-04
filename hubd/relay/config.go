// Package relay serves topic-owned applications on isolated, ephemeral origins.
package relay

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relayca"
)

// DefaultScheme is the relay's scheme when nothing names one.
const DefaultScheme = "https"

// Config names the browser-facing relay, independently of the hub's address.
// Host is a DNS authority, including the public port when it is nondefault.
type Config struct {
	Host   string
	Scheme string
}

func (c Config) Check(hubURL string, origins []string) error {
	if c.Host == "" {
		return nil
	}
	u, err := url.Parse(c.Scheme + "://" + c.Host)
	if err != nil || u.Host != c.Host || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || (c.Scheme != "http" && c.Scheme != "https") {
		return fmt.Errorf("relay requires an http or https scheme and a DNS authority")
	}
	host := u.Hostname()
	// Reserve a 63-character service label, a 17-character topic label and
	// their two dots within the DNS 253-character limit.
	if net.ParseIP(host) != nil || len(host) > relayca.MaxHostLength || !dnsName(host) {
		return fmt.Errorf("relay host must be a lowercase DNS name of at most 171 characters")
	}
	if strings.Contains(c.Host, ":") {
		port, err := strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != u.Port() {
			return fmt.Errorf("relay port must be between 1 and 65535")
		}
	}
	// Plaintext is only offered for the browser's potentially trustworthy local
	// namespace. Secure cookies stay secure; browser support is a separate probe.
	if c.Scheme == "http" && host != "localhost" && !strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("http relay hosts must be localhost or below .localhost")
	}
	for _, origin := range append([]string{hubURL}, origins...) {
		parsed, err := url.Parse(origin)
		if err != nil {
			return fmt.Errorf("parse hub origin: %w", err)
		}
		name := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
		// Never let a target share the hub's authenticated origin namespace.
		if name == host || strings.HasSuffix(name, "."+host) {
			return fmt.Errorf("hub public URL and origins must be outside the relay host namespace")
		}
	}
	return nil
}

// CheckListener validates the optional direct TLS listener independently of the
// public relay port. Port zero is useful for isolated local instances and tests.
func (c Config) CheckListener(address string) error {
	if address == "" {
		return nil
	}
	if c.Host == "" || c.Scheme != "https" {
		return fmt.Errorf("relay-listen requires an enabled https relay")
	}
	_, port, err := net.SplitHostPort(address)
	number, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || number < 0 || number > 65535 {
		return fmt.Errorf("relay-listen must be a TCP address with port 0 to 65535")
	}
	return nil
}

func dnsName(name string) bool {
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if c != '-' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
				return false
			}
		}
	}
	return true
}

func (c Config) authority() string {
	if c.Scheme == "https" {
		return strings.TrimSuffix(c.Host, ":443")
	}
	return strings.TrimSuffix(c.Host, ":80")
}

func (c Config) origin(id string) string { return c.Scheme + "://" + id + "." + c.authority() }

// Origin is the relay's own scheme and authority, without the scheme's
// default port: the parent of every lease origin.
func (c Config) Origin() string { return c.Scheme + "://" + c.authority() }
