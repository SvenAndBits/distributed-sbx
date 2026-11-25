// Package projectidentity defines repository identities shared by the hub, node
// protocol and portable session archives. A connection is not a project identity.
package projectidentity

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"strconv"
	"strings"
)

type Provider string

const (
	GitHub Provider = "github"
	GitLab Provider = "gitlab"
)

// InstanceFolder encodes a canonical HTTPS instance URL as one checkout path segment.
func InstanceFolder(instance string) string {
	return strings.NewReplacer(":", "_", "/", "_").Replace(strings.TrimPrefix(instance, "https://"))
}

// BuilderKey selects the project's host BuildKit builder and cache. A rename
// changes the readable name component, leaving the former builder for manual removal.
func (d Descriptor) BuilderKey() (string, error) {
	// Caller validation: sandbox builders require verified upstream identity,
	// including commands pinned before hubd required it (IDL 0050).
	if d.UpstreamID == nil {
		return "", fmt.Errorf("cannot build project %s: upstream project ID is missing", d.Namespace)
	}
	return fmt.Sprintf("%s-%d-%s", InstanceFolder(d.Instance), *d.UpstreamID, path.Base(d.Namespace)), nil
}

// Descriptor is portable across hubs. UpstreamID remains nil until a provider
// lookup has verified it; hub-local database IDs never belong in this type.
type Descriptor struct {
	Provider   Provider `json:"provider"`
	Instance   string   `json:"instance"`
	Namespace  string   `json:"namespace"`
	UpstreamID *int64   `json:"upstreamId"`
}

func (d Descriptor) Validate() error {
	// Caller validation: only supported providers can authorize metadata or clone access.
	if d.Provider != GitHub && d.Provider != GitLab {
		return errors.New("project provider must be github or gitlab")
	}
	canonical, err := CanonicalInstance(d.Instance)
	if err != nil {
		return err
	}
	// Caller validation: identities have one representation before comparison or storage.
	if canonical != d.Instance {
		return errors.New("project instance must be a canonical HTTPS base URL")
	}
	if !ValidNamespace(d.Namespace) {
		return errors.New("project namespace must contain valid owner and repository path components")
	}
	// Caller validation: GitHub has exactly one owner component; GitLab permits subgroups.
	if d.Provider == GitHub && strings.Count(d.Namespace, "/") != 1 {
		return errors.New("GitHub project namespace must be owner/name")
	}
	// Caller validation: zero is not a known upstream identity.
	if d.UpstreamID != nil && *d.UpstreamID <= 0 {
		return errors.New("project upstream ID must be a positive integer")
	}
	return nil
}

// SameNamespace applies the selected provider's namespace comparison, not a
// GitHub case-folding assumption to every forge.
func (d Descriptor) SameNamespace(namespace string) bool {
	if d.Provider == GitHub {
		return strings.EqualFold(d.Namespace, namespace)
	}
	return d.Namespace == namespace
}

func ValidNamespace(namespace string) bool {
	parts := strings.Split(namespace, "/")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if !validSegment(part) {
			return false
		}
	}
	return true
}

func validSegment(segment string) bool {
	if segment == "" || segment == "." || segment == ".." || strings.HasPrefix(segment, "-") {
		return false
	}
	for _, c := range segment {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

// CanonicalInstance validates a web/deployment base, retaining deployment path
// and nondefault port. API endpoint paths are not deployment identity.
func CanonicalInstance(instance string) (string, error) {
	u, err := url.Parse(instance)
	// Caller validation: credentials, query and fragments cannot identify a service.
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(instance, "#") || u.Opaque != "" {
		return "", errors.New("project instance must be an HTTPS base URL without credentials, query or fragment")
	}
	// Caller validation: preserve literal deployment paths without ambiguous escapes or traversal.
	if u.RawPath != "" || strings.ContainsAny(u.Path, "\\\x00\r\n\t") || (u.Path != "" && path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/")) && u.Path != "/" {
		return "", errors.New("project instance path must not contain escapes, traversal or repeated separators")
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", errors.New("project instance port must be between 1 and 65535")
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("project instance port must be between 1 and 65535")
		}
		port = strconv.Itoa(n)
	}
	host := strings.ToLower(u.Hostname())
	u.Host = host
	if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	}
	if port != "" && port != "443" {
		u.Host = net.JoinHostPort(host, port)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	for _, endpoint := range []string{"/api/v3", "/api/v4"} {
		// Caller validation: an API endpoint is not a web/deployment base.
		if strings.HasSuffix(u.Path, endpoint) || strings.Contains(u.Path, endpoint+"/") {
			return "", fmt.Errorf("project instance must name the deployment base, not %s", endpoint)
		}
	}
	return u.String(), nil
}
