package protocol

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

// MaxRepositoryURLBytes leaves room for public source metadata in the bounded
// SSH snapshot transport without reducing the existing user-settings budget.
const MaxRepositoryURLBytes = 8 << 10

// RepositorySource contains only provider-returned public working-copy URLs.
// Host checkout honors the node user's provider CLI protocol. Sandbox initial
// checkout always uses HTTPSCloneURL with the separately configured project PAT.
type RepositorySource struct {
	SSHCloneURL   string `json:"sshCloneUrl"`
	HTTPSCloneURL string `json:"httpsCloneUrl"`
}

// ProjectDescriptor is a portable provider identity, never a hub-local project ID.
type ProjectDescriptor = projectidentity.Descriptor

// ValidateProject binds public clone endpoints to the selected deployment and
// namespace. SSH endpoints remain independent of the web host and deployment path.
func (s RepositorySource) ValidateProject(project ProjectDescriptor) error {
	if err := project.Validate(); err != nil {
		return fmt.Errorf("validate repository project: %w", err)
	}
	_, sshPath, err := SSHRepositoryURL(s.SSHCloneURL)
	if err != nil {
		return err
	}
	httpsURL, httpsPath, err := httpsRepositoryURL(s.HTTPSCloneURL)
	if err != nil {
		return err
	}
	instance, _ := url.Parse(project.Instance)
	wantPath := strings.TrimPrefix(instance.Path+"/"+project.Namespace, "/")
	// Caller validation: deployment prefixes belong to HTTPS paths, not to the
	// namespace, and a selected instance never authorizes another HTTPS origin.
	if !strings.EqualFold(httpsURL.Hostname(), instance.Hostname()) || httpsPort(httpsURL) != httpsPort(instance) || !project.SameNamespace(sshPath) ||
		!sameRepositoryPath(project.Provider, httpsPath, wantPath) {
		return errors.New("repository source URLs do not match the selected project instance and namespace")
	}
	return nil
}

// MatchesProjectRemote proves endpoint and provider-specific path equality.
func (s RepositorySource) MatchesProjectRemote(project ProjectDescriptor, remote string) bool {
	if s.ValidateProject(project) != nil {
		return false
	}
	if got, path, err := SSHRepositoryURL(remote); err == nil {
		want, wantPath, err := SSHRepositoryURL(s.SSHCloneURL)
		return err == nil && got == want && sameRepositoryPath(project.Provider, path, wantPath)
	}
	want, wantPath, err := httpsRepositoryURL(s.HTTPSCloneURL)
	if err != nil {
		return false
	}
	got, path, err := httpsRepositoryURL(remote)
	if err != nil {
		return false
	}
	return strings.EqualFold(got.Hostname(), want.Hostname()) && httpsPort(got) == httpsPort(want) && sameRepositoryPath(project.Provider, path, wantPath)
}

func httpsPort(u *url.URL) string {
	if u.Port() == "" {
		return "443"
	}
	return u.Port()
}

func sameRepositoryPath(provider projectidentity.Provider, a, b string) bool {
	if provider == projectidentity.GitHub {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// SSHEndpoint is the exact OpenSSH destination, independent of an API host.
type SSHEndpoint struct {
	Host string `json:"host"`
	User string `json:"user"`
	Port uint16 `json:"port"`
}

// Validate protects OpenSSH configuration syntax and TCP network authority.
func (e SSHEndpoint) Validate() error {
	if len(e.User) > MaxRepositoryURLBytes || !repositorySegment(e.User) || !repositoryHost(e.Host) || e.Port == 0 {
		return errors.New("SSH endpoint requires a valid host, user and TCP port")
	}
	return nil
}

// Address is an explicit host:port network-policy destination, including port 22.
func (e SSHEndpoint) Address() string { return net.JoinHostPort(e.Host, strconv.Itoa(int(e.Port))) }

// SSHRepositoryURL accepts provider SCP-like and ssh:// URLs, not Git's local,
// command or configuration syntaxes. It returns a namespace without .git.
func SSHRepositoryURL(raw string) (SSHEndpoint, string, error) {
	// Bound provider metadata before parsing or copying it into public snapshots.
	if len(raw) > MaxRepositoryURLBytes {
		return SSHEndpoint{}, "", fmt.Errorf("repository SSH URL exceeds the maximum %d bytes", MaxRepositoryURLBytes)
	}
	invalid := errors.New("repository SSH URL must name a user, host, port and repository path")
	var endpoint SSHEndpoint
	var path string
	endpoint.Port = 22
	if strings.HasPrefix(raw, "ssh://") {
		u, err := url.Parse(raw)
		if err != nil || u.User == nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || strings.HasSuffix(u.Host, ":") {
			return endpoint, "", invalid
		}
		if _, password := u.User.Password(); password {
			return endpoint, "", invalid
		}
		endpoint.Host, endpoint.User, path = u.Hostname(), u.User.Username(), strings.TrimPrefix(u.Path, "/")
		if u.Port() != "" {
			n, err := strconv.ParseUint(u.Port(), 10, 16)
			if err != nil || n == 0 || u.Port() != strconv.FormatUint(n, 10) {
				return endpoint, "", invalid
			}
			endpoint.Port = uint16(n)
		}
	} else {
		user, destination, ok := strings.Cut(raw, "@")
		if !ok {
			return endpoint, "", invalid
		}
		endpoint.User = user
		if strings.HasPrefix(destination, "[") {
			host, rest, ok := strings.Cut(destination, "]:")
			if !ok {
				return endpoint, "", invalid
			}
			endpoint.Host, path = strings.TrimPrefix(host, "["), rest
		} else {
			host, rest, ok := strings.Cut(destination, ":")
			if !ok {
				return endpoint, "", invalid
			}
			endpoint.Host, path = host, rest
		}
	}
	endpoint.Host = strings.ToLower(endpoint.Host)
	// Defend OpenSSH configuration, command arguments and paths from source
	// metadata containing options, shell syntax, traversal or wildcard hosts.
	if !repositorySegment(endpoint.User) || !repositoryHost(endpoint.Host) || !repositoryPath(path) {
		return SSHEndpoint{}, "", invalid
	}
	return endpoint, strings.TrimSuffix(path, ".git"), nil
}

func repositorySegment(s string) bool {
	if s == "" || s == "." || s == ".." || strings.HasPrefix(s, "-") {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-', c == '.':
		default:
			return false
		}
	}
	return true
}

func repositoryHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !repositorySegment(label) || len(label) > 63 || strings.HasSuffix(label, "-") {
			return false
		}
	}
	return true
}

func repositoryPath(path string) bool {
	parts := strings.Split(strings.TrimSuffix(path, ".git"), "/")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if !repositorySegment(part) {
			return false
		}
	}
	return true
}

func httpsRepositoryURL(raw string) (*url.URL, string, error) {
	if len(raw) > MaxRepositoryURLBytes {
		return nil, "", fmt.Errorf("repository HTTPS URL exceeds the maximum %d bytes", MaxRepositoryURLBytes)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || !repositoryHost(u.Hostname()) || strings.HasSuffix(u.Host, ":") || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || !repositoryPath(strings.TrimPrefix(u.Path, "/")) {
		return nil, "", errors.New("repository HTTPS URL must name a host and repository path without credentials")
	}
	if u.Port() != "" {
		n, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || n == 0 || u.Port() != strconv.FormatUint(n, 10) {
			return nil, "", errors.New("repository HTTPS URL has an invalid port")
		}
	}
	return u, strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), ".git"), nil
}
