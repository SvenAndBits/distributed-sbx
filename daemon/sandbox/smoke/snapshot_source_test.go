//go:build sandboxvm

package smoke

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const (
	snapshotSourceHost = vm.RuntimeHostAlias
	snapshotToken      = "snapshot-fixture-only-token"
)

func TestSnapshotSourceMainRepositoryMetadata(t *testing.T) {
	source := newSnapshotSource(t)
	client := source.client
	for _, tc := range []struct {
		name, path, token string
		status            int
	}{
		{"account path", "/repos/owner/main", snapshotToken, http.StatusOK},
		{"account ID", "/repositories/100", snapshotToken, http.StatusOK},
		{"project path", "/repos/owner/main", cloneToken, http.StatusOK},
		{"project ID", "/repositories/100", cloneToken, http.StatusOK},
		{"unrelated token", "/repos/owner/main", "unrelated", http.StatusUnauthorized},
		{"missing token", "/repos/owner/main", "", http.StatusUnauthorized},
		{"project PAT cannot read account", "/user", cloneToken, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, source.url+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.token != "" {
				request.Header.Set("Authorization", "Bearer "+tc.token)
			}
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := response.Body.Close(); err != nil {
					t.Error(err)
				}
			}()
			if response.StatusCode != tc.status {
				t.Fatalf("GET %s returned %d, want %d", tc.path, response.StatusCode, tc.status)
			}
			if tc.status != http.StatusOK {
				return
			}
			var repository struct {
				ID       int    `json:"id"`
				FullName string `json:"full_name"`
				SSHURL   string `json:"ssh_url"`
				CloneURL string `json:"clone_url"`
			}
			if err := json.NewDecoder(response.Body).Decode(&repository); err != nil {
				t.Fatal(err)
			}
			if repository.ID != 100 || repository.FullName != "owner/main" {
				t.Fatalf("wrong repository identity: %+v", repository)
			}
			public := protocol.RepositorySource{SSHCloneURL: repository.SSHURL, HTTPSCloneURL: repository.CloneURL}
			if err := public.ValidateProject(protocol.ProjectDescriptor{Provider: "github", Instance: source.url, Namespace: "owner/main"}); err != nil || public.HTTPSCloneURL != source.url+"/owner/main.git" {
				t.Fatalf("metadata does not prove the main checkout origin: %+v %v", public, err)
			}
		})
	}
}

type snapshotProof struct {
	stage string
	pid   string
}

// The snapshot source is the main project's real bare Git repository over
// trusted HTTPS. GitHub's unavailable external API is reduced to repository
// metadata and account lookup.
type snapshotSource struct {
	url, guestURL         string
	main, mainSHA, caFile string
	client                *http.Client
	proof                 chan snapshotProof
}

