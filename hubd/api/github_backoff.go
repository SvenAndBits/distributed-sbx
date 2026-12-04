package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// Re-read local credential authority before sending and after receiving. A late
// old-revision response cannot recreate discarded state or publish old results.
func (g github) currentScope(ctx context.Context) error {
	if g.backoff == nil {
		return nil
	}
	a := g.backoff
	instance, err := a.githubInstance()
	if err != nil {
		return err
	}
	current := false
	switch g.scope.kind {
	case "anonymous":
		current = true
	case "account":
		links, err := a.Store.GithubLinks(ctx)
		if err != nil {
			return fmt.Errorf("read GitHub credential scope: %w", err)
		}
		for _, link := range links {
			if link.ID == g.scope.id && link.Revision == g.scope.revision && link.Present {
				current = true
			}
		}
	case "project":
		project, err := a.Store.Project(ctx, g.scope.id)
		if err != nil {
			return fmt.Errorf("read GitHub project binding: %w", err)
		}
		token, present, err := a.Store.ProjectCredentialToken(ctx, g.scope.id)
		if err != nil {
			return fmt.Errorf("read GitHub project credential scope: %w", err)
		}
		current = present && githubProjectScope(project, token) == g.scope
	}
	current = current && instance == g.scope.instance
	// A late old response can remove only its own invalidated scope, never
	// the replacement's pause. Normal acquisition prunes obsolete scopes.
	if !current {
		a.catalogMu.Lock()
		delete(a.githubPauses, g.scope)
		a.catalogMu.Unlock()
		return errors.New("GitHub credential changed during acquisition")
	}
	return nil
}

func (a *API) githubProjectCredential(ctx context.Context, projectID int64) (string, bool, error) {
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	// Read authority under the pause lock: a caller's earlier project/token
	// snapshot cannot erase a replacement scope that another request recorded.
	project, err := a.Store.Project(ctx, projectID)
	if err != nil {
		return "", false, fmt.Errorf("read GitHub project scope binding: %w", err)
	}
	token, present, err := a.Store.ProjectCredentialToken(ctx, projectID)
	if err != nil {
		return "", false, fmt.Errorf("read GitHub project scope credential: %w", err)
	}
	current := githubProjectScope(project, token)
	for scope := range a.githubPauses {
		// Removed/replaced PATs must not retain unreachable token-digest keys.
		if scope.kind == "project" && scope.id == projectID && (!present || scope != current) {
			delete(a.githubPauses, scope)
		}
	}
	return token, present, nil
}

func (a *API) syncGithubAccountScopes(ctx context.Context) error {
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	// Snapshot reads outside this lock can predate a credential replacement and
	// its new pause. Only the current store state can authorize scope cleanup.
	instance, err := a.githubInstance()
	if err != nil {
		return err
	}
	links, err := a.Store.GithubLinks(ctx)
	if err != nil {
		return fmt.Errorf("read GitHub account scopes: %w", err)
	}
	current := make(map[credentialScope]bool, len(links))
	for _, link := range links {
		if link.Present {
			current[githubAccountScope(catalogConnection{Instance: instance, ID: link.ID, Revision: link.Revision})] = true
		}
	}
	for scope := range a.githubPauses {
		// Current stored accounts are the only authority for retained account pauses.
		if scope.kind == "account" && !current[scope] {
			delete(a.githubPauses, scope)
		}
	}
	return nil
}

// credentialScope is private bookkeeping, never a diagnostic value. Project
// tokens have no connection revision: the exact binding and token identify them.
type credentialScope struct {
	kind         string
	instance     string
	id, revision int64
	binding      repositorySourceIdentity
	tokenDigest  [sha256.Size]byte
}

func githubAccountScope(key catalogConnection) credentialScope {
	return credentialScope{kind: "account", instance: key.Instance, id: key.ID, revision: key.Revision}
}

func githubProjectScope(project store.Project, token string) credentialScope {
	return credentialScope{kind: "project", instance: project.Instance, id: project.ProjectID, binding: sourceIdentity(project), tokenDigest: sha256.Sum256([]byte(token))}
}

type githubPauseState struct {
	core, shared           time.Time
	coreKnown, sharedKnown bool
	secondaryFailures      int
	kind                   string
	sharedResource         string
}

// GithubPause separates the hub's effective retry schedule from whether GitHub
// supplied a usable deadline. Fallback pacing must not be presented as a reset.
type GithubPause struct {
	Resource      string    `json:"resource"`
	Kind          string    `json:"kind"`
	RetryAt       time.Time `json:"retryAt"`
	DeadlineKnown bool      `json:"deadlineKnown"`
}

func githubPauseFact(limit *githubRateLimit) *GithubPause {
	resource := limit.Resource
	switch {
	case limit.Kind == "secondary":
		resource = "shared"
	case limit.Kind == "unknown" || resource != githubCore:
		resource = "unknown"
	}
	return &GithubPause{Resource: resource, Kind: limit.Kind, RetryAt: limit.Reset, DeadlineKnown: limit.DeadlineKnown}
}

func (a *API) githubPauseFacts(scope credentialScope) []GithubPause {
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	s := a.githubPauses[scope]
	pauses := []GithubPause{}
	for _, limit := range []githubRateLimit{
		{Resource: githubCore, Kind: "primary", Reset: s.core, DeadlineKnown: s.coreKnown},
		{Resource: s.sharedResource, Kind: s.kind, Reset: s.shared, DeadlineKnown: s.sharedKnown},
	} {
		// Status reads expose only active pauses, without making an upstream read.
		if a.now().Before(limit.Reset) {
			pauses = append(pauses, *githubPauseFact(&limit))
		}
	}
	return pauses
}

