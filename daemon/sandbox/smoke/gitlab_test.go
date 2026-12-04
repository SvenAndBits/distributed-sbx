//go:build sandboxvm

package smoke

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/internal/sandboxdiagnostics"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const (
	gitlabSmokeTopic     = "tpc_fedcba9876543210"
	gitlabSmokeToken     = "glpat-smoke-project-read-9d4ae27d5b"
	gitlabSmokeNamespace = "Group/Sub/Api"
	gitlabSmokePrefix    = "/apps/gitlab"
	gitlabWrongHost      = "wrong.gitlab.example"
)

// TestGitLabSmoke uses the shipped manager, TLS proxy, real Git and pinned glab.
// The GitLab metadata API is the only fixture; Git uses the same authenticated
// upload-pack upstream as TestSmoke. make sandbox-smoke runs this without skips.
func TestGitLabSmoke(t *testing.T) {
	requireOwnDataRoot(t)
	sandboxtest.Require(t)
	ctx, cancel := context.WithTimeout(t.Context(), smokeBudget)
	t.Cleanup(cancel)
	image, err := sandboxtest.UseGuestImage()
	if err != nil {
		t.Fatal(err)
	}
	archive := os.Getenv("DISTRIBUTED_SMOKE_IMAGE_ARCHIVE")
	if archive == "" {
		t.Fatal("DISTRIBUTED_SMOKE_IMAGE_ARCHIVE is required; run make sandbox-smoke")
	}
	upstream := serveGitLabTLS(t, gitRepo(t))
	// The production runtime verifies upstream TLS against native host trust.
	// This process-local CA is never installed on the machine and verification
	// is never disabled. The guest trusts only the runtime's interception CA.
	t.Setenv("SSL_CERT_FILE", upstream.caFile)
	if _, err := microsandbox.Image.Load(ctx, archive, smokeImage); err != nil {
		t.Fatal(err)
	}
	project := protocol.ProjectDescriptor{Provider: "gitlab", Instance: upstream.instance, Namespace: gitlabSmokeNamespace}
	source := &protocol.RepositorySource{SSHCloneURL: "ssh://git@ssh.gitlab.example:2222/" + gitlabSmokeNamespace + ".git", HTTPSCloneURL: project.Instance + "/" + gitlabSmokeNamespace + ".git"}
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	selected, err := catalog.ForProject(project)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := sandbox.Parse([]byte("# automatic initial clone, without an API service grant\n"), selected)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Project, cfg.RepositorySource, cfg.ResolvedImage, cfg.Harnesses = project, source, smokeImage, smokeHarnesses
	cpus, memory := smokeCPUs, smokeMemory
	cfg.CPUs, cfg.Memory = &cpus, &memory
	manager := vm.NewManager()
	manager.UseGuestImage(image)
	logRoot := sandboxtest.LogRoot(t)
	manager.UseLogRoot(logRoot)
	if err := manager.Delete(ctx, gitlabSmokeTopic, 1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 3*time.Minute)
		defer stop()
		if err := manager.Delete(cleanupCtx, gitlabSmokeTopic, 1); err != nil {
			t.Errorf("clean up GitLab smoke: %v", err)
		}
	})
	name, err := vm.SandboxName(gitlabSmokeTopic, 1)
	if err != nil {
		t.Fatal(err)
	}
	logDir := vm.LogDir(logRoot, name)
	if err := os.RemoveAll(logDir); err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	repoURL, clone, grant, err := vm.ProjectCloneSecrets(cfg, gitlabSmokeToken, nil)
	if err != nil || grant != nil {
		t.Fatalf("initial clone authority: %v", err)
	}
	if clone.Placeholder() == vm.GuestGitLabTokenPlaceholder {
		t.Fatal("automatic clone and explicit API grant share a placeholder")
	}
	if err := manager.Create(ctx, gitlabSmokeTopic, 1, cfg, checkout, nil, nil, clone, nil, nil, protocol.SandboxLogInfo); err != nil {
		t.Fatal(err)
	}
	guest, err := manager.Sandbox(gitlabSmokeTopic, 1)
	if err != nil {
		t.Fatal(err)
	}
	env, err := vm.TopicGuestEnv(gitlabSmokeTopic, cfg, checkout)
	if err != nil {
		t.Fatal(err)
	}
	env["GLAB_CHECK_UPDATE"], env["GLAB_SEND_TELEMETRY"], env["GLAB_NO_PROMPT"] = "false", "false", "1"
	run := func(script string) (string, int) {
		t.Helper()
		out, err := guest.Exec(ctx, "sh", []string{"-c", script}, microsandbox.WithExecEnv(env))
		if err != nil {
			t.Fatalf("guest command: %v", err)
		}
		return strings.TrimSpace(out.Stdout() + out.Stderr()), out.ExitCode()
	}
	must := func(script string) string {
		t.Helper()
		out, code := run(script)
		if code != 0 {
			t.Fatalf("guest command failed with exit %d: %s", code, out)
		}
		return out
	}
	// Do not satisfy the image contract with fake CLIs: this smoke executes the
	// pinned glab and needs real gh alongside the existing GitHub image contract.
	if got := must("glab --version"); !strings.HasPrefix(got, "glab 1.128.0 ") {
		t.Fatalf("smoke image requires glab 1.128.0, got %q", got)
	}
	must("gh --version >/dev/null && test ! -e \"$HOME/gitlab-topic\"")
	// glab itself writes unauthenticated defaults even for --version. The
	// application supplies only environment placeholders, never a CLI login.
	must(`if test -e "$HOME/.config/glab-cli/config.yml"; then ! grep -E '^[[:space:]]*(token|job_token|user|client_secret):[[:space:]]*[^[:space:]#]' "$HOME/.config/glab-cli/config.yml"; fi`)
	parsed, err := url.Parse(project.Instance)
	if err != nil {
		t.Fatal(err)
	}
	if got := must(`printf '%s\n' "$GITLAB_TOKEN" "$GITLAB_HOST" "$GITLAB_SUBFOLDER" "$GLAB_GIT_PROTOCOL"`); got != strings.Join([]string{vm.GuestGitLabTokenPlaceholder, parsed.Host, strings.Trim(gitlabSmokePrefix, "/"), "https"}, "\n") {
		t.Fatalf("selected GitLab guest environment = %q", got)
	}
	var progress recorder
	src := vm.Source{RepoURL: repoURL, Placeholder: clone.Placeholder(), WorkDir: "gitlab-topic", Env: env}
	observeFailure := func(script string) ([]byte, error) {
		out, err := guest.Exec(ctx, "python3", []string{"-c", script})
		if err != nil {
			return nil, err
		}
		if out.ExitCode() != 0 {
			return nil, fmt.Errorf("observation exit %d", out.ExitCode())
		}
		return []byte(out.Stdout()), nil
	}
	if err := vm.Prepare(ctx, guest, cfg, src, nil, vm.OpenCodeWork(cfg.Harnesses), false, progress.report); err != nil {
		sandboxdiagnostics.Fail(t, err, observeFailure)
	}
	must(`test -f "$HOME/gitlab-topic/README.md"`)
	if out, code := run(`git -C "$HOME/gitlab-topic" config --get-regexp '^credential\.'`); code != 1 || out != "" {
		t.Fatalf("automatic clone retained a general credential helper: exit %d, %s", code, out)
	}
	if upstream.gitReads.Load() == 0 {
		t.Fatal("initial HTTPS clone did not authenticate through the real TLS proxy")
	}
	if out, code := run("glab api user"); code == 0 || !strings.Contains(out, "401") {
		t.Fatalf("automatic clone also authorized GitLab API reads: exit %d, %s", code, out)
	}
	if upstream.apiReads.Load() != 0 {
		t.Fatal("API credential was substituted without an explicit service grant")
	}
	requireGitLabTokenAbsent(t, must, progress.output(), logDir)
	must(`printf retained > "$HOME/gitlab-topic/retained-marker"`)
	// Restart the same working disk with an explicit API grant. This is also
	// the real manager's add-grant path: it must install the env-reading helper
	// without recloning or writing a glab login/config file.
	cfg.Secrets.Services = []string{"gitlab"}
	service := selected.Services["gitlab"].Static
	_, replacement, apiGrant, err := vm.ProjectCloneSecrets(cfg, gitlabSmokeToken, service)
	if err != nil || apiGrant == nil || replacement.Placeholder() == vm.GuestGitLabTokenPlaceholder {
		t.Fatalf("explicit API authority: %v", err)
	}
	if err := manager.SoftReset(ctx, gitlabSmokeTopic, 1, cfg, checkout, nil, replacement, apiGrant, nil, protocol.SandboxLogInfo, progress.report); err != nil {
		t.Fatal(err)
	}
	guest, err = manager.Sandbox(gitlabSmokeTopic, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := vm.ConfigureGrantHelper(ctx, guest, vm.Source{RepoURL: repoURL, WorkDir: "gitlab-topic", TokenEnv: "GITLAB_TOKEN"}); err != nil {
		t.Fatal(err)
	}
	must(`test "$(cat "$HOME/gitlab-topic/retained-marker")" = retained`)
	if got := must("glab api user"); !strings.Contains(got, `"username":"fixture"`) {
		t.Fatalf("real glab API read did not reach the selected deployment: %s", got)
	}
	if upstream.apiReads.Load() == 0 {
		t.Fatal("explicit API grant did not substitute the project PAT")
	}
	must(`cd "$HOME/gitlab-topic" && GIT_TERMINAL_PROMPT=0 git ls-remote origin HEAD && git fetch origin`)
	beforeClone := upstream.gitReads.Load()
	must(`cd "$HOME" && glab repo clone ` + gitlabSmokeNamespace + ` gitlab-related && test -f gitlab-related/README.md`)
	if got := must(`git -C "$HOME/gitlab-related" remote get-url origin`); got != source.HTTPSCloneURL {
		t.Fatalf("glab did not honor the guest's HTTPS Git protocol: %q", got)
	}
	if upstream.gitReads.Load() <= beforeClone {
		t.Fatal("glab repo clone did not acquire another real HTTPS working copy")
	}
	if helper := must("git config --global --get-regexp '^credential\\.'"); !strings.Contains(helper, `"$GITLAB_TOKEN"`) || strings.Contains(helper, replacement.Placeholder()) {
		t.Fatal("GitLab helper does not read the separate API placeholder from the environment")
	}
	// A forged hostname points at the same allowed host IP, whose certificate
	// covers both names. IP-level host access may reach it, but the hostname-
	// bound credential must never be substituted for that request.
	wrongURL := "https://" + net.JoinHostPort(gitlabWrongHost, parsed.Port()) + gitlabSmokePrefix + "/api/v4/user"
	command := `ip=$(python3 -c 'import socket; print(socket.gethostbyname("` + vm.RuntimeHostAlias + `"))'); curl --fail --silent --show-error --max-time 15 --resolve '` + gitlabWrongHost + `:` + parsed.Port() + `:'"$ip" -H "PRIVATE-TOKEN: $GITLAB_TOKEN" '` + wrongURL + `'`
	if out, code := run(command); code == 0 {
		t.Fatalf("wrong-host GitLab credential request succeeded: %s", out)
	}
	if upstream.wrongHostCredentials.Load() != 0 {
		t.Fatal("the runtime substituted a project credential for another hostname")
	}
	requireGitLabTokenAbsent(t, must, progress.output(), logDir)
	// Last: target a separate, deliberately invalid store with real OpenCode.
	// No failed preparation is retried; the guest is deleted after observation.
	t.Run("initializer-failure-diagnostics", func(t *testing.T) {
		const invalidStore = "/tmp/diagnostic-invalid-opencode-store"
		setup, err := guest.Shell(ctx, "mkdir "+invalidStore+" && opencode service set env OPENCODE_DB "+invalidStore)
		if err != nil || setup.ExitCode() != 0 {
			t.Fatal("could not configure the private invalid store fixture")
		}
		failed := vm.Prepare(ctx, guest, cfg, src, nil, vm.OpenCodeWork(cfg.Harnesses), false, nil)
		if failed == nil {
			t.Fatal("native initialization accepted a directory as its store")
		}
		for _, detail := range []string{"create OpenCode guest store", "api get /api/info --standalone", "exit status 1", "unable to open database file"} {
			if !strings.Contains(failed.Error(), detail) {
				t.Fatalf("native store failure omitted %q: %v", detail, failed)
			}
		}
		report, err := sandboxdiagnostics.Collect(observeFailure)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("OpenCode original store failure: %v", failed)
		t.Logf("OpenCode failure expected-path diagnostics: %+v", report)
	})
}

