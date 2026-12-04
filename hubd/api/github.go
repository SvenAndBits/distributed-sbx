package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The hub's half of "a project is a GitHub repository".
//
// There are two ways an account gets linked, and past the moment of linking
// there is no difference between them: both end in a token this file presents
// to GitHub as a bearer, and everything below `login` is written once.
//
// The first is a personal access token the operator pastes. The second is the
// OAuth device flow, which is here because the objection to an OAuth app — that
// it wants a callback the internet can reach back into — is an objection to the
// authorization code flow. The device flow redirects nowhere: the operator reads
// a code off this screen, types it into github.com from whatever machine is
// convenient, and the hub finds out by asking. Every request still goes outward,
// which is the only direction this hub has.
//
// GitHub's registration form does insist on an authorization callback URL, but
// that is the form's requirement rather than the flow's: nothing here sends a
// redirect URI, and GitHub never calls it. It can be any address the operator
// owns.
//
// A hub with no client id configured does not offer the second way at all, which
// is what a GitHub Enterprise hub gets, and what any hub gets until its operator
// registers an app — see GithubClientID.
//
// Both base URLs are fields rather than constants, which is what makes all of
// this testable against an httptest server — and what lets a hub point at
// GitHub Enterprise.

// GithubAPI is where GitHub's REST API lives, unless something says otherwise.
const GithubAPI = "https://api.github.com"

// GithubWeb is where the OAuth endpoints live, which is not where the REST API
// does. GitHub Enterprise splits them the same way, which is why this is
// configured separately rather than derived from the other.
const GithubWeb = "https://github.com"

// GithubClientID is the OAuth app a hub authorizes as unless it is told
// otherwise, and it is empty: the app is the operator's, named by
// `--github-client-id`, and a hub that has not been given one offers pasting a
// token instead.
//
// Empty rather than an app registered by this project, which is the choice worth
// writing down. A client id could ship in the binary — the device flow has no
// secret, so there is nothing here that could not be public — and it would save
// every operator a registration. What it would also do is make one app, owned by
// one account, the thing every hub in the world depends on: its name is what
// appears on the consent screen, its owner is who each organisation is asked to
// approve, and its suspension would take linking away from everybody at once.
//
// A hub that one person runs for themselves does not need that. Registering an
// app is a few minutes, it is done once per installation, and what it buys is
// that the authorization is between the operator and their own GitHub with
// nothing in the middle. This constant is the seam for changing that decision if
// it ever stops being the right one — a default here needs no other code.
const GithubClientID = ""

// githubScope is what the device flow asks for.
//
// `repo` and nothing else. It is what listing private repositories takes, and
// `/user/repos?affiliation=organization_member` returns an organisation's under
// it — `read:org` is for listing organisations and teams, which this hub never
// does.
const githubScope = "repo"

// githubTimeout is how long GitHub gets to answer before the operator is told
// it did not.
const githubTimeout = 10 * time.Second

// perPage is GitHub's maximum REST page size.
const perPage = 100

// githubMaxBytes bounds what is read from GitHub. A hundred repositories of
// metadata is far below this; anything above it is not an answer to this
// question.
const githubMaxBytes = 8 << 20

// Repository is GitHub metadata used by provider reads, not the public catalog DTO.
type Repository struct {
	// ID is GitHub's own number for the repository, which a transfer or a
	// rename does not change: it is how the hub knows a moved project.
	ID int64 `json:"id"`
	// FullName is "owner/name", which is the name a project has.
	FullName    string `json:"fullName"`
	Description string `json:"description"`
	// PushedAt is when anything was last pushed, which is what the hub shows
	// beside a repository nobody has starred.
	PushedAt      string                     `json:"pushedAt"`
	Private       bool                       `json:"private"`
	DefaultBranch string                     `json:"defaultBranch"`
	Source        *protocol.RepositorySource `json:"source,omitempty"`
	WebURL        string                     `json:"webUrl,omitempty"`
	metadata      *githubMetadataProof
}

// errGithubRefused is GitHub understanding the request and saying no, as
// opposed to not answering at all. It is the difference between a token to fix
// and a GitHub to wait for, which is the only distinction a caller can act on.
var errGithubRefused = errors.New("github refused")

type githubRateLimit struct {
	DeadlineKnown bool
	RetryAfter    time.Duration
	Reset         time.Time
	Kind          string
	Resource      string
}

