package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// Validating a per-repository token on save: given the token and the repository
// it is for, work out what it can do without ever performing the writes that
// would prove it. The token authenticates a GET, and its capability is read off
// the headers and the repository object GitHub returns rather than tested by
// pushing or opening a pull request.

// tokenExpiryHeader is where GitHub puts a personal access token's expiry, for
// both classic and fine-grained tokens that have one.
const tokenExpiryHeader = "Github-Authentication-Token-Expiration"

// scopesHeader is the classic-token scope list. GitHub sends it — even empty —
// for a classic token and omits it for a fine-grained one, which is how the two
// are told apart without asking.
const scopesHeader = "X-Oauth-Scopes"

// Capability is what a per-repository token can do against its repository, as
// worked out by validating it on save.
type Capability struct {
	// Login is who the token belongs to, which is also proof it authenticates.
	Login string
	// Kind is which sort of token GitHub reported this as — classic (it sent a
	// scope header) or fine-grained (it did not). A string rather than a bool
	// because the only thing that reads it is the store column of the same
	// name, which is a string: one representation of the fact, copied across,
	// with nothing to translate at the call site.
	Kind  string
	Read  bool
	Write bool
	// PR is whether the token can open a pull request on the repository.
	PR bool
	// Expiry is when GitHub says the token stops working, or empty when it did
	// not say — a classic token with no expiry, or a GitHub that exposed none.
	Expiry string
	// Valid is whether GitHub accepted the token at all.
	Valid bool
}

// probeCredential asks GitHub what a token is and what it can do against repo,
// which is "owner/name".
//
// A token GitHub rejects outright comes back as an invalid Capability rather
// than an error: that is an answer to show the operator, not a failure to
// report. A GitHub that could not be reached, or that answered in a way that is
// nobody's token to fix, is the error.
func (g github) probeCredential(ctx context.Context, token, repo string) (Capability, error) {
	body, header, status, err := g.getRaw(ctx, token, "/user")
	if err != nil {
		return Capability{}, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		// GitHub knows this token and will not have it: a verdict to keep.
		return Capability{Valid: false}, nil
	default:
		return Capability{}, fmt.Errorf(
			"%w: GitHub returned HTTP %d asking who a token belongs to", errGithubRefused, status,
		)
	}

	var user struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(body, &user); err != nil {
		return Capability{}, fmt.Errorf("decode GitHub response: %w", err)
	}

	result := Capability{Login: user.Login, Valid: true, Expiry: header.Get(tokenExpiryHeader)}

	if _, classic := header[scopesHeader]; classic {
		result.Kind = store.ProjectTokenClassic
		scopes := parseScopes(header.Get(scopesHeader))
		// The `repo` scope is full control of private repositories, which
		// includes their contents and their pull requests; `public_repo` is the
		// same for public ones and is read-and-write there, but this hub keeps
		// private repositories in mind, so it counts only as read.
		full := scopes["repo"]
		result.Read = full || scopes["public_repo"]
		result.Write = full
		result.PR = full

		return result, nil
	}

	// Fine-grained: what the token can do is per-repository, read off the
	// repository object's own permissions.
	result.Kind = store.ProjectTokenFineGrained

	repoBody, _, repoStatus, err := g.getRaw(ctx, token, "/repos/"+repo)
	if err != nil {
		return Capability{}, err
	}
	switch repoStatus {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusForbidden:
		// A valid token that has no grant for this repository: it can do nothing
		// here, which is a capability of none rather than an invalid token.
		return result, nil
	default:
		return Capability{}, fmt.Errorf(
			"%w: GitHub returned HTTP %d about %s", errGithubRefused, repoStatus, repo,
		)
	}

	var repository struct {
		Permissions struct {
			Pull bool `json:"pull"`
			Push bool `json:"push"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(repoBody, &repository); err != nil {
		return Capability{}, fmt.Errorf("decode GitHub response: %w", err)
	}

	result.Read = repository.Permissions.Pull
	result.Write = repository.Permissions.Push
	// Opening a pull request from a branch on this repository takes contents:write
	// (which `push` reflects) alongside pull_requests:write. The repository object
	// exposes `push` but not `pull_requests`, and no read-only endpoint reflects a
	// granted pull_requests scope — the only thing that would prove it is opening a
	// pull request, which is the destructive write this deliberately does not do. So
	// `push` is the honest non-destructive signal for pr; a later slice refines it
	// if it proves too coarse.
	result.PR = repository.Permissions.Push

	return result, nil
}

// parseScopes turns GitHub's comma-separated scope header into a set.
func parseScopes(header string) map[string]bool {
	scopes := map[string]bool{}
	for _, scope := range strings.Split(header, ",") {
		if trimmed := strings.TrimSpace(scope); trimmed != "" {
			scopes[trimmed] = true
		}
	}

	return scopes
}

// last4 is the last four characters of a token, which is what the operator is
// shown to tell one stored token from another. A token too short to have four
// is shown whole — no real GitHub token is, and the alternative is a status
// that cannot describe what it stored.
func last4(token string) string {
	if len(token) <= 4 {
		return token
	}

	return token[len(token)-4:]
}
