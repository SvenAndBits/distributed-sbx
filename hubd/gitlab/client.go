// Package gitlab provides the GitLab REST v4 account and member-project API.
package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

const (
	requestTimeout   = 30 * time.Second
	operationTimeout = 2 * time.Minute
	maxResponseBytes = 16 << 20
)

type Client struct {
	Instance   string
	HTTPClient *http.Client
}

type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

type Project struct {
	ID                int64     `json:"id"`
	PathWithNamespace string    `json:"path_with_namespace"`
	Description       string    `json:"description"`
	Visibility        string    `json:"visibility"`
	DefaultBranch     string    `json:"default_branch"`
	WebURL            string    `json:"web_url"`
	SSHURLToRepo      string    `json:"ssh_url_to_repo"`
	HTTPURLToRepo     string    `json:"http_url_to_repo"`
	LastActivityAt    time.Time `json:"last_activity_at"`
}

// CanonicalInstance validates a deployment base URL, not an API endpoint.
func CanonicalInstance(instance string) (string, error) {
	canonical, err := projectidentity.CanonicalInstance(instance)
	if err != nil {
		return "", errors.New(strings.Replace(err.Error(), "project instance", "GitLab instance", 1))
	}
	return canonical, nil
}

func New(instance string, client *http.Client) (*Client, error) {
	canonical, err := CanonicalInstance(instance)
	if err != nil {
		return nil, err
	}
	return &Client{Instance: canonical, HTTPClient: client}, nil
}

func (c *Client) User(ctx context.Context, token string) (User, error) {
	var user User
	data, _, err := c.get(ctx, token, "/user", nil)
	if err != nil {
		return User{}, err
	}
	if err := json.Unmarshal(data, &user); err != nil {
		return User{}, errors.New("GitLab returned invalid user JSON")
	}
	// Upstream validation: a successful response must identify an account.
	if user.ID <= 0 || strings.TrimSpace(user.Username) == "" {
		return User{}, errors.New("GitLab user response is missing a numeric ID or username")
	}
	return user, nil
}

// Project resolves an immutable upstream numeric identity, including after a move.
func (c *Client) Project(ctx context.Context, token string, id int64) (Project, error) {
	// Caller validation: zero and negative IDs cannot identify an upstream project.
	if id <= 0 {
		return Project{}, errors.New("GitLab project ID must be positive")
	}
	project, err := c.project(ctx, token, strconv.FormatInt(id, 10))
	// Upstream validation: do not bind a requested identity to a different project.
	if err == nil && project.ID != id {
		return Project{}, errors.New("GitLab project response has a different ID")
	}
	return project, err
}

// ProjectByNamespace performs a verified lookup, retaining nested groups and case.
func (c *Client) ProjectByNamespace(ctx context.Context, token, namespace string) (Project, error) {
	// Caller validation: a namespace is a project path, not an endpoint or query.
	if !projectidentity.ValidNamespace(namespace) {
		return Project{}, errors.New("GitLab project namespace must contain valid group and repository path components")
	}
	return c.project(ctx, token, url.PathEscape(namespace))
}

func (c *Client) project(ctx context.Context, token, locator string) (Project, error) {
	data, _, err := c.get(ctx, token, "/projects/"+locator, nil)
	if err != nil {
		return Project{}, err
	}
	var project Project
	if err := json.Unmarshal(data, &project); err != nil {
		return Project{}, errors.New("GitLab returned invalid project JSON")
	}
	// Upstream validation: successful metadata must identify a project.
	if project.ID <= 0 || !projectidentity.ValidNamespace(project.PathWithNamespace) {
		return Project{}, errors.New("GitLab project response is missing a valid ID or namespace path")
	}
	return project, nil
}

// Projects returns the complete member catalog, or no projects on any page failure.
func (c *Client) Projects(ctx context.Context, token string) ([]Project, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	projects := make([]Project, 0)
	for page := 1; ; {
		query := url.Values{"membership": {"true"}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}
		var batch []Project
		data, header, err := c.get(ctx, token, "/projects", query)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &batch); err != nil {
			return nil, errors.New("GitLab returned invalid projects JSON")
		}
		// Upstream validation: JSON null is not an empty member-project array.
		if batch == nil {
			return nil, errors.New("GitLab projects response must be an array")
		}
		for _, project := range batch {
			// Upstream validation: do not return unidentified catalog entries.
			if project.ID <= 0 || project.PathWithNamespace == "" {
				return nil, errors.New("GitLab project response is missing an ID or namespace path")
			}
		}
		projects = append(projects, batch...)
		next, err := c.nextPage(header, "/projects", query, page)
		if err != nil {
			return nil, err
		}
		if next == 0 {
			return projects, nil
		}
		page = next
	}
}

