//go:build unix

package vaultexec

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

const fixtureBearer = "private-topic-vault-bearer"

func approvedProfile() vault.Grant {
	return vault.Grant{
		ID: "immutable-grant-1", Kind: vault.AgentGrant, Name: "deploy",
		GCP: vault.GCPIdentity{ServiceAccount: "deploy-agent@approved-project.iam.gserviceaccount.com", DefaultProject: "approved-project"},
	}
}

func fixtureClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fixtureBearer {
			t.Error("node did not receive the distinct vault bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(server.URL, fixtureBearer)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func writeProfiles(t *testing.T, w http.ResponseWriter, grant vault.Grant) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(struct {
		Profiles []vault.Grant `json:"profiles"`
	}{[]vault.Grant{grant}}); err != nil {
		t.Error(err)
	}
}

type adcDocument struct {
	Audience         string `json:"audience"`
	TokenURL         string `json:"token_url"`
	TokenInfoURL     string `json:"token_info_url"`
	CredentialSource struct {
		File string `json:"file"`
	} `json:"credential_source"`
}

type consumerReport struct {
	ADC      string `json:"adc"`
	Endpoint string `json:"endpoint"`
	Account  string `json:"account"`
	Home     string `json:"home"`
	Project  string `json:"project"`
	Ordinary string `json:"ordinary"`
}

func readADC(t *testing.T, path string) adcDocument {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var adc adcDocument
	if err := json.Unmarshal(data, &adc); err != nil {
		t.Fatal(err)
	}
	return adc
}

func localPost(t *testing.T, endpoint string, form url.Values, status int) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := res.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != status {
		t.Fatalf("local exchange status %d, want %d", res.StatusCode, status)
	}
	return data
}

func exchangeForm(adc adcDocument, subject string) url.Values {
	return url.Values{
		"grant_type": {gcp.ExchangeGrantType}, "subject_token_type": {gcp.AccessTokenType},
		"requested_token_type": {gcp.AccessTokenType}, "audience": {adc.Audience}, "subject_token": {subject},
	}
}

// This subprocess is an actual ADC consumer of the runtime's files and HTTP
// exchange. It exercises refresh without requiring a Google SDK or paid API.
func TestCredentialConsumer(t *testing.T) {
	if os.Getenv("VAULT_CREDENTIAL_CONSUMER") != "1" {
		return
	}
	path := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")
	adc := readADC(t, path)
	for file, mode := range map[string]os.FileMode{path: 0o600, adc.CredentialSource.File: 0o600, filepath.Dir(path): 0o700, os.Getenv("CLOUDSDK_CONFIG"): 0o700} {
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatal("invocation credentials have incorrect permissions")
		}
	}
	if os.Getenv("CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE") != path {
		t.Fatal("gcloud and ADC do not share explicit credentials")
	}
	for _, key := range []string{"GOOGLE_CREDENTIALS", "GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_IMPERSONATE_SERVICE_ACCOUNT", "GOOGLE_BACKEND_CREDENTIALS", "CLOUDSDK_AUTH_ACCESS_TOKEN", "CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT", "CLOUDSDK_ACTIVE_CONFIG_NAME", "CLOUDSDK_CORE_ACCOUNT"} {
		if _, exists := os.LookupEnv(key); exists {
			t.Fatalf("inherited override survived: %s", key)
		}
	}
	subject, err := os.ReadFile(adc.CredentialSource.File)
	if err != nil {
		t.Fatal(err)
	}
	var account string
	for range 2 {
		body := localPost(t, adc.TokenURL, exchangeForm(adc, string(subject)), http.StatusOK)
		var token struct {
			AccessToken string `json:"access_token"`
		}
		if err := json.Unmarshal(body, &token); err != nil || token.AccessToken == "" {
			t.Fatal("exchange did not issue credentials")
		}
		info := localPost(t, adc.TokenInfoURL, url.Values{"token": {token.AccessToken}}, http.StatusOK)
		var identity struct {
			Active   bool   `json:"active"`
			Username string `json:"username"`
		}
		if err := json.Unmarshal(info, &identity); err != nil || !identity.Active {
			t.Fatal("issued token is not introspectable")
		}
		account = identity.Username
	}
	denied := localPost(t, adc.TokenURL, exchangeForm(adc, string(subject)), http.StatusServiceUnavailable)
	if bytes.Contains(denied, []byte("private")) {
		t.Fatal("refresh failure leaked a source secret")
	}
	if err := json.NewEncoder(os.Stdout).Encode(consumerReport{path, adc.TokenURL, account, os.Getenv("HOME"), os.Getenv("GOOGLE_CLOUD_PROJECT"), os.Getenv("ORDINARY_SETTING")}); err != nil {
		t.Fatal(err)
	}
	os.Exit(23)
}