type gitlabTLSUpstream struct {
	instance             string
	caFile               string
	gitReads             atomic.Int64
	apiReads             atomic.Int64
	wrongHostReads       atomic.Int64
	wrongHostCredentials atomic.Int64
}

// This checks the upstream fixture independently; TestGitLabSmoke remains the
// required real-VM proof of credential substitution and guest isolation.
func TestGitLabSmokeTLSUpstreamRequiresRealProjectCredential(t *testing.T) {
	upstream := serveGitLabTLS(t, gitRepo(t))
	ca, err := os.ReadFile(upstream.caFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("fixture trust root is not a PEM certificate")
	}
	instance, err := url.Parse(upstream.instance)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		// Fixture authority: no test request can dial an external destination.
		if err != nil || (host != vm.RuntimeHostAlias && host != gitlabWrongHost) || port != instance.Port() {
			return nil, fmt.Errorf("unexpected fixture authority %q", address)
		}
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
	}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	for _, token := range []string{vm.GuestGitLabTokenPlaceholder, gitlabSmokeToken} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, upstream.instance+"/api/v4/user", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("PRIVATE-TOKEN", token)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
		want := http.StatusUnauthorized
		if token == gitlabSmokeToken {
			want = http.StatusOK
		}
		if response.StatusCode != want {
			t.Fatalf("TLS metadata credential status = %d, want %d", response.StatusCode, want)
		}
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, upstream.instance+"/"+gitlabSmokeNamespace+".git/info/refs?service=git-upload-pack", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.SetBasicAuth("x-access-token", gitlabSmokeToken)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	advertisement, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if closeErr := response.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(advertisement), "# service=git-upload-pack") || upstream.gitReads.Load() != 1 {
		t.Fatalf("real Git smart-HTTP advertisement: status %d, %v", response.StatusCode, err)
	}
	wrong := *instance
	wrong.Host = net.JoinHostPort(gitlabWrongHost, instance.Port())
	wrong.Path += "/api/v4/user"
	request, err = http.NewRequestWithContext(t.Context(), http.MethodGet, wrong.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err = client.Do(request)
	if err != nil {
		t.Fatalf("wrong-host TLS precondition failed before policy: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusForbidden || upstream.wrongHostReads.Load() != 1 {
		t.Fatal("wrong-host TLS fixture cannot distinguish upstream reachability from proxy policy")
	}
}

func serveGitLabTLS(t *testing.T, repo string) *gitlabTLSUpstream {
	t.Helper()
	fixture := &gitlabTLSUpstream{}
	git := repositoryHTTP(t, repo, gitlabSmokeToken)
	certificate, ca := smokeTLSCertificate(t, vm.RuntimeHostAlias, gitlabWrongHost)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil || host != vm.RuntimeHostAlias {
			fixture.wrongHostReads.Add(1)
			if r.Header.Get("PRIVATE-TOKEN") == gitlabSmokeToken {
				fixture.wrongHostCredentials.Add(1)
			}
			http.Error(w, "unexpected hostname", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, gitlabSmokePrefix+"/api/v4/") {
			if r.Method != http.MethodGet {
				t.Errorf("read-only fixture received %s %s", r.Method, r.URL)
				http.Error(w, "read only", http.StatusMethodNotAllowed)
				return
			}
			if r.Header.Get("PRIVATE-TOKEN") != gitlabSmokeToken {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			fixture.apiReads.Add(1)
			w.Header().Set("Content-Type", "application/json")
			type metadata struct {
				ID        int64  `json:"id"`
				Username  string `json:"username,omitempty"`
				Path      string `json:"path,omitempty"`
				Namespace string `json:"path_with_namespace,omitempty"`
				HTTPS     string `json:"http_url_to_repo,omitempty"`
				SSH       string `json:"ssh_url_to_repo,omitempty"`
				Branch    string `json:"default_branch,omitempty"`
				WebURL    string `json:"web_url,omitempty"`
			}
			var response metadata
			switch strings.TrimPrefix(r.URL.Path, gitlabSmokePrefix+"/api/v4/") {
			case "user":
				response = metadata{ID: 1, Username: "fixture"}
			case "projects/" + gitlabSmokeNamespace, "projects/17":
				response = metadata{ID: 17, Path: "Api", Namespace: gitlabSmokeNamespace, HTTPS: fixture.instance + "/" + gitlabSmokeNamespace + ".git", SSH: "ssh://git@ssh.gitlab.example:2222/" + gitlabSmokeNamespace + ".git", Branch: "main", WebURL: fixture.instance + "/" + gitlabSmokeNamespace}
			default:
				http.NotFound(w, r)
				return
			}
			if err := json.NewEncoder(w).Encode(response); err != nil {
				t.Error(err)
			}
			return
		}
		if strings.HasPrefix(r.URL.Path, gitlabSmokePrefix+"/"+gitlabSmokeNamespace+".git/") {
			if _, password, ok := r.BasicAuth(); ok && password == gitlabSmokeToken {
				fixture.gitReads.Add(1)
			}
			r.URL.Path = "/topic.git/" + strings.TrimPrefix(r.URL.Path, gitlabSmokePrefix+"/"+gitlabSmokeNamespace+".git/")
			git.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}}
	server.StartTLS()
	t.Cleanup(server.Close)
	port := server.Listener.Addr().(*net.TCPAddr).Port
	fixture.instance = "https://" + net.JoinHostPort(vm.RuntimeHostAlias, strconv.Itoa(port)) + gitlabSmokePrefix
	fixture.caFile = filepath.Join(t.TempDir(), "gitlab-upstream-ca.pem")
	if err := os.WriteFile(fixture.caFile, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func smokeTLSCertificate(t *testing.T, hosts ...string) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Smoke upstream CA"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(smokeBudget), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	// rustls correctly rejects a CA certificate presented as a server leaf.
	// Exercise the production verifier with a distinct, CA-signed end entity.
	certificate := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "Smoke upstream"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(smokeBudget), BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	for _, host := range hosts {
		if ip := net.ParseIP(host); ip != nil {
			certificate.IPAddresses = append(certificate.IPAddresses, ip)
		} else {
			certificate.DNSNames = append(certificate.DNSNames, host)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, certificate, ca, &leafKey.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	public := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), public...)
	pair, err := tls.X509KeyPair(chain, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}))
	if err != nil {
		t.Fatal(err)
	}
	return pair, public
}

func TestSmokeTLSCertificateUsesVerifiedServerLeaf(t *testing.T) {
	const host = "fixture.example"
	pair, ca := smokeTLSCertificate(t, host)
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if leaf.IsCA {
		t.Fatal("TLS server is presenting a CA certificate as an end entity")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("fixture CA is not readable")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: host}); err != nil {
		t.Fatalf("server certificate does not verify against the fixture CA: %v", err)
	}
}

