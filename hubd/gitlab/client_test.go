package gitlab

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCanonicalInstance(t *testing.T) {
	for input, want := range map[string]string{
		"https://GitLab.COM:443/":          "https://gitlab.com",
		"https://EXAMPLE.com:8443/gitlab/": "https://example.com:8443/gitlab",
		"https://[::1]:443/":               "https://[::1]",
	} {
		got, err := CanonicalInstance(input)
		if err != nil || got != want {
			t.Fatalf("CanonicalInstance(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"", "http://example.com", "https://user:secret@example.com", "https://example.com/?", "https://example.com/#", "https://example.com/?token=secret", "https://example.com/#secret", "https://example.com/a/../b", "https://example.com/a//b", "https://example.com/%2f", "https://example.com/api/v4", "https://example.com/gitlab/api/v4/user", "https://example.com:99999", "https://example.com:bad"} {
		if got, err := CanonicalInstance(input); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("CanonicalInstance(%q) = %q, %v", input, got, err)
		}
	}
}

func TestResponseBoundsAndInvalidToken(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		writeResponse(t, w, strings.Repeat(" ", maxResponseBytes+1))
	}))
	defer server.Close()
	client, err := New(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"", "secret\r\ninjected: true"} {
		if _, err := client.User(context.Background(), token); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("expected safe token validation error, got %v", err)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("invalid token reached server")
	}
	if _, err := client.User(context.Background(), "secret"); err == nil || !strings.Contains(err.Error(), "16 MiB") {
		t.Fatalf("expected response size error, got %v", err)
	}
}

func TestUserAndCompleteProjects(t *testing.T) {
	var pages atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "secret" || r.URL.Query().Has("token") {
			t.Error("missing header authentication or token in URL")
		}
		switch r.URL.Path {
		case "/gitlab/api/v4/user":
			writeResponse(t, w, `{"id":42,"username":"operator"}`)
		case "/gitlab/api/v4/projects":
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if r.URL.Query().Get("membership") != "true" || r.URL.Query().Get("per_page") != "100" || page < 1 {
				t.Error("incorrect member project request")
			}
			pages.Add(1)
			if page < 105 {
				w.Header().Set("X-Next-Page", strconv.Itoa(page+1))
			}
			writeResponse(t, w, fmt.Sprintf(`[{"id":%d,"path_with_namespace":"group/subgroup/repo","description":"description","visibility":"private","default_branch":"main","web_url":"https://example.com/repo","ssh_url_to_repo":"ssh://git@example.com:2222/group/subgroup/repo.git","http_url_to_repo":"https://example.com/group/subgroup/repo.git","last_activity_at":"2026-10-01T10:00:00Z"}]`, page))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := New(server.URL+"/gitlab/", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	user, err := client.User(context.Background(), "secret")
	if err != nil || user.ID != 42 || user.Username != "operator" {
		t.Fatalf("User = %+v, %v", user, err)
	}
	projects, err := client.Projects(context.Background(), "secret")
	if err != nil || len(projects) != 105 || pages.Load() != 105 {
		t.Fatalf("Projects count = %d, requests = %d, error = %v", len(projects), pages.Load(), err)
	}
	p := projects[0]
	if p.PathWithNamespace != "group/subgroup/repo" || p.Description != "description" || p.Visibility != "private" || p.DefaultBranch != "main" || p.WebURL == "" || p.SSHURLToRepo == "" || p.HTTPURLToRepo == "" || p.LastActivityAt.IsZero() {
		t.Fatalf("project metadata lost: %+v", p)
	}
}

func TestRedirectAndPaginationIsolation(t *testing.T) {
	var leaked atomic.Int32
	foreign := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		leaked.Add(1)
		writeResponse(t, w, `{"id":1,"username":"foreign"}`)
	}))
	defer foreign.Close()
	for _, mode := range []string{"foreign redirect", "subpath redirect", "foreign link", "subpath link", "repeated page", "partial failure", "link pagination"} {
		t.Run(mode, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != "/gitlab/api/v4/projects" {
					leaked.Add(1)
					return
				}
				switch mode {
				case "foreign redirect":
					http.Redirect(w, r, foreign.URL+"/secret", http.StatusFound)
				case "subpath redirect":
					http.Redirect(w, r, "/outside", http.StatusTemporaryRedirect)
				case "foreign link":
					w.Header().Set("Link", "<"+foreign.URL+`/api/v4/projects?membership=true&per_page=100&page=2>; rel="next"`)
					writeResponse(t, w, `[]`)
				case "subpath link":
					w.Header().Set("Link", `</outside?membership=true&per_page=100&page=2>; rel="next"`)
					writeResponse(t, w, `[]`)
				case "repeated page":
					w.Header().Set("X-Next-Page", "1")
					writeResponse(t, w, `[]`)
				case "partial failure", "link pagination":
					switch {
					case r.URL.Query().Get("page") == "1":
						w.Header().Set("Link", `<?membership=true&per_page=100&page=2>; rel="next"`)
						writeResponse(t, w, `[{"id":1,"path_with_namespace":"a/b"}]`)
					case mode == "partial failure":
						http.Error(w, "secret", http.StatusForbidden)
					default:
						writeResponse(t, w, `[]`)
					}
				}
			}))
			defer server.Close()
			client, err := New(server.URL+"/gitlab", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			projects, err := client.Projects(context.Background(), "secret")
			if mode == "link pagination" {
				if err != nil || len(projects) != 1 || requests.Load() != 2 {
					t.Fatalf("link pagination: %v, %v, requests %d", projects, err, requests.Load())
				}
			} else if err == nil || projects != nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("expected safe complete failure, got %v, %v", projects, err)
			}
		})
	}
	if leaked.Load() != 0 {
		t.Fatalf("%d requests escaped the API", leaked.Load())
	}
}