func TestInvocationCredentialsRenewPinnedGrant(t *testing.T) {
	var listings, tokens atomic.Int32
	client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vault/profiles":
			grant := approvedProfile()
			if listings.Add(1) > 1 {
				grant.ID, grant.GCP.ServiceAccount = "replacement-grant", "another-agent@different-project.iam.gserviceaccount.com"
			}
			writeProfiles(t, w, grant)
		case "/vault/token":
			var request map[string]string
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			if r.Method != http.MethodPost || len(request) != 1 || request["grantId"] != approvedProfile().ID {
				t.Error("refresh changed grant or supplied caller authority")
			}
			if tokens.Add(1) == 3 {
				w.WriteHeader(http.StatusForbidden)
				if _, err := fmt.Fprint(w, `{"error":"private operator refresh credential"}`); err != nil {
					t.Error(err)
				}
				return
			}
			if err := json.NewEncoder(w).Encode(gcp.Token{AccessToken: "private-google-token", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
				t.Error(err)
			}
		default:
			t.Error("unexpected node route")
			w.WriteHeader(http.StatusNotFound)
		}
	})
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	// StartProcess passes envp verbatim, and Go's getenv reads the first entry.
	// Set fixture values before snapshotting the environment, rather than append
	// a second HOME and depend on exec.Cmd's last-entry-wins normalization.
	t.Setenv("HOME", home)
	t.Setenv("VAULT_CREDENTIAL_CONSUMER", "1")
	t.Setenv("ORDINARY_SETTING", "preserved")
	for _, key := range []string{"GOOGLE_CREDENTIALS", "GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_IMPERSONATE_SERVICE_ACCOUNT", "GOOGLE_BACKEND_CREDENTIALS", "CLOUDSDK_AUTH_ACCESS_TOKEN", "CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT", "CLOUDSDK_ACTIVE_CONFIG_NAME", "CLOUDSDK_CORE_ACCOUNT"} {
		t.Setenv(key, "private-inherited-override")
	}
	env := os.Environ()
	homes := 0
	for _, entry := range env {
		if strings.HasPrefix(entry, "HOME=") {
			homes++
			if entry != "HOME="+home {
				t.Fatal("fixture supplied the wrong HOME")
			}
		}
	}
	if homes != 1 {
		t.Fatalf("fixture must supply exactly one HOME, got %d", homes)
	}
	var stdout, stderr bytes.Buffer
	code, err := Run(t.Context(), client, "deploy", Options{Args: []string{executable, "-test.run=^TestCredentialConsumer$"}, Env: env, Stdout: &stdout, Stderr: &stderr})
	if err != nil || code != 23 {
		t.Fatalf("consumer code=%d err=%v stderr=%s stdout=%s", code, err, &stderr, &stdout)
	}
	if listings.Load() != 1 || tokens.Load() != 3 {
		t.Fatalf("node calls: listings=%d tokens=%d", listings.Load(), tokens.Load())
	}
	if strings.Contains(stdout.String()+stderr.String(), "private") {
		t.Fatal("command output leaked a credential")
	}
	var report consumerReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Account != approvedProfile().GCP.ServiceAccount || report.Project != "approved-project" || report.Home != home || report.Ordinary != "preserved" {
		t.Fatalf("selected metadata/environment not preserved: %+v", report)
	}
	assertCleaned(t, report.ADC, report.Endpoint)
}