const (
	githubCore             = "core"
	githubSecondaryInitial = time.Minute
	githubSecondaryMaximum = 15 * time.Minute
	// githubRetryDefault is the pause after a primary limit that names no
	// reset time.
	githubRetryDefault = time.Minute
)

func (a *API) githubScoped(scope credentialScope) github {
	g := a.gitHub()
	g.backoff = a
	g.scope = scope
	g.observer.principal = githubScopePrincipal(scope)
	return g
}

func (a *API) githubPaused(scope credentialScope) bool {
	return a.githubPause(scope) != nil
}

func (a *API) githubPause(scope credentialScope) *githubRateLimit {
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	s := a.githubPauses[scope]
	until := s.core
	known := s.coreKnown
	resource := githubCore
	kind := "primary"
	if s.shared.After(until) {
		until, kind = s.shared, s.kind
		known = s.sharedKnown
		resource = s.sharedResource
	}
	if !a.now().Before(until) {
		return nil
	}
	return &githubRateLimit{Resource: resource, Kind: kind, Reset: until, DeadlineKnown: known}
}

// githubThrottle distinguishes a known exhausted primary budget from shared
// throttling. Unknown 429s remain unknown, rather than claiming primary exhaustion.
func githubThrottle(header http.Header, status int, body []byte, resource string) *githubRateLimit {
	message := ""
	if status == http.StatusForbidden || status == http.StatusTooManyRequests {
		var response struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &response) == nil {
			message += " " + strings.ToLower(response.Message)
		}
	}
	secondary := strings.Contains(message, "secondary rate limit") || strings.Contains(message, "abuse detection") || (status == http.StatusForbidden || status == http.StatusTooManyRequests) && header.Get("Retry-After") != "" && header.Get("X-Ratelimit-Remaining") != "0"
	primary := header.Get("X-Ratelimit-Remaining") == "0" && !secondary
	// Caller validation: a permission refusal alone is not rate-limit evidence.
	if !primary && !secondary && status != http.StatusTooManyRequests && (status != http.StatusForbidden || !strings.Contains(message, "rate limit")) {
		return nil
	}
	limit := &githubRateLimit{Kind: "unknown", Resource: resource}
	if observed := header.Get("X-Ratelimit-Resource"); observed != "" {
		limit.Resource = observed
	}
	if primary {
		limit.Kind = "primary"
	}
	if secondary {
		limit.Kind = "secondary"
	}
	if seconds, err := strconv.ParseInt(header.Get("Retry-After"), 10, 32); err == nil && seconds > 0 {
		limit.RetryAfter = time.Duration(seconds) * time.Second
	} else if until, err := http.ParseTime(header.Get("Retry-After")); err == nil {
		limit.Reset = until
	}
	// An unrelated primary reset must not become a secondary retry deadline.
	if limit.Kind == "primary" && limit.RetryAfter == 0 && limit.Reset.IsZero() {
		if reset, err := strconv.ParseInt(header.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
			limit.Reset = time.Unix(reset, 0)
		}
	}
	return limit
}

func (a *API) observeGithub(scope credentialScope, resource string, header http.Header, status int, body []byte) *githubRateLimit {
	limit := githubThrottle(header, status, body, resource)
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	if a.githubPauses == nil {
		a.githubPauses = map[credentialScope]githubPauseState{}
	}
	s := a.githubPauses[scope]
	if limit == nil {
		// A successful request establishes secondary recovery.
		if status >= 200 && status < 300 {
			s.secondaryFailures = 0
			now := a.now()
			if !now.Before(s.core) && !now.Before(s.shared) {
				delete(a.githubPauses, scope)
			} else {
				a.githubPauses[scope] = s
			}
		}
		return nil
	}
	now := a.now()
	known := limit.RetryAfter > 0 || limit.Reset.After(now)
	until := now.Add(limit.RetryAfter)
	if limit.Reset.After(now) && limit.RetryAfter == 0 {
		until = now.Add(limit.Reset.Sub(now))
	}
	if !until.After(now) {
		delay := githubRetryDefault
		if limit.Kind != "primary" {
			delay = githubSecondaryInitial
			for i := 0; i < s.secondaryFailures && delay < githubSecondaryMaximum; i++ {
				delay = min(2*delay, githubSecondaryMaximum)
			}
			if delay < githubSecondaryMaximum {
				s.secondaryFailures++
			}
		}
		until = now.Add(delay)
	}
	deadline := &s.shared
	deadlineKnown := &s.sharedKnown
	if limit.Kind == "primary" && limit.Resource == githubCore {
		deadline = &s.core
		deadlineKnown = &s.coreKnown
	}
	// A concurrent or late response can extend, never shorten, this exact scope.
	if until.After(*deadline) {
		*deadline = until
		*deadlineKnown = known
		if deadline == &s.shared {
			s.kind = limit.Kind
			s.sharedResource = limit.Resource
		}
		principal := githubScopePrincipal(scope)
		observedResource := limit.Resource
		// Provider header values cannot introduce unbounded diagnostic labels.
		if observedResource != githubCore {
			observedResource = "unknown"
		}
		a.log().Info("GitHub acquisition pause extended", "connection_id", principal.connection,
			"revision", principal.revision, "project_id", principal.project,
			"resource", observedResource, "kind", limit.Kind, "retry_at", until)
	} else if until.Equal(*deadline) && known {
		*deadlineKnown = true
	}
	a.githubPauses[scope] = s
	// Known-credential failures report the effective retry deadline, including
	// fallback pacing and a longer pause already recorded by another response.
	limit.Reset = *deadline
	limit.DeadlineKnown = *deadlineKnown
	if deadline == &s.shared {
		limit.Kind, limit.Resource = s.kind, s.sharedResource
	}
	return limit
}