func newSnapshotSource(t *testing.T) *snapshotSource {
	t.Helper()
	root := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	f := &snapshotSource{proof: make(chan snapshotProof, 8)}
	if err := os.Mkdir(filepath.Join(root, "owner"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.main = filepath.Join(root, "main")
	if err := os.Rename(gitRepo(t), f.main); err != nil {
		t.Fatal(err)
	}
	f.mainSHA = git(f.main, "rev-parse", "HEAD")
	git(root, "clone", "--bare", f.main, filepath.Join(root, "owner", "main.git"))
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: gitPath, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "HOME=" + root, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}}
	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	f.url = "https://" + net.JoinHostPort(snapshotSourceHost, strconv.Itoa(port))
	git(f.main, "remote", "add", "origin", f.url+"/owner/main.git")
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/proof/") {
			if err := r.ParseForm(); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			select {
			case f.proof <- snapshotProof{stage: strings.TrimPrefix(r.URL.Path, "/proof/"), pid: r.Form.Get("pid")}:
			case <-r.Context().Done():
			}
			return
		}
		if strings.Contains(r.URL.Path, ".git/") {
			user, password, ok := r.BasicAuth()
			mainClone := strings.HasPrefix(r.URL.Path, "/owner/main.git/")
			if !ok || user != "x-access-token" || password != snapshotToken && !(mainClone && password == cloneToken) {
				w.Header().Set("WWW-Authenticate", `Basic realm="snapshot"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			backend.ServeHTTP(w, r)
			return
		}
		mainMetadata := r.Method == http.MethodGet && (r.URL.Path == "/repos/owner/main" || r.URL.Path == "/repositories/100")
		// The main project's PAT grants only its metadata and clone.
		if r.Header.Get("Authorization") != "Bearer "+snapshotToken && !(mainMetadata && r.Header.Get("Authorization") == "Bearer "+cloneToken) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case mainMetadata:
			name, id := "main", int64(100)
			metadata := struct {
				ID            int64  `json:"id"`
				FullName      string `json:"full_name"`
				SSH           string `json:"ssh_url"`
				HTTPS         string `json:"clone_url"`
				DefaultBranch string `json:"default_branch"`
			}{id, "owner/" + name, "git@" + snapshotSourceHost + ":owner/" + name + ".git", f.url + "/owner/" + name + ".git", "main"}
			if err := json.NewEncoder(w).Encode(metadata); err != nil {
				t.Error(err)
			}
		case r.URL.Path == "/user":
			if err := json.NewEncoder(w).Encode(struct {
				ID    int64  `json:"id"`
				Login string `json:"login"`
			}{1, "operator"}); err != nil {
				t.Error(err)
			}
		case r.URL.Path == "/user/repos":
			repositories := []map[string]any{{"id": 100, "full_name": "owner/main", "private": true, "default_branch": "main", "ssh_url": "git@" + snapshotSourceHost + ":owner/main.git", "clone_url": f.url + "/owner/main.git"}}
			if err := json.NewEncoder(w).Encode(repositories); err != nil {
				t.Error(err)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})}
	certificate, ca := smokeTLSCertificate(t, snapshotSourceHost)
	server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}}
	go func() {
		if err := server.Serve(tls.NewListener(listener, server.TLSConfig)); err != nil && err != http.ErrServerClosed {
			t.Error(err)
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	f.caFile = filepath.Join(root, "upstream-ca.pem")
	if err := os.WriteFile(f.caFile, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("snapshot TLS fixture has no certificate")
	}
	f.client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("parse fixture authority: %w", err)
		}
		// Override only this external-service fixture. The same hub client also
		// calls its real loopback node and registry fixtures.
		if host == snapshotSourceHost {
			ips, err := f.lookupHost(ctx, host)
			if err != nil {
				return nil, err
			}
			address = net.JoinHostPort(ips[0], port)
		}
		var dial net.Dialer
		connection, err := dial.DialContext(ctx, network, address)
		if err != nil {
			return nil, fmt.Errorf("dial snapshot fixture source: %w", err)
		}
		return connection, nil
	}}}
	t.Cleanup(f.client.CloseIdleConnections)
	// Harness callbacks carry no credentials and use their own ordinary HTTP
	// listener, independent of the selected HTTPS repository/API authority.
	proof := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/proof/") {
			http.NotFound(w, r)
			return
		}
		server.Handler.ServeHTTP(w, r)
	}))
	proofPort := proof.Listener.Addr().(*net.TCPAddr).Port
	f.guestURL = fmt.Sprintf("http://%s:%d", vm.RuntimeHostAlias, proofPort)
	t.Cleanup(proof.Close)
	return f
}

func (*snapshotSource) lookupHost(ctx context.Context, host string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("resolve snapshot fixture host: %w", err)
	}
	// Fixture DNS changes only the connection address, never the selected HTTPS
	// authority, certificate name, Git origin or credential scope.
	if host != snapshotSourceHost {
		return nil, fmt.Errorf("snapshot fixture cannot resolve unrelated host %s", host)
	}
	return []string{"127.0.0.1"}, nil
}
