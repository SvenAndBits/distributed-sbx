package gitlab

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProjectLookups(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("PRIVATE-TOKEN") != "secret" {
			t.Error("missing PAT")
		}
		if r.URL.EscapedPath() != "/gitlab/api/v4/projects/42" && r.URL.EscapedPath() != "/gitlab/api/v4/projects/43" && r.URL.EscapedPath() != "/gitlab/api/v4/projects/Group%2Fsub%2Frepo" {
			t.Errorf("unexpected lookup path %s", r.URL.EscapedPath())
		}
		writeResponse(t, w, `{"id":42,"path_with_namespace":"Group/sub/repo","default_branch":null,"last_activity_at":null}`)
	}))
	defer server.Close()
	client, err := New(server.URL+"/gitlab", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	project, err := client.Project(t.Context(), "secret", 42)
	if err != nil || project.ID != 42 || project.DefaultBranch != "" {
		t.Fatalf("numeric lookup: %+v, %v", project, err)
	}
	project, err = client.ProjectByNamespace(t.Context(), "secret", "Group/sub/repo")
	if err != nil || project.PathWithNamespace != "Group/sub/repo" {
		t.Fatalf("namespace lookup: %+v, %v", project, err)
	}
	if _, err := client.Project(t.Context(), "secret", 43); err == nil {
		t.Fatal("mismatched numeric ID accepted")
	}
	for _, namespace := range []string{"../repo", "group/-repo", "group/repo?secret", "group//repo", "group/%2frepo"} {
		if _, err := client.ProjectByNamespace(t.Context(), "secret", namespace); err == nil {
			t.Fatal("invalid namespace accepted")
		}
	}
	if requests.Load() != 3 {
		t.Fatalf("invalid namespace reached server: %d requests", requests.Load())
	}
}

func TestTypedStatusErrors(t *testing.T) {
	for _, status := range []int{401, 403, 404, 429, 503} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			reset := time.Now().Add(time.Hour).Truncate(time.Second)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "30")
				w.Header().Set("RateLimit-Remaining", "0")
				w.Header().Set("RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
				http.Error(w, "secret", status)
			}))
			defer server.Close()
			client, err := New(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.User(t.Context(), "secret")
			var upstream *APIError
			if !errors.As(err, &upstream) || upstream.StatusCode != status || upstream.RetryAfter != 30*time.Second || !upstream.RateLimitReset.Equal(reset) || !upstream.RateLimited() || upstream.NotFound() != (status == 404) || upstream.Denied() != (status == 401 || status == 403) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("status error: %+v, %v", upstream, err)
			}
		})
	}
}

func TestRepositoryProbeRealGit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	repo := filepath.Join(root, "Group", "sub", "repo.git")
	cmd := exec.CommandContext(t.Context(), git, "init", "--bare", repo)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("initialize repository: %v: %s", err, output)
	}
	var gitRequests, metadataRequests atomic.Int32
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Root: "/gitlab", Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/gitlab/api/") {
			metadataRequests.Add(1)
			http.Error(w, "metadata forbidden", http.StatusForbidden)
			return
		}
		user, password, ok := r.BasicAuth()
		if !ok || user != "oauth2" || password != "read-only-secret" {
			http.Error(w, "secret", http.StatusUnauthorized)
			return
		}
		gitRequests.Add(1)
		backend.ServeHTTP(w, r)
	}))
	defer server.Close()
	client, err := New(server.URL+"/gitlab", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := client.ProbeRepository(t.Context(), "read-only-secret", "Group/sub/repo"); err != nil {
		t.Fatal(err)
	}
	if gitRequests.Load() != 1 || metadataRequests.Load() != 0 {
		t.Fatalf("probe requests: Git=%d, metadata=%d", gitRequests.Load(), metadataRequests.Load())
	}
	// Prove the same authenticated endpoint is cloneable by a real Git client,
	// with normal certificate verification and a temporary trusted certificate.
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd = exec.CommandContext(t.Context(), git, "clone", server.URL+"/gitlab/Group/sub/repo.git", filepath.Join(t.TempDir(), "clone"))
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_SSL_CAINFO="+ca, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte("oauth2:read-only-secret")))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, output)
	}
	if err := client.ProbeRepository(t.Context(), "wrong-secret", "Group/sub/repo"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("wrong credential: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := client.ProbeRepository(ctx, "read-only-secret", "Group/sub/repo"); !errors.Is(err, context.Canceled) {
		t.Fatalf("probe cancellation: %v", err)
	}
	ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if err := client.ProbeRepository(ctx, "read-only-secret", "Group/sub/repo"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("probe deadline: %v", err)
	}
}

func TestRateLimitDates(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, retry := range []string{"invalid", "-1", now.Add(-time.Minute).Format(http.TimeFormat), now.Add(time.Minute).Format(http.TimeFormat)} {
		header := http.Header{"Retry-After": {retry}, "Ratelimit-Reset": {"invalid"}}
		got := responseError(http.StatusTooManyRequests, header, now)
		want := time.Duration(0)
		if retry == now.Add(time.Minute).Format(http.TimeFormat) {
			want = time.Minute
		}
		if got.RetryAfter != want || !got.RateLimitReset.IsZero() || !got.RateLimited() {
			t.Fatalf("rate-limit date %q: %+v", retry, got)
		}
	}
}

func TestRepositoryProbeRejectsInvalidReadResponses(t *testing.T) {
	for _, body := range []string{"login", "001e# service=git-upload-pack\n0000", "001e# service=git-upload-pack\n0000000fERR secret\n0000"} {
		t.Run(strconv.Itoa(len(body)), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
				writeResponse(t, w, body)
			}))
			defer server.Close()
			client, err := New(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			if err := client.ProbeRepository(t.Context(), "secret", "group/repo"); err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("invalid Git response: %v", err)
			}
		})
	}
}
