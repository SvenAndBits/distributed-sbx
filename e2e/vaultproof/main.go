// vaultproof exercises the credential adapter with real gcloud and real Google
// impersonation. It never prints tokens or reads service-account key files.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "wait-for-expiry" {
		if err := waitForExpiry(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	project := flag.String("project", "", "GCP test project ID")
	a := flag.String("account-a", "", "first service account to impersonate")
	b := flag.String("account-b", "", "second service account to impersonate")
	repository := flag.String("repository", "", "private Artifact Registry repository, host/project/repository")
	lifetime := flag.Duration("lifetime", 60*time.Second, "real Google token lifetime for expiry proof")
	mode := flag.String("mode", "gcloud", "proof to run: gcloud or terraform")
	bucket := flag.String("bucket", "", "dedicated GCS state bucket for the Terraform proof")
	flag.Parse()
	if *project == "" || *a == "" || *b == "" || *a == *b || *repository == "" {
		return errors.New("proof requires project, two distinct accounts and a private repository")
	}
	if (*mode != "gcloud" && *mode != "terraform") || (*mode == "terraform" && *bucket == "") {
		return errors.New("mode must be gcloud or terraform; terraform requires a dedicated bucket")
	}
	const proofDeadline = 10 * time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), proofDeadline)
	defer cancel()
	operator, err := exec.CommandContext(ctx, "gcloud", "auth", "print-access-token").Output()
	if err != nil {
		return errors.New("operator gcloud login could not provide an access token")
	}
	httpClient := &http.Client{Timeout: 30 * time.Second}
	client := gcp.Client{HTTP: httpClient}
	root, err := os.MkdirTemp("", "distributed-vault-proof-")
	if err != nil {
		return fmt.Errorf("create proof directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	home := filepath.Join(root, "guest-home")
	// Both commands share one guest HOME containing a competing ADC file. The
	// explicit per-command config must win; no operator credential is copied.
	wellKnown := filepath.Join(home, ".config", "gcloud")
	if err := os.MkdirAll(wellKnown, 0o700); err != nil {
		return fmt.Errorf("create guest ADC fixture: %w", err)
	}
	if err := os.WriteFile(filepath.Join(wellKnown, "application_default_credentials.json"), []byte(`{"type":"must-not-be-selected"}`), 0o600); err != nil {
		return fmt.Errorf("write competing ADC fixture: %w", err)
	}

	var sources []*source
	var environments [][]string
	for index, account := range []string{*a, *b} {
		s := &source{client: client, operator: strings.TrimSpace(string(operator)), account: account, lifetime: *lifetime}
		first, err := s.token(ctx)
		if err != nil {
			return fmt.Errorf("impersonate %s: %w", account, err)
		}
		fmt.Printf("Google impersonation succeeded: %s (expires %s)\n", account, first.ExpiresAt.Format(time.RFC3339))
		var listen net.ListenConfig
		listener, err := listen.Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			return fmt.Errorf("listen for profile credentials: %w", err)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /proof/expiry", func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			token := s.current
			s.waitGeneration = s.issued
			s.mu.Unlock()
			_ = json.NewEncoder(w).Encode(struct{ ExpiresAt time.Time }{token.ExpiresAt})
		})
		server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		served := make(chan error, 1)
		go func() { served <- server.Serve(listener) }()
		defer func() {
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := server.Shutdown(shutdown); err != nil {
				fmt.Fprintln(os.Stderr, "credential endpoint shutdown:", err)
			}
			if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintln(os.Stderr, "credential endpoint:", err)
			}
		}()
		config := filepath.Join(root, fmt.Sprintf("profile-%d", index))
		if err := os.Mkdir(config, 0o700); err != nil {
			return fmt.Errorf("create isolated profile home: %w", err)
		}
		sources = append(sources, s)
		env := credentialEnv(os.Environ(), home, config, "http://"+listener.Addr().String(), *project)
		secret := make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return fmt.Errorf("create invocation capability: %w", err)
		}
		subject := hex.EncodeToString(secret)
		s.mu.Lock()
		s.secrets = append(s.secrets, subject)
		s.mu.Unlock()
		audience := fmt.Sprintf("urn:distributed:vault-proof:profile:%d", index)
		exchange := &gcp.Exchange{Audience: audience, Subject: subject, Account: account, Source: s.token}
		mux.Handle("/exchange", exchange)
		mux.HandleFunc("/introspect", exchange.Introspect)
		subjectFile := filepath.Join(config, "subject")
		if err := os.WriteFile(subjectFile, []byte(subject), 0o600); err != nil {
			return fmt.Errorf("write invocation capability: %w", err)
		}
		adc, err := gcp.ADCConfig("http://"+listener.Addr().String()+"/exchange", "http://"+listener.Addr().String()+"/introspect", audience, subjectFile)
		if err != nil {
			return fmt.Errorf("create explicit ADC config: %w", err)
		}
		adcFile := filepath.Join(config, "adc.json")
		if err := os.WriteFile(adcFile, adc, 0o600); err != nil {
			return fmt.Errorf("write explicit ADC config: %w", err)
		}
		env = append(env, "GOOGLE_APPLICATION_CREDENTIALS="+adcFile, "CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE="+adcFile)
		environments = append(environments, env)
	}
	if *mode == "terraform" {
		return proveTerraform(ctx, root, *project, *bucket, *repository, sources, environments)
	}

	check := func() error {
		checkCtx, stop := context.WithCancel(ctx)
		defer stop()
		results := make(chan error, len(sources))
		for index, s := range sources {
			go func() { results <- checkGcloud(checkCtx, environments[index], s, *repository) }()
		}
		var failure error
		for range sources {
			if err := <-results; err != nil && failure == nil {
				failure = err
				stop()
			}
		}
		return failure
	}
	if err := check(); err != nil {
		return err
	}
	// This wait tests actual cloud expiry, not process readiness or a race.
	first, _ := sources[0].snapshot()
	expires := first.ExpiresAt
	for _, s := range sources[1:] {
		current, _ := s.snapshot()
		if current.ExpiresAt.After(expires) {
			expires = current.ExpiresAt
		}
	}
	const expiryMargin = 2 * time.Second
	timer := time.NewTimer(time.Until(expires.Add(expiryMargin)))
	defer timer.Stop()
	fmt.Println("Waiting for the original Google tokens to expire…")
	select {
	case <-timer.C:
	case <-ctx.Done():
		return fmt.Errorf("wait for Google credential expiry: %w", ctx.Err())
	}
	if err := check(); err != nil {
		return err
	}
	for _, s := range sources {
		_, issued := s.snapshot()
		if issued < 2 {
			return fmt.Errorf("%s did not renew its credential", s.account)
		}
	}
	fmt.Println("PASS: two simultaneous gcloud identities, private repository reads, and real Google-token renewal")
	return nil
}