func assertCleaned(t *testing.T, adc, endpoint string) {
	t.Helper()
	if _, err := os.Stat(filepath.Dir(adc)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invocation directory still exists: %v", err)
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(t.Context(), "tcp", u.Host)
	if err == nil {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
		t.Fatal("invocation endpoint still accepts connections")
	}
}

type runningShell struct {
	input  *os.File
	output *bufio.Reader
	result *shellResult
	done   <-chan struct{}
}

type shellResult struct {
	code int
	err  error
}

func startShell(t *testing.T, ctx context.Context, client *Client, script, dir string, signals <-chan os.Signal) runningShell {
	t.Helper()
	stdin, input, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []*os.File{stdin, input} {
		t.Cleanup(func() {
			if err := file.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	output, stdout, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := output.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithCancel(ctx)
	result := new(shellResult)
	done := make(chan struct{})
	// A failed assertion can run cleanup while Run is still starting the child.
	// Cancel and join before closing any descriptors inherited by that child.
	t.Cleanup(func() {
		cancel()
		<-done
	})
	go func() {
		code, err := Run(ctx, client, "deploy", Options{
			Args: []string{"bash", "-c", script}, Dir: dir,
			Stdin: stdin, Stdout: stdout, Stderr: stdout, Signals: signals,
		})
		*result = shellResult{code, errors.Join(err, stdout.Close())}
		close(done)
	}()
	if err := output.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return runningShell{input, bufio.NewReader(output), result, done}
}

func shellLine(t *testing.T, shell runningShell) string {
	t.Helper()
	line, err := shell.output.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(line, "\n")
}

func awaitShell(t *testing.T, shell runningShell, code int) {
	t.Helper()
	select {
	case <-shell.done:
		result := shell.result
		if result.err != nil || result.code != code {
			t.Fatalf("shell code=%d err=%v, want %d", result.code, result.err, code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("command did not terminate")
	}
}

func TestConcurrentInvocationIsolationAndStreams(t *testing.T) {
	client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/vault/profiles" {
			t.Error("wrong capability reached node token issuance")
		}
		writeProfiles(t, w, approvedProfile())
	})
	dir := t.TempDir()
	script := `printf '%s\n' "$GOOGLE_APPLICATION_CREDENTIALS"; read -r value; printf '%s:%s\n' "$PWD" "$value" >&2; exit 19`
	a := startShell(t, t.Context(), client, script, dir, nil)
	b := startShell(t, t.Context(), client, script, dir, nil)
	pathA, pathB := shellLine(t, a), shellLine(t, b)
	if pathA == pathB {
		t.Fatal("concurrent invocations shared a directory")
	}
	adcA, adcB := readADC(t, pathA), readADC(t, pathB)
	if adcA.TokenURL == adcB.TokenURL {
		t.Fatal("concurrent invocations shared an endpoint")
	}
	subjectA, err := os.ReadFile(adcA.CredentialSource.File)
	if err != nil {
		t.Fatal(err)
	}
	localPost(t, adcB.TokenURL, exchangeForm(adcB, string(subjectA)), http.StatusForbidden)
	for _, shell := range []runningShell{a, b} {
		if _, err := fmt.Fprintln(shell.input, "ordinary input"); err != nil {
			t.Fatal(err)
		}
		if line := shellLine(t, shell); line != dir+":ordinary input" {
			t.Fatalf("working directory/stdin/stderr changed: %q", line)
		}
		awaitShell(t, shell, 19)
	}
	assertCleaned(t, pathA, adcA.TokenURL)
	assertCleaned(t, pathB, adcB.TokenURL)
}

func TestCancellationAndSignalCleanup(t *testing.T) {
	for _, mode := range []string{"context", "signal", "escalation"} {
		t.Run(mode, func(t *testing.T) {
			client := fixtureClient(t, func(w http.ResponseWriter, _ *http.Request) { writeProfiles(t, w, approvedProfile()) })
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			signals := make(chan os.Signal, 1)
			script := `trap 'exit 42' TERM; trap 'exit 43' HUP`
			if mode == "escalation" {
				script = `trap '' TERM`
			}
			// A trapped signal arriving just before Bash's read(2) can remain
			// pending until input arrives; printing readiness does not close that
			// window. wait handles traps while a real child holds the input pipe.
			// The child shares the process group and inherits ignored TERM in the
			// escalation case, so that case still requires the kill deadline.
			script += `; exec 3<&0; bash -c 'read -r value' <&3 & printf '%s\n' "$GOOGLE_APPLICATION_CREDENTIALS"; wait`
			shell := startShell(t, ctx, client, script, "", signals)
			path := shellLine(t, shell)
			adc := readADC(t, path)
			code := 42
			if mode == "signal" {
				signals <- syscall.SIGHUP
				code = 43
			} else {
				cancel()
				if mode == "escalation" {
					code = 128 + int(syscall.SIGKILL)
				}
			}
			awaitShell(t, shell, code)
			assertCleaned(t, path, adc.TokenURL)
		})
	}
}

func TestCancellationCleansDescendantProcessGroup(t *testing.T) {
	client := fixtureClient(t, func(w http.ResponseWriter, _ *http.Request) { writeProfiles(t, w, approvedProfile()) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	script := `exec 3<&0; bash -c 'printf "descendant-ready\n"; read -r value' <&3 & trap 'exit 42' TERM; printf '%s\n' "$GOOGLE_APPLICATION_CREDENTIALS"; wait`
	shell := startShell(t, ctx, client, script, "", nil)
	first, second := shellLine(t, shell), shellLine(t, shell)
	path := first
	if first == "descendant-ready" {
		path = second
	} else if second != "descendant-ready" {
		t.Fatalf("descendant did not start: %q %q", first, second)
	}
	adc := readADC(t, path)
	cancel()
	awaitShell(t, shell, 42)
	// EOF proves that no descendant still holds the inherited output descriptor.
	if _, err := io.ReadAll(shell.output); err != nil {
		t.Fatalf("descendant output remained open after cancellation: %v", err)
	}
	assertCleaned(t, path, adc.TokenURL)
}

func TestStartFailureCleansInvocation(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	client := fixtureClient(t, func(w http.ResponseWriter, _ *http.Request) { writeProfiles(t, w, approvedProfile()) })
	code, err := Run(t.Context(), client, "deploy", Options{Args: []string{"/private-secret-command-that-does-not-exist"}})
	if code != 1 || err == nil || strings.Contains(err.Error(), "private-secret") {
		t.Fatalf("unsafe start failure: code=%d err=%v", code, err)
	}
	entries, err := os.ReadDir(os.Getenv("TMPDIR"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("start failure leaked credentials: entries=%d err=%v", len(entries), err)
	}
}

// This helper tests credential-service lifetime during a real termination
// handler, not SDK compatibility (covered by the separate live Google proof).
func TestGracefulCleanupProcess(t *testing.T) {
	if os.Getenv("VAULT_GRACEFUL_CLEANUP") != "1" {
		return
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM)
	path := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")
	adc := readADC(t, path)
	subject, err := os.ReadFile(adc.CredentialSource.File)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(os.Stdout, path); err != nil {
		t.Fatal(err)
	}
	<-signals
	localPost(t, adc.TokenURL, exchangeForm(adc, string(subject)), http.StatusOK)
	if _, err := fmt.Fprintln(os.Stdout, "cleanup-authorized"); err != nil {
		t.Fatal(err)
	}
	signal.Stop(signals)
	os.Exit(0)
}

func TestCredentialServiceSurvivesGracefulCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var tokens atomic.Int32
	client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/vault/profiles" {
			writeProfiles(t, w, approvedProfile())
			return
		}
		if r.URL.Path != "/vault/token" || ctx.Err() == nil {
			t.Error("credential request was not made during command termination")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var request struct {
			GrantID string `json:"grantId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.GrantID != approvedProfile().ID {
			t.Error("cleanup did not use the pinned grant")
		}
		tokens.Add(1)
		if err := json.NewEncoder(w).Encode(gcp.Token{AccessToken: "private-cleanup-token", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Error(err)
		}
	})
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := read.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := read.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	result := new(shellResult)
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
	})
	go func() {
		code, err := Run(ctx, client, "deploy", Options{
			Args: []string{executable, "-test.run=^TestGracefulCleanupProcess$"},
			Env:  append(os.Environ(), "VAULT_GRACEFUL_CLEANUP=1"), Stdout: write, Stderr: write,
		})
		*result = shellResult{code, errors.Join(err, write.Close())}
		close(done)
	}()
	shell := runningShell{output: bufio.NewReader(read), result: result, done: done}
	path := shellLine(t, shell)
	adc := readADC(t, path)
	cancel()
	if line := shellLine(t, shell); line != "cleanup-authorized" {
		t.Fatalf("cleanup credential request failed: %q", line)
	}
	awaitShell(t, shell, 0)
	if tokens.Load() != 1 {
		t.Fatalf("cleanup token requests = %d", tokens.Load())
	}
	assertCleaned(t, path, adc.TokenURL)
}

func TestDirectExitPrecedesDescendantStreamDrain(t *testing.T) {
	for _, capture := range []string{"buffer", "file"} {
		t.Run(capture, func(t *testing.T) {
			client := fixtureClient(t, func(w http.ResponseWriter, _ *http.Request) { writeProfiles(t, w, approvedProfile()) })
			stdin, input, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stdin.Close() }()
			defer func() { _ = input.Close() }()
			var buffer bytes.Buffer
			var writer io.Writer = &buffer
			var file *os.File
			if capture == "file" {
				file, err = os.CreateTemp(t.TempDir(), "captured-")
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = file.Close() }()
				writer = file
			}
			// The descendant inherits both output descriptors and an input pipe
			// held open by this test; only process-group cleanup can release it.
			script := `exec 3<&0; bash -c 'read -r value' <&3 & printf 'parent-output\n'; printf 'parent-error-output\n' >&2; exit 0`
			code, err := Run(t.Context(), client, "deploy", Options{Args: []string{"bash", "-c", script}, Stdin: stdin, Stdout: writer, Stderr: writer})
			if err != nil || code != 0 {
				t.Fatalf("successful child lost its status with %s capture: code=%d err=%v", capture, code, err)
			}
			output := buffer.String()
			if file != nil {
				data, err := os.ReadFile(file.Name())
				if err != nil {
					t.Fatal(err)
				}
				output = string(data)
			}
			if output != "parent-output\nparent-error-output\n" {
				t.Fatalf("buffered output was discarded: %q", output)
			}
		})
	}
}