func (e *githubRateLimit) Error() string {
	message := "GitHub connection reached its rate limit"
	if e.Resource != "" {
		message += " (" + e.Resource + ")"
	}
	if e.Kind != "" {
		message += "; " + e.Kind
	}
	if !e.Reset.IsZero() {
		message += "; retry at " + e.Reset.UTC().Format(time.RFC3339)
	} else if e.RetryAfter > 0 {
		message += "; retry after " + e.RetryAfter.String()
	}
	return message
}

// github talks to one GitHub, which is usually the real one.
type github struct {
	// api is the REST base URL. Empty means GithubAPI.
	api string
	// web is where the OAuth endpoints are. Empty means GithubWeb.
	web      string
	client   *http.Client
	observer *githubObservationTransport
	backoff  *API
	scope    credentialScope
}

// request retains same-origin GitHub rename redirects, never credential-bearing
// redirects to another service. Cookies cannot supply unrelated ambient identity.
func (g github) request(request *http.Request) (*http.Response, error) {
	if err := g.currentScope(request.Context()); err != nil {
		return nil, err
	}
	// Caller pacing: only explicitly scoped API clients use retained pauses.
	if g.backoff != nil {
		if pause := g.backoff.githubPause(g.scope); pause != nil {
			return nil, pause
		}
	}
	client := *g.client
	client.Jar = nil
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		first := via[0].URL
		if next.URL.User != nil || next.URL.Scheme != first.Scheme || !strings.EqualFold(next.URL.Host, first.Host) {
			return http.ErrUseLastResponse
		}
		base, err := url.Parse(g.base())
		if err != nil {
			return errors.New("invalid configured GitHub API URL")
		}
		// A same-host redirect cannot select another deployment's API path.
		if !strings.HasPrefix(next.URL.Path, strings.TrimRight(base.Path, "/")+"/") {
			return http.ErrUseLastResponse
		}
		if len(via) >= 10 {
			return errors.New("GitHub returned too many redirects")
		}
		return nil
	}
	response, err := client.Do(request)
	if err != nil {
		return response, fmt.Errorf("send GitHub request: %w", err)
	}
	return response, nil
}

func (g github) base() string {
	if g.api == "" {
		return GithubAPI
	}

	return g.api
}

func (g github) webBase() string {
	if g.web == "" {
		return GithubWeb
	}

	return g.web
}

func (g github) projectDescriptor(namespace string, id int64) (projectidentity.Descriptor, error) {
	instance, err := projectidentity.CanonicalInstance(g.webBase())
	if err != nil {
		return projectidentity.Descriptor{}, fmt.Errorf("read GitHub instance identity: %w", err)
	}
	d := projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: instance, Namespace: namespace, UpstreamID: &id}
	if err := d.Validate(); err != nil {
		return d, fmt.Errorf("validate GitHub project identity: %w", err)
	}
	return d, nil
}

// login is who a token belongs to. This is also what validates it: a token the
// hub cannot name an account for is a token it will not store.
func (g github) login(ctx context.Context, token string) (string, error) {
	var user struct {
		Login string `json:"login"`
	}
	if err := g.get(ctx, token, "/user", &user); err != nil {
		return "", err
	}

	if user.Login == "" {
		return "", fmt.Errorf("%w: GitHub did not say who that token belongs to", errGithubRefused)
	}

	return user.Login, nil
}

