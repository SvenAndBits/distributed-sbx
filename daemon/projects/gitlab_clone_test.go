package projects_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// This fixture runs the pinned glab, Git and git-http-backend. Only GitLab's
// metadata API is represented by deterministic loopback responses.
func TestGitLabRealCloneUsesNodeLocalAuthenticationAndRelativeRoot(t *testing.T) {
	if _, err := exec.LookPath("glab"); err != nil {
		t.Fatal("glab 1.128.0 is required; run this test through devbox")
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	configDir := filepath.Join(home, ".config", "glab-cli")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GLAB_CONFIG_DIR", configDir)
	// The checkout command must disable telemetry itself, even when the node user enables it.
	t.Setenv("GLAB_SEND_TELEMETRY", "true")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, key := range []string{"GITLAB_TOKEN", "GITLAB_ACCESS_TOKEN", "OAUTH_TOKEN", "GITLAB_API_HOST", "GITLAB_SUBFOLDER", "GLAB_GIT_PROTOCOL", "GIT_PROTOCOL", "GLAB_API_PROTOCOL", "API_PROTOCOL", "GLAB_SKIP_TLS_VERIFY", "SKIP_TLS_VERIFY"} {
		t.Setenv(key, "")
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	upstreams := filepath.Join(root, "upstreams")
	bare := filepath.Join(upstreams, "Group", "Sub", "Api.git")
	git("init", "--bare", "--quiet", bare)
	seed := filepath.Join(root, "seed")
	git("init", "--quiet", seed)
	if err := os.WriteFile(filepath.Join(seed, "message.txt"), []byte("real GitLab fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("-C", seed, "add", "message.txt")
	git("-C", seed, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--quiet", "-m", "Fixture")
	git("-C", seed, "push", "--quiet", bare, "HEAD:refs/heads/main")
	git("-C", bare, "symbolic-ref", "HEAD", "refs/heads/main")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: gitPath, Args: []string{"http-backend"}, Root: "/apps/gitlab", Env: []string{"GIT_PROJECT_ROOT=" + upstreams, "GIT_HTTP_EXPORT_ALL=1"}}
	var listen net.ListenConfig
	sshListener, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sshURL := "ssh://git@" + sshListener.Addr().String() + "/Group/Sub/Api.git"
	if err := sshListener.Close(); err != nil {
		t.Fatal(err)
	}
	var gitReads atomic.Int64
	var metadataReads atomic.Int64
	var denyGit atomic.Bool
	type blockedGit struct {
		entered, release chan struct{}
		once             sync.Once
	}
	var blocked atomic.Pointer[blockedGit]
	var serverURL string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/apps/gitlab/api/v4/") {
			metadataReads.Add(1)
			if r.Header.Get("Private-Token") != "local-node-pat" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			type responseJSON struct {
				ID            int64    `json:"id,omitempty"`
				Username      string   `json:"username,omitempty"`
				Name          string   `json:"name,omitempty"`
				State         string   `json:"state,omitempty"`
				Version       string   `json:"version,omitempty"`
				Active        bool     `json:"active,omitempty"`
				Scopes        []string `json:"scopes,omitempty"`
				Path          string   `json:"path,omitempty"`
				Namespace     string   `json:"path_with_namespace,omitempty"`
				HTTPURL       string   `json:"http_url_to_repo,omitempty"`
				SSHURL        string   `json:"ssh_url_to_repo,omitempty"`
				DefaultBranch string   `json:"default_branch,omitempty"`
			}
			var response responseJSON
			switch strings.TrimPrefix(r.URL.Path, "/apps/gitlab/api/v4/") {
			case "user":
				response = responseJSON{ID: 1, Username: "fixture", Name: "Fixture", State: "active"}
			case "version":
				response = responseJSON{Version: "18.0.0"}
			case "personal_access_tokens/self":
				response = responseJSON{ID: 1, Name: "fixture", Active: true, Scopes: []string{"read_api", "read_repository"}}
			case "projects/17":
				response = responseJSON{ID: 17, Name: "Api", Path: "Api", Namespace: "Group/Sub/Api", HTTPURL: serverURL + "/apps/gitlab/Group/Sub/Api.git", SSHURL: sshURL, DefaultBranch: "main"}
			default:
				t.Errorf("unexpected glab API request: %s", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			if err := json.NewEncoder(w).Encode(response); err != nil {
				t.Error(err)
			}
			return
		}
		if gate := blocked.Load(); gate != nil {
			gate.once.Do(func() { close(gate.entered) })
			select {
			case <-gate.release:
			case <-r.Context().Done():
			}
			http.Error(w, "clone cancelled", http.StatusForbidden)
			return
		}
		user, password, ok := r.BasicAuth()
		if denyGit.Load() || !ok || user != "fixture" || password != "local-node-pat" {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitLab fixture"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		gitReads.Add(1)
		backend.ServeHTTP(w, r)
	}))
	defer server.Close()
	serverURL = server.URL
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(root, "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSL_CAINFO", caFile)
	writeConfig := func(subfolder, gitProtocol, token string) {
		t.Helper()
		contents := "git_protocol: " + gitProtocol + "\ncheck_update: false\nhosts:\n  " + parsed.Host + ":\n    token: " + token + "\n    api_host: " + parsed.Host + "\n    api_protocol: https\n    subfolder: " + subfolder + "\n    ca_cert: " + caFile + "\n"
		if err := os.WriteFile(filepath.Join(configDir, "config.yml"), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig("apps/gitlab", "https", "local-node-pat")
	git("config", "--global", "credential."+server.URL+".helper", "!f() { echo username=fixture; echo password=local-node-pat; }; f")
	project := gitlabProject("Group/Sub/Api")
	project.Instance = server.URL + "/apps/gitlab"
	source := &protocol.RepositorySource{SSHCloneURL: sshURL, HTTPSCloneURL: project.Instance + "/Group/Sub/Api.git"}
	c := &projects.Checkout{Dir: filepath.Join(root, "projects")}
	dir, cloned, err := c.Ensure(t.Context(), project, source)
	if err != nil || !cloned {
		t.Fatalf("real glab clone: %q, %v, %v", dir, cloned, err)
	}
	if want := filepath.Join(c.Dir, projectidentity.InstanceFolder(project.Instance), "Group", "Sub", "Api"); dir != want {
		t.Fatalf("clone directory = %q, want %q", dir, want)
	}
	contents, err := os.ReadFile(filepath.Join(dir, "message.txt"))
	if err != nil || string(contents) != "real GitLab fixture\n" || gitReads.Load() < 1 || metadataReads.Load() < 1 {
		t.Fatalf("clone did not transfer real Git content: %q, %v; Git reads=%d, metadata reads=%d", contents, err, gitReads.Load(), metadataReads.Load())
	}
	var binding struct {
		Provider   string `json:"provider"`
		Instance   string `json:"instance"`
		UpstreamID int64  `json:"upstreamId"`
	}
	if err := json.Unmarshal([]byte(gitLabBindingOf(t, dir)), &binding); err != nil {
		t.Fatal(err)
	}
	if binding.Provider != "gitlab" || binding.Instance != project.Instance || binding.UpstreamID != *project.UpstreamID {
		t.Fatalf("completed clone has wrong immutable identity: %+v", binding)
	}
	if err := projects.ValidateGitLabBinding(t.Context(), dir, project); err != nil {
		t.Fatalf("completed clone is unbound: %v", err)
	}
	beforeReuseGit, beforeReuseMetadata := gitReads.Load(), metadataReads.Load()
	if reused, cloned, err := c.Ensure(t.Context(), project, source); err != nil || cloned || reused != dir {
		t.Fatalf("reuse completed clone: %q %v %v", reused, cloned, err)
	}
	if gitReads.Load() != beforeReuseGit || metadataReads.Load() != beforeReuseMetadata {
		t.Fatal("reuse contacted upstream instead of checking the persisted identity")
	}
	writeConfig("other-root", "https", "local-node-pat")
	other := project
	other.Namespace = "Group/Sub/Second"
	otherSource := gitlabSource(other)
	before := metadataReads.Load()
	if _, _, err := c.Ensure(t.Context(), other, otherSource); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatched deployment configuration: %v", err)
	}
	if metadataReads.Load() != before {
		t.Fatal("mismatched deployment contacted an upstream using another root's credential")
	}
	writeConfig("apps/gitlab", "ssh", "local-node-pat")
	git("config", "--global", "--unset", "credential."+server.URL+".helper")
	sshCheckout := &projects.Checkout{Dir: filepath.Join(root, "ssh-projects")}
	gitBefore := gitReads.Load()
	if _, _, err := sshCheckout.Ensure(t.Context(), project, source); err == nil || !strings.Contains(err.Error(), "with glab") {
		t.Fatalf("configured SSH clone did not attempt the SSH endpoint: %v", err)
	}
	if gitReads.Load() != gitBefore {
		t.Fatal("failed configured SSH clone retried over HTTPS")
	}
	failedDir, err := sshCheckout.Path(project)
	if err != nil {
		t.Fatal(err)
	}
	if err := projects.ValidateGitLabBinding(t.Context(), failedDir, project); err == nil {
		t.Fatal("failed clone received a usable project binding")
	}
	if _, err := os.Stat(failedDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed SSH clone retained an empty reservation: %v", err)
	}
	writeConfig("apps/gitlab", "https", "local-node-pat")
	git("config", "--global", "credential."+server.URL+".helper", "!f() { echo username=fixture; echo password=local-node-pat; }; f")
	if _, cloned, err := sshCheckout.Ensure(t.Context(), project, source); err != nil || !cloned {
		t.Fatalf("retry with corrected transport: cloned=%v, %v", cloned, err)
	}
	t.Run("failed Git authentication can retry", func(t *testing.T) {
		checkout := &projects.Checkout{Dir: filepath.Join(root, "auth-retry")}
		denyGit.Store(true)
		_, _, err := checkout.Ensure(t.Context(), project, source)
		denyGit.Store(false)
		if err == nil {
			t.Fatal("real Git accepted a denied repository credential")
		}
		failed, err := checkout.Path(project)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(failed); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed Git authentication retained its empty directory: %v", err)
		}
		if _, cloned, err := checkout.Ensure(t.Context(), project, source); err != nil || !cloned {
			t.Fatalf("retry after Git authentication failure: cloned=%v, %v", cloned, err)
		}
	})
	t.Run("cancelled empty clone can retry", func(t *testing.T) {
		checkout := &projects.Checkout{Dir: t.TempDir()}
		failed, err := checkout.Path(project)
		if err != nil {
			t.Fatal(err)
		}
		gate := &blockedGit{entered: make(chan struct{}), release: make(chan struct{})}
		blocked.Store(gate)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		finished := make(chan error, 1)
		go func() {
			_, _, err := checkout.Ensure(ctx, project, source)
			finished <- err
		}()
		select {
		case <-gate.entered:
		case err := <-finished:
			t.Fatalf("clone failed before real Git reached upstream: %v", err)
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
		cancel()
		close(gate.release)
		err = <-finished
		blocked.Store(nil)
		if err == nil {
			t.Fatal("cancelled real clone succeeded")
		}
		if _, err := os.Stat(failed); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cancelled clone retained an empty reservation: %v", err)
		}
		if _, cloned, err := checkout.Ensure(t.Context(), project, source); err != nil || !cloned {
			t.Fatalf("retry after cancellation/recovery: cloned=%v, %v", cloned, err)
		}
	})
	t.Run("interrupted Git preserves partial checkout", func(t *testing.T) {
		checkout := &projects.Checkout{Dir: t.TempDir()}
		failed, err := checkout.Path(project)
		if err != nil {
			t.Fatal(err)
		}
		// Interrupt real Git after it has created its checkout and requested
		// credentials. SIGKILL leaves partial bytes instead of Git's ordinary
		// failure cleanup, as an interrupted node can do in production.
		helper := fmt.Sprintf(`!f() {
			if [ -d %q ]; then
				printf 'preserved partial data\n' > %q
				parent=$PPID
				while [ "$parent" -gt 1 ]; do
					args=$(ps -o args= -p "$parent")
					case "$args" in *"git clone "*) kill -KILL "$parent"; return ;; esac
					parent=$(ps -o ppid= -p "$parent" | tr -d ' ')
				done
				return 1
			fi
			echo username=fixture
			echo password=local-node-pat
		}; f`, filepath.Join(failed, ".git"), filepath.Join(failed, "partial.txt"))
		git("config", "--global", "credential."+server.URL+".helper", helper)
		_, _, err = checkout.Ensure(t.Context(), project, source)
		if err == nil || !strings.Contains(err.Error(), "move the failed checkout aside before retrying") {
			t.Fatalf("partial checkout lacks an actionable recovery error: %v", err)
		}
		content, err := os.ReadFile(filepath.Join(failed, "partial.txt"))
		if err != nil || string(content) != "preserved partial data\n" {
			t.Fatalf("partial checkout bytes lost: %q, %v", content, err)
		}
		if err := projects.ValidateGitLabBinding(t.Context(), failed, project); err == nil {
			t.Fatal("interrupted clone received a usable project binding")
		}
		before := metadataReads.Load()
		if _, _, err := checkout.Ensure(t.Context(), project, source); !errors.Is(err, projects.ErrInvalid) {
			t.Fatalf("unbound partial checkout was adopted: %v", err)
		}
		if metadataReads.Load() != before {
			t.Fatal("partial checkout reuse consulted upstream")
		}
		if err := os.Rename(failed, failed+"-aside"); err != nil {
			t.Fatal(err)
		}
		git("config", "--global", "credential."+server.URL+".helper", "!f() { echo username=fixture; echo password=local-node-pat; }; f")
		if _, cloned, err := checkout.Ensure(t.Context(), project, source); err != nil || !cloned {
			t.Fatalf("retry after preserving partial checkout aside: cloned=%v, %v", cloned, err)
		}
	})
	git("config", "--global", "--unset", "credential."+server.URL+".helper")
	noHelper := &projects.Checkout{Dir: filepath.Join(root, "no-helper-projects")}
	if _, _, err := noHelper.Ensure(t.Context(), project, source); err == nil || !strings.Contains(err.Error(), "credential helper") {
		t.Fatalf("HTTPS preparation accepted an unavailable credential helper: %v", err)
	}
	// glab may rewrite config.yml (for example, to record last_seen_version),
	// so rebuild the fixture instead of editing indentation-sensitive YAML text.
	writeConfig("apps/gitlab", "https", "")
	noAuth := &projects.Checkout{Dir: filepath.Join(root, "no-auth-projects")}
	if _, _, err := noAuth.Ensure(t.Context(), project, source); err == nil || !strings.Contains(err.Error(), "glab authentication") || strings.Contains(err.Error(), "local-node-pat") {
		t.Fatalf("missing node-local login did not produce a redacted preparation error: %v", err)
	}
}