// Scan using a digest, never the PAT itself: even the proof command must not put
// a real credential in guest argv, environment, files or diagnostic output.
func requireGitLabTokenAbsent(t *testing.T, must func(string) string, progress, logDir string) {
	t.Helper()
	script := fmt.Sprintf(`python3 - <<'PY'
import glob, hashlib, os, stat
expected = %q
width = %d
def inspect(path):
    with open(path, 'rb') as source:
        tail = b''
        while True:
            chunk = source.read(1024 * 1024)
            if not chunk:
                break
            data = tail + chunk
            start = data.find(b'glpat-')
            while start >= 0:
                if hashlib.sha256(data[start:start + width]).hexdigest() == expected:
                    raise SystemExit('credential leak in ' + path)
                start = data.find(b'glpat-', start + 1)
            tail = data[-width:]
for root in ['/root', '/home', '/etc', '/var', '/opt']:
    for directory, _, files in os.walk(root):
        for name in files:
            path = os.path.join(directory, name)
            if stat.S_ISREG(os.stat(path, follow_symlinks=False).st_mode):
                inspect(path)
for path in glob.glob('/proc/[0-9]*/environ') + glob.glob('/proc/[0-9]*/cmdline'):
    try:
        inspect(path)
    except (FileNotFoundError, ProcessLookupError):
        # Process exit during a /proc scan is not a retained credential file.
        pass
print('no credential leaks')
PY`, fmt.Sprintf("%x", sha256.Sum256([]byte(gitlabSmokeToken))), len(gitlabSmokeToken))
	if got := must(script); got != "no credential leaks" {
		t.Fatalf("guest leak scan did not finish: %s", got)
	}
	if strings.Contains(progress, gitlabSmokeToken) {
		t.Fatal("GitLab project PAT appeared in preparation or restart output")
	}
	entries := 0
	if err := filepath.WalkDir(logDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		entries++
		if strings.Contains(string(content), gitlabSmokeToken) {
			return fmt.Errorf("GitLab project PAT appeared in runtime log %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if entries == 0 {
		t.Fatal("runtime log precondition failed: no files were inspected")
	}
}