// repositories is every repository the account can push to, most recently
// pushed first.
//
// The affiliation is what makes this the list the operator expects:
// repositories they own, ones they collaborate on, and ones their organisations
// have.
func (g github) repositories(ctx context.Context, token string) ([]Repository, error) {
	defer g.observeAcquisition(ctx, "catalog")()
	repositories := make([]Repository, 0)
	for page := 1; ; page++ {
		path := fmt.Sprintf(
			"/user/repos?sort=pushed&direction=desc&per_page=%d&page=%d"+
				"&affiliation=owner,collaborator,organization_member", perPage, page,
		)
		var raw []struct {
			ID          int64  `json:"id"`
			FullName    string `json:"full_name"`
			Description string `json:"description"`
			// A repository nobody has ever pushed to has no time; it sorts last,
			// which is where an empty one belongs anyway.
			PushedAt      string `json:"pushed_at"`
			Private       bool   `json:"private"`
			DefaultBranch string `json:"default_branch"`
			SSHURL        string `json:"ssh_url"`
			CloneURL      string `json:"clone_url"`
			WebURL        string `json:"html_url"`
		}
		if err := g.get(ctx, token, path, &raw); err != nil {
			return nil, err
		}

		for _, repo := range raw {
			// Source integrity: project identity is required for rename detection.
			if repo.FullName == "" || repo.ID == 0 {
				return nil, errors.New("GitHub sent a repository with no name or no id")
			}
			// Upstream validation: catalog activity is an RFC3339 timestamp or null.
			if repo.PushedAt != "" {
				if _, err := time.Parse(time.RFC3339Nano, repo.PushedAt); err != nil {
					return nil, errors.New("GitHub returned invalid repository activity time")
				}
			}
			source := repositorySourceURLs(repo.SSHURL, repo.CloneURL)
			if source != nil {
				project, err := g.projectDescriptor(repo.FullName, repo.ID)
				if err != nil {
					return nil, err
				}
				if err := source.ValidateProject(project); err != nil {
					return nil, fmt.Errorf("GitHub returned invalid repository source: %w", err)
				}
			}
			repositories = append(repositories, Repository{
				ID:            repo.ID,
				FullName:      repo.FullName,
				Description:   repo.Description,
				PushedAt:      repo.PushedAt,
				Private:       repo.Private,
				DefaultBranch: repo.DefaultBranch,
				Source:        source,
				WebURL:        repo.WebURL,
			})
		}
		if len(raw) < perPage {
			break
		}
	}

	return repositories, nil
}

// repository is one repository by name, and whether GitHub has it.
//
// A repository that was transferred or renamed is still answered by its old
// name: GitHub redirects the request to the repository by id, the client
// follows it, and the answer carries the name it has now. That is how the hub
// finds where a project it holds went.
func (g github) repository(ctx context.Context, token, name string) (Repository, bool, error) {
	return g.lookup(ctx, token, "/repos/"+name)
}

// repositoryByID is one repository by GitHub's id, whatever it is called now,
// and whether GitHub has it.
func (g github) repositoryByID(ctx context.Context, token string, id int64) (Repository, bool, error) {
	return g.lookup(ctx, token, "/repositories/"+strconv.FormatInt(id, 10))
}

// errGithubUnanswering is a lookup that failed for a reason every other
// lookup would share — GitHub unreachable, the token refused, the rate limit
// spent — as opposed to one about this repository alone.
var errGithubUnanswering = errors.New("GitHub is not answering lookups")