type source struct {
	mu             sync.Mutex
	client         gcp.Client
	operator       string
	account        string
	lifetime       time.Duration
	current        gcp.Token
	issued         int
	waitGeneration int
	secrets        []string
}

func (s *source) token(ctx context.Context) (gcp.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	const refreshMargin = 5 * time.Second
	if s.current.ExpiresAt.After(time.Now().Add(refreshMargin)) {
		return s.current, nil
	}
	token, err := s.client.Impersonate(ctx, s.operator, s.account, s.lifetime)
	if err != nil {
		return gcp.Token{}, fmt.Errorf("obtain %s credential: %w", s.account, err)
	}
	s.current = token
	s.secrets = append(s.secrets, token.AccessToken)
	s.issued++
	return token, nil
}

func (s *source) snapshot() (gcp.Token, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current, s.issued
}

func (s *source) redacted(text string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	text = strings.ReplaceAll(text, s.operator, "[operator credential]")
	for _, secret := range s.secrets {
		text = strings.ReplaceAll(text, secret, "[derived credential]")
	}
	return text
}

func credentialEnv(parent []string, home, config, endpoint, project string) []string {
	var env []string
	for _, value := range parent {
		name, _, _ := strings.Cut(value, "=")
		// Only execution/network basics enter the fresh-guest fixture. In
		// particular, backend/provider overrides, emulators and TF_CLI_ARGS
		// must not let a cloud operation bypass the identity being proved.
		switch name {
		case "PATH", "TMPDIR", "TMP", "TEMP", "SSL_CERT_FILE", "SSL_CERT_DIR", "NIX_SSL_CERT_FILE",
			"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "LANG", "LC_ALL":
			env = append(env, value)
		}
	}
	return append(env, "HOME="+home, "CLOUDSDK_CONFIG="+config, "CLOUDSDK_CORE_PROJECT="+project,
		"GOOGLE_CLOUD_PROJECT="+project, "DISTRIBUTED_VAULT_PROOF_ENDPOINT="+endpoint,
		"CLOUDSDK_CORE_DISABLE_PROMPTS=1")
}

func checkGcloud(ctx context.Context, env []string, source *source, repository string) error {
	account := source.account
	command := exec.CommandContext(ctx, "gcloud", "auth", "print-access-token")
	command.Env = env
	output, err := command.Output()
	if err != nil {
		var exited *exec.ExitError
		if errors.As(err, &exited) {
			return fmt.Errorf("gcloud credential acquisition for %s: %s", account, source.redacted(string(exited.Stderr)))
		}
		return fmt.Errorf("run gcloud credential acquisition: %w", err)
	}
	// Match the actual IAM issuance for this account, without adding an email
	// scope merely for introspection. cloud-platform-only tokeninfo omits email.
	issued, _ := source.snapshot()
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(string(output))), []byte(issued.AccessToken)) != 1 {
		return fmt.Errorf("gcloud did not use the token Google issued for %s", account)
	}
	command = exec.CommandContext(ctx, "gcloud", "artifacts", "docker", "images", "list", repository, "--format=json")
	command.Env = env
	output, err = command.Output()
	if err != nil {
		return fmt.Errorf("gcloud private repository read failed for %s", account)
	}
	var images []json.RawMessage
	if json.Unmarshal(output, &images) != nil || len(images) == 0 {
		return fmt.Errorf("private repository returned no test images for %s", account)
	}
	fmt.Printf("gcloud identity and private repository read verified: %s (%d images)\n", account, len(images))
	return nil
}
