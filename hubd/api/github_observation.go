package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
)

type githubOperation uint8

const (
	githubOther githubOperation = iota
	githubCatalog
	githubMetadata
	githubRevisions
	githubCredential
	githubSSH
	githubOAuth
	githubOperationCount
)

func (o githubOperation) String() string {
	return [...]string{"other", "catalog", "repository_metadata", "revisions_snapshots", "credential_validation", "public_ssh_keys", "oauth"}[o]
}

// Operation labels depend only on known method/path shapes, never repository,
// login, query, or response values. API and OAuth paths use their own configured
// origins and deployment prefixes; redirected requests to other origins are other.
func githubRequestOperation(r *http.Request, apiBase, webBase string) githubOperation {
	if r.Method == http.MethodPost {
		switch githubObservationPath(r, webBase) {
		case "/login/device/code", "/login/oauth/access_token":
			return githubOAuth
		}
	}
	path := githubObservationPath(r, apiBase)
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if r.Method == http.MethodGet {
		switch path {
		case "/user/repos":
			return githubCatalog
		case "/user":
			return githubCredential
		}
		if len(parts) == 3 && parts[0] == "users" && (parts[2] == "keys" || parts[2] == "ssh_signing_keys") {
			return githubSSH
		}
		if len(parts) >= 3 && parts[0] == "repos" || len(parts) >= 2 && parts[0] == "repositories" {
			root := 3
			if parts[0] == "repositories" {
				root = 2
			}
			if len(parts) == root {
				return githubMetadata
			}
			switch parts[root] {
			case "branches", "tags", "commits", "git":
				return githubRevisions
			}
		}
	}
	return githubOther
}

func githubObservationPath(r *http.Request, base string) string {
	u, err := url.Parse(base)
	// Caller validation: only the configured origin and deployment prefix can
	// select a known operation. Invalid configuration or foreign redirects cannot.
	if err != nil || u.Scheme != r.URL.Scheme || !strings.EqualFold(u.Host, r.URL.Host) {
		return ""
	}
	prefix := strings.TrimRight(u.Path, "/") + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		return ""
	}
	return "/" + strings.TrimPrefix(r.URL.Path, prefix)
}

type githubPrincipal struct {
	connection int64
	revision   int64
	project    int64
}

// Scope digests and bindings are private authority, not diagnostic attributes.
func githubScopePrincipal(scope credentialScope) githubPrincipal {
	switch scope.kind {
	case "account":
		return githubPrincipal{connection: scope.id, revision: scope.revision}
	case "project":
		return githubPrincipal{project: scope.id}
	default:
		return githubPrincipal{}
	}
}

type githubPrincipalKey struct{}

func githubProjectContext(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, githubPrincipalKey{}, githubPrincipal{project: id})
}

type githubObservationTransport struct {
	api       *API
	next      http.RoundTripper
	attempts  atomic.Uint64
	principal githubPrincipal
}

func (t *githubObservationTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	apiBase, webBase := t.api.GithubAPI, t.api.GithubWeb
	if apiBase == "" {
		apiBase = GithubAPI
	}
	if webBase == "" {
		webBase = GithubWeb
	}
	op := githubRequestOperation(r, apiBase, webBase)
	t.attempts.Add(1)
	total := t.api.githubRequests[op].Add(1)
	response, err := t.next.RoundTrip(r)
	principal := t.principal
	// Scoped credentials determine attribution. Record-only validation can supply
	// a known project ID without creating or matching a retained credential scope.
	if principal.connection == 0 && principal.project == 0 {
		principal, _ = r.Context().Value(githubPrincipalKey{}).(githubPrincipal)
	}
	kind := "anonymous"
	if r.Header.Get("Authorization") != "" {
		kind = "supplied_credential"
	}
	if principal.connection != 0 {
		kind = "connection"
	} else if principal.project != 0 {
		kind = "project"
	}
	// Only the configured instance host is attributed, never a request URL.
	instance, _ := url.Parse(t.api.GithubWeb)
	host := "github.com"
	if instance != nil && instance.Host != "" {
		host = instance.Host
	}
	attrs := []slog.Attr{
		slog.String("operation", op.String()), slog.Uint64("requests_total", total),
		slog.String("principal", kind), slog.String("instance", host),
		slog.Int64("connection_id", principal.connection), slog.Int64("revision", principal.revision),
		slog.Int64("project_id", principal.project), slog.Bool("failed", err != nil),
	}
	// Transport failures may have no response. Error text can contain credentials
	// and URLs, so only the failure fact is recorded.
	if response != nil {
		attrs = append(attrs, slog.Int("status", response.StatusCode))
		resource := response.Header.Get("X-Ratelimit-Resource")
		switch resource {
		case "", "core":
		default:
			resource = "unknown"
		}
		attrs = append(attrs, slog.String("resource", resource), slog.Bool("resource_present", response.Header.Values("X-Ratelimit-Resource") != nil))
		for _, field := range []struct{ header, name string }{{"X-Ratelimit-Remaining", "remaining"}, {"X-Ratelimit-Reset", "reset"}} {
			raw := response.Header.Get(field.header)
			value, parseErr := strconv.ParseInt(raw, 10, 64)
			attrs = append(attrs, slog.Bool(field.name+"_present", response.Header.Values(field.header) != nil), slog.Bool(field.name+"_valid", parseErr == nil))
			if parseErr == nil {
				attrs = append(attrs, slog.Int64(field.name, value))
			}
		}
	}
	t.api.log().LogAttrs(r.Context(), slog.LevelDebug, "GitHub HTTP exchange", attrs...)
	if err != nil {
		return response, fmt.Errorf("GitHub HTTP exchange: %w", err)
	}
	return response, nil
}

func (a *API) githubAcquisitionComplete(ctx context.Context, acquisition string) {
	attrs := make([]slog.Attr, 0, githubOperationCount)
	for op := githubOther; op < githubOperationCount; op++ {
		attrs = append(attrs, slog.Uint64(op.String(), a.githubRequests[op].Load()))
	}
	a.log().LogAttrs(ctx, slog.LevelInfo, "GitHub acquisition completed", slog.String("acquisition", acquisition), slog.Attr{Key: "requests_total", Value: slog.GroupValue(attrs...)})
}

func (g github) observeAcquisition(ctx context.Context, acquisition string) func() {
	// Standalone clients used outside API fixtures have no process counters.
	if g.observer == nil {
		return func() {}
	}
	before := g.observer.attempts.Load()
	return func() {
		// Locally rejected requests made no HTTP attempt.
		if g.observer.attempts.Load() != before {
			g.observer.api.githubAcquisitionComplete(ctx, acquisition)
		}
	}
}