func (c *Client) nextPage(header http.Header, endpoint string, query url.Values, page int) (int, error) {
	next := header.Get("X-Next-Page")
	for _, link := range strings.Split(strings.Join(header.Values("Link"), ","), ",") {
		parts := strings.Split(strings.TrimSpace(link), ";")
		if len(parts) < 2 {
			continue
		}
		isNext := false
		for _, part := range parts[1:] {
			if strings.TrimSpace(part) == `rel="next"` || strings.TrimSpace(part) == "rel=next" {
				isNext = true
			}
		}
		if !isNext {
			continue
		}
		base, _ := url.Parse(c.Instance + "/api/v4" + endpoint)
		u, err := url.Parse(strings.TrimSuffix(strings.TrimPrefix(parts[0], "<"), ">"))
		if err != nil {
			return 0, errors.New("GitLab returned invalid pagination")
		}
		u = base.ResolveReference(u)
		values, err := url.ParseQuery(u.RawQuery)
		// Upstream validation: malformed or duplicate page parameters are ambiguous.
		if err != nil || len(values["page"]) != 1 {
			return 0, errors.New("GitLab returned invalid pagination query")
		}
		candidate := values.Get("page")
		values.Set("page", query.Get("page"))
		// Credential isolation: only consume the page number, never follow the link or forward
		// its query. GitLab adds default parameters; requested filters must agree.
		if candidate == "" || u.Scheme != base.Scheme || u.Host != base.Host || u.Path != base.Path || u.RawPath != "" || u.User != nil || u.Fragment != "" || (next != "" && next != candidate) {
			return 0, errors.New("GitLab pagination leaves the requested API endpoint")
		}
		for key, expected := range query {
			if !slices.Equal(values[key], expected) {
				return 0, errors.New("GitLab pagination changes the requested query")
			}
		}
		next = candidate
	}
	if next == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(next)
	// Upstream validation: strictly increasing page numbers prevent pagination cycles without a page cap.
	if err != nil || n <= page {
		return 0, errors.New("GitLab returned invalid or repeated pagination")
	}
	return n, nil
}

func (c *Client) get(ctx context.Context, token, endpoint string, query url.Values) (data []byte, header http.Header, err error) {
	// Connection budget: a successful last-budget response is usable, but the
	// rest of this operation cannot issue another page or optional metadata read.
	if exhausted := c.observedRateLimit(); exhausted != nil {
		if err := ctx.Err(); err != nil {
			return nil, nil, fmt.Errorf("GitLab request cancelled: %w", err)
		}
		return nil, nil, exhausted
	}
	instance, err := CanonicalInstance(c.Instance)
	if err != nil {
		return nil, nil, err
	}
	u := instance + "/api/v4" + endpoint
	if len(query) != 0 {
		u += "?" + query.Encode()
	}
	return c.request(ctx, token, u, false)
}

func (c *Client) request(ctx context.Context, token, u string, git bool) (data []byte, header http.Header, err error) {
	return c.requestMethod(ctx, token, u, git, http.MethodGet)
}

func (c *Client) requestMethod(ctx context.Context, token, u string, git bool, method string) (data []byte, header http.Header, err error) {
	// Caller validation: tokens must be nonempty header values, never URL components.
	if strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n") {
		return nil, nil, errors.New("GitLab access token is required and must not contain line breaks")
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, nil, errors.New("could not construct GitLab request")
	}
	if git {
		req.SetBasicAuth("oauth2", token)
		req.Header.Set("Accept", "application/x-git-upload-pack-advertisement")
	} else {
		req.Header.Set("PRIVATE-TOKEN", token)
		req.Header.Set("Accept", "application/json")
	}
	client := http.Client{}
	if c.HTTPClient != nil {
		client = *c.HTTPClient
	}
	// Credential isolation: never forward tokens on redirects, even within an instance.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// Credential isolation: ignore ambient cookie jars; authentication uses only the supplied PAT.
	client.Jar = nil
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, fmt.Errorf("GitLab request failed: %w", ctx.Err())
		}
		return nil, nil, errors.New("GitLab request failed")
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			data, header, err = nil, nil, errors.New("could not close GitLab response")
		}
	}()
	// Upstream validation: never echo error bodies or redirect locations, which may contain secrets.
	if resp.StatusCode != http.StatusOK {
		return nil, nil, responseError(resp.StatusCode, resp.Header, time.Now())
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		// Cancellation must remain observable even after response headers arrived.
		if ctx.Err() != nil {
			return nil, nil, fmt.Errorf("GitLab request failed: %w", ctx.Err())
		}
		return nil, nil, errors.New("could not read GitLab response")
	}
	// Resource bound: reject oversized responses rather than silently decoding truncated catalogs.
	if len(data) > maxResponseBytes {
		return nil, nil, errors.New("GitLab response exceeds 16 MiB")
	}
	return data, resp.Header, nil
}
