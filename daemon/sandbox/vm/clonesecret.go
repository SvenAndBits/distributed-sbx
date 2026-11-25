package vm

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// CloneSecret is the credential a topic's fresh clone rides on, shaped for
// wire substitution: Create registers the real per-repo PAT with the runtime,
// which holds it on the host and swaps it in for the placeholder only on
// traffic leaving the VM toward the repository's own host. The guest — its
// environment, its disk, its process table — only ever holds the placeholder.
//
// The fields are unexported on purpose. Once one of these is constructed, the
// PAT is readable by nothing outside this package: the placeholder is the one
// part a caller can take further, and it is worthless anywhere but inside the
// VM it was minted for.
type CloneSecret struct {
	// token is the real per-repo PAT. Only createOptions reads it, to hand it
	// to the runtime host-side.
	token string
	// host is the repository's hostname, lowercased and without a port — the
	// exact-match form the runtime's proxy compares a request's Host against
	// before substituting.
	host string
	// egress is the allowlist entry that makes the clone's one destination
	// reachable without the operator duplicating it into network.allow: the
	// repository's host as the URL wrote it, port included. What the policy
	// makes of it — including the runtime's host alias becoming the "host"
	// group — is addNetworkAllow's, the one place every declared destination
	// passes through.
	egress string
	// placeholder is the random string the guest is given in place of the PAT.
	// Random per preparation rather than fixed, so a placeholder lifted out of
	// one topic's VM is not the placeholder of any other.
	placeholder string
	// requireTLS mirrors the repository URL's scheme: substitution toward an
	// https repository demands a verified TLS identity, and an http one — the
	// test fixture's loopback server; production repositories are https — is
	// substituted on plain HTTP. The requirement is the URL's own transport,
	// neither weakened nor invented.
	requireTLS bool
}

// NewCloneSecret shapes a repository URL and its PAT into the secret Create
// registers with the runtime. It fails on what the clone would otherwise fail
// on later, before a VM exists: no repository, no scheme and host to bind
// substitution to, or no credential at all.
func NewCloneSecret(repoURL, token string) (*CloneSecret, error) {
	if repoURL == "" {
		return nil, errors.New("source: no repository to clone")
	}
	repo, err := url.Parse(repoURL)
	if err != nil {
		return nil, fmt.Errorf("source: %s is not a URL: %w", repoURL, err)
	}
	if repo.Scheme == "" || repo.Host == "" {
		return nil, fmt.Errorf("source: %s names no scheme and host to clone from", repoURL)
	}
	// A credential embedded in the URL defeats the whole mechanism: the URL
	// goes onto the guest git's command line and into the clone's .git/config
	// verbatim, so whatever userinfo carries would rest inside the VM — the
	// at-rest leak wire substitution exists to kill. The PAT arrives through
	// the token parameter and nothing else.
	if repo.User != nil {
		// The error names the URL with the userinfo dropped whole, not
		// url.Redacted: that keeps the username, and https://TOKEN@host is a
		// username that is the credential.
		bare := *repo
		bare.User = nil
		return nil, fmt.Errorf("source: %s carries credentials in the URL — the repository credential travels separately", bare.String())
	}
	if token == "" {
		return nil, errors.New("source: no credential to clone with")
	}

	// 128 random bits: unguessable, and unique per preparation with nothing to
	// coordinate.
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("generating the clone placeholder: %w", err)
	}

	return &CloneSecret{
		token:       token,
		host:        strings.ToLower(repo.Hostname()),
		egress:      strings.ToLower(repo.Host),
		placeholder: "distributed-clone-" + hex.EncodeToString(raw),
		requireTLS:  repo.Scheme == "https",
	}, nil
}

// Placeholder is the string the guest's git hands the repository host in place
// of the PAT — the one part of the secret a preparation carries into the VM.
func (s *CloneSecret) Placeholder() string { return s.placeholder }

// String keeps the PAT out of anything that formats the secret: a %v or %+v in
// a future log line or error would otherwise print every field — unexported
// fields slow nobody's fmt down, reflection reads them anyway — and a
// credential in a log outlives every other copy of it. Value receiver, so the
// redaction holds for a dereferenced secret too, which a pointer receiver's
// method set would not cover.
func (s CloneSecret) String() string {
	return fmt.Sprintf("CloneSecret{host: %s, token: REDACTED}", s.host)
}

// GoString covers %#v with the same redaction as String.
func (s CloneSecret) GoString() string { return s.String() }