func (g github) lookup(ctx context.Context, token, path string) (Repository, bool, error) {
	defer g.observeAcquisition(ctx, "repository_metadata")()
	body, _, status, err := g.getRaw(ctx, token, path)
	if err != nil {
		return Repository{}, false, fmt.Errorf("%w: %w", errGithubUnanswering, err)
	}
	switch {
	case status == http.StatusOK:
	case status == http.StatusNotFound:
		return Repository{}, false, nil
	case status == http.StatusUnauthorized:
		return Repository{}, false, fmt.Errorf("%w: %w: GitHub returned HTTP %d about %s", errGithubUnanswering, errGithubRefused, status, path)
	case status >= http.StatusInternalServerError:
		return Repository{}, false, fmt.Errorf("%w: GitHub returned HTTP %d about %s", errGithubUnanswering, status, path)
	default:
		// A refusal about this repository alone: an organisation that wants
		// SAML sign-in, a repository blocked for legal reasons.
		return Repository{}, false, fmt.Errorf("%w: GitHub returned HTTP %d about %s", errGithubRefused, status, path)
	}

	var raw struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
		SSHURL   string `json:"ssh_url"`
		CloneURL string `json:"clone_url"`
		WebURL   string `json:"html_url"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Repository{}, false, fmt.Errorf("decode GitHub response: %w", err)
	}
	if raw.ID == 0 || raw.FullName == "" {
		return Repository{}, false, fmt.Errorf("GitHub described %s with no name or no id", path)
	}

	source := repositorySourceURLs(raw.SSHURL, raw.CloneURL)
	if source != nil {
		project, err := g.projectDescriptor(raw.FullName, raw.ID)
		if err != nil {
			return Repository{}, false, err
		}
		if err := source.ValidateProject(project); err != nil {
			return Repository{}, false, fmt.Errorf("GitHub returned invalid repository source: %w", err)
		}
	}
	return Repository{ID: raw.ID, FullName: raw.FullName, Source: source, WebURL: raw.WebURL}, true, nil
}

func repositorySourceURLs(sshURL, cloneURL string) *protocol.RepositorySource {
	if sshURL == "" && cloneURL == "" {
		return nil
	}
	return &protocol.RepositorySource{SSHCloneURL: sshURL, HTTPSCloneURL: cloneURL}
}

// getRaw fetches path and returns the body, the response headers and the
// status, for a caller that reads a header alongside the body — a token's
// scopes, its expiry — and that decides for itself what a non-2xx status means.
//
// Unlike get, it does not turn a refusal into an error: validating a token is
// exactly the case where "GitHub said no" is an answer to keep rather than a
// failure to report.
func (g github) getRaw(ctx context.Context, token, path string) ([]byte, http.Header, int, error) {
	ctx, cancel := context.WithTimeout(ctx, githubTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base()+path, nil)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("could not ask GitHub: %w", err)
	}

	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("User-Agent", "distributed-hub")

	answer, err := g.request(request)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("could not reach GitHub: %w", err)
	}
	defer func() { _ = answer.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(answer.Body, githubMaxBytes))
	if err != nil {
		return nil, nil, 0, fmt.Errorf("read GitHub response: %w", err)
	}

	if err := g.currentScope(ctx); err != nil {
		return nil, nil, 0, err
	}
	if err := g.observe(answer.Header, answer.StatusCode, body, githubCore); err != nil {
		return nil, answer.Header, answer.StatusCode, err
	}
	return body, answer.Header, answer.StatusCode, nil
}

func (g github) observe(header http.Header, status int, body []byte, resource string) error {
	// Newly supplied credentials are interpreted freshly, without matching or
	// retaining any stored credential's pause. OAuth never enters this API path.
	var limit *githubRateLimit
	if g.backoff == nil {
		limit = githubThrottle(header, status, body, resource)
	} else {
		limit = g.backoff.observeGithub(g.scope, resource, header, status, body)
	}
	// Successful final-budget responses still supply valid data.
	if limit != nil && status >= http.StatusBadRequest {
		return limit
	}
	return nil
}

func (g github) get(ctx context.Context, token, path string, into any) error {
	body, _, status, err := g.getRaw(ctx, token, path)
	if err != nil {
		return err
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Errorf("%w: GitHub refused that token", errGithubRefused)
	case status >= http.StatusBadRequest:
		return fmt.Errorf("GitHub returned HTTP %d", status)
	}

	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("decode GitHub response: %w", err)
	}

	return nil
}

/* ------------------------------------------------------------ device flow -- */

// deviceCode is a device flow GitHub has just started.
type deviceCode struct {
	// DeviceCode is the hub's half. It never leaves this process: it is the
	// thing that would let its holder collect the token, and the browser has no
	// use for it.
	DeviceCode string
	// UserCode is the operator's half, which is the whole point of the flow —
	// eight characters they can read off one screen and type into another.
	UserCode string
	// VerificationURI is where they type it.
	VerificationURI string
	// ExpiresIn and Interval are GitHub's, in seconds: how long the code is good
	// for, and how often it may be asked about.
	ExpiresIn int
	Interval  int
}

// The four ways a poll ends other than with a token. They are separate errors
// because the screen says something different for each, and because only one of
// them means "ask again".
var (
	// errDevicePending is nobody having typed the code yet, which is the
	// expected answer to almost every poll.
	errDevicePending = errors.New("waiting for the code to be entered")
	// errDeviceSlowDown is GitHub saying the polling is too eager. It carries
	// its own interval, which the caller adopts.
	errDeviceSlowDown = errors.New("polling too fast")
	// errDeviceExpired is a code nobody used in time.
	errDeviceExpired = errors.New("that code expired")
	// errDeviceDenied is the operator declining on GitHub's screen.
	errDeviceDenied = errors.New("that request was declined")
)

// defaultInterval is how often to poll when GitHub does not say. It says; this
// is for the answer that arrives without it.
const defaultInterval = 5

// defaultExpiry is how long a code is good for when GitHub does not say.
//
// GitHub's own, and it matters more than it looks: a zero would mean a flow
// that is already over by the time the operator reads the code off the screen,
// and every poll would answer `expired` for ever.
const defaultExpiry = 900

// startDevice asks GitHub to begin a device flow.
func (g github) startDevice(ctx context.Context, clientID string) (deviceCode, error) {
	var answer struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
		Error           string `json:"error"`
		Description     string `json:"error_description"`
	}
	if err := g.postForm(ctx, "/login/device/code", url.Values{
		"client_id": {clientID},
		"scope":     {githubScope},
	}, &answer); err != nil {
		return deviceCode{}, err
	}

	if answer.Error != "" {
		return deviceCode{}, fmt.Errorf("%w: %s", errGithubRefused, githubError(answer.Error, answer.Description))
	}

	if answer.DeviceCode == "" || answer.UserCode == "" || answer.VerificationURI == "" {
		return deviceCode{}, errors.New("GitHub started a device flow it did not describe")
	}

	code := deviceCode{
		DeviceCode:      answer.DeviceCode,
		UserCode:        answer.UserCode,
		VerificationURI: answer.VerificationURI,
		ExpiresIn:       answer.ExpiresIn,
		Interval:        answer.Interval,
	}
	if code.Interval <= 0 {
		code.Interval = defaultInterval
	}
	if code.ExpiresIn <= 0 {
		code.ExpiresIn = defaultExpiry
	}

	return code, nil
}

// deviceToken asks whether the operator has finished, and returns the token if
// they have.
//
// The interval it returns is the one to wait before asking again — GitHub's own
// when it sends a new one with `slow_down`, and zero otherwise, meaning "the one
// you already had".
func (g github) deviceToken(ctx context.Context, clientID, device string) (string, int, error) {
	var answer struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
		Interval    int    `json:"interval"`
	}
	if err := g.postForm(ctx, "/login/oauth/access_token", url.Values{
		"client_id":   {clientID},
		"device_code": {device},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
	}, &answer); err != nil {
		return "", 0, err
	}

	// The pending cases arrive as a 200 with an error in the body, which is the
	// device flow's shape rather than an oddity: nothing has gone wrong, the
	// operator is simply still typing.
	switch answer.Error {
	case "":
	case "authorization_pending":
		return "", 0, errDevicePending
	case "slow_down":
		return "", answer.Interval, errDeviceSlowDown
	case "expired_token":
		return "", 0, errDeviceExpired
	case "access_denied":
		return "", 0, errDeviceDenied
	default:
		return "", 0, fmt.Errorf("%w: %s", errGithubRefused, githubError(answer.Error, answer.Description))
	}

	if answer.AccessToken == "" {
		return "", 0, errors.New("GitHub finished the device flow without a token")
	}

	return answer.AccessToken, 0, nil
}

// githubError is GitHub's error, in whichever of the two forms it sent.
func githubError(code, description string) string {
	if description != "" {
		return description
	}

	return code
}

// postForm posts to the web host, which is where the OAuth endpoints are.
//
// A form in and JSON out: the device flow is form-encoded, and asking for JSON
// back is what stops GitHub answering in form encoding too.
func (g github) postForm(ctx context.Context, path string, form url.Values, into any) error {
	ctx, cancel := context.WithTimeout(ctx, githubTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(
		ctx, http.MethodPost, g.webBase()+path, strings.NewReader(form.Encode()),
	)
	if err != nil {
		return fmt.Errorf("could not ask GitHub: %w", err)
	}

	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "distributed-hub")

	answer, err := g.client.Do(request)
	if err != nil {
		return fmt.Errorf("could not reach GitHub: %w", err)
	}
	defer func() { _ = answer.Body.Close() }()

	// A 4xx here is a client id GitHub does not know, or one with the device
	// flow switched off. That is the operator's to fix, the same as a bad token.
	switch {
	case answer.StatusCode == http.StatusUnauthorized || answer.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%w: GitHub refused this hub's client id", errGithubRefused)
	case answer.StatusCode >= http.StatusBadRequest:
		return fmt.Errorf("GitHub returned HTTP %d", answer.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(answer.Body, githubMaxBytes))
	if err != nil {
		return fmt.Errorf("read GitHub response: %w", err)
	}

	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("decode GitHub response: %w", err)
	}

	return nil
}