func TestGitlabGeneratedPaginationDefaults(t *testing.T) {
	for _, mode := range []string{"normal", "nonmember", "changed page size"} {
		t.Run(mode, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != "/gitlab/api/v4/projects" || r.Header.Get("PRIVATE-TOKEN") != "secret" {
					t.Error("incorrect authenticated member-project request")
				}
				if r.URL.Query().Get("page") == "1" {
					// GitLab includes server defaults in Link even when absent from the request.
					link := "https://" + r.Host + "/gitlab/api/v4/projects?membership=true&order_by=created_at&owned=false&page=2&per_page=100&simple=false&sort=desc"
					switch mode {
					case "nonmember":
						link = strings.Replace(link, "membership=true", "membership=false", 1)
					case "changed page size":
						link = strings.Replace(link, "per_page=100", "per_page=50", 1)
					}
					w.Header().Set("X-Next-Page", "2")
					w.Header().Set("Link", "<"+link+`>; rel="next"`)
					writeResponse(t, w, `[{"id":1,"path_with_namespace":"group/subgroup/first"}]`)
					return
				}
				if r.URL.RawQuery != "membership=true&page=2&per_page=100" {
					t.Error("pagination forwarded server-added query parameters")
				}
				writeResponse(t, w, `[{"id":2,"path_with_namespace":"group/subgroup/second"}]`)
			}))
			defer server.Close()
			client, err := New(server.URL+"/gitlab", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			projects, err := client.Projects(t.Context(), "secret")
			if mode != "normal" {
				if err == nil || projects != nil || requests.Load() != 1 {
					t.Fatalf("changed query accepted: %v; requests=%d", err, requests.Load())
				}
				return
			}
			if err != nil || len(projects) != 2 || projects[1].ID != 2 || requests.Load() != 2 {
				t.Fatalf("GitLab default parameters rejected: %v; projects=%d; requests=%d", err, len(projects), requests.Load())
			}
		})
	}
}

func TestUserFailures(t *testing.T) {
	for _, body := range []string{`{}`, `{"id":1}`, `{"username":"operator"}`, `{"id":-1,"username":"operator"}`, `{"id":"secret","username":"operator"}`, `secret`, `{"id":1,"username":"operator"} secret`} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeResponse(t, w, body) }))
			defer server.Close()
			client, err := New(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.User(context.Background(), "secret"); err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("expected redacted identity failure, got %v", err)
			}
		})
	}
}

func writeResponse(t *testing.T, w http.ResponseWriter, body string) {
	t.Helper()
	if _, err := io.WriteString(w, body); err != nil {
		t.Errorf("write test response: %v", err)
	}
}

func TestTrustCancellationAndStatuses(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests, http.StatusInternalServerError} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "secret", status) }))
			defer server.Close()
			client, err := New(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.User(context.Background(), "secret"); err == nil || !strings.Contains(err.Error(), strconv.Itoa(status)) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("unsafe status error: %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := client.User(ctx, "secret"); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation error = %v", err)
			}
			untrusted, err := New(server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := untrusted.User(context.Background(), "secret"); err == nil {
				t.Fatal("untrusted certificate accepted")
			}
		})
	}
}
