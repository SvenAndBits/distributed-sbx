package vaultexec

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

// Options describes the command's ordinary process environment. Empty Dir inherits
// the working directory; nil Env inherits os.Environ. Signals are forwarded to the
// child's Unix process group. Context cancellation sends SIGTERM, then SIGKILL
// after the cleanup grace period if necessary. Run owns process-wide job control:
// a stopped child suspends the calling process until SIGCONT. Callers own custom
// readers/writers: input reads must unblock on completion and output writes must
// not block indefinitely. Use a dedicated process for an interactive invocation.
type Options struct {
	Args    []string
	Env     []string
	Dir     string
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	Signals <-chan os.Signal
}

// Run discovers the named live profile exactly once and pins its grant ID and
// approved account throughout this invocation, including every token refresh.
// A child failure is its exit code, not an error containing its command line.
func Run(ctx context.Context, client *Client, profile string, opts Options) (code int, err error) {
	// Defends callers of this package as well as the CLI argument parser.
	if len(opts.Args) == 0 || opts.Args[0] == "" {
		return 1, errors.New("exec requires a command")
	}
	grants, err := client.Profiles(ctx)
	if err != nil {
		return 1, err
	}
	var selected vault.Grant
	for _, grant := range grants {
		if grant.Name == profile {
			selected = grant
			break
		}
	}
	// Defends the caller's identity choice: no default or alternate profile.
	if selected.ID == "" {
		return 1, errors.New("profile is not currently granted to this topic; use distributed-vault list")
	}
	dir, err := os.MkdirTemp("", "distributed-vault-")
	if err != nil {
		return 1, fmt.Errorf("create invocation directory: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	absoluteDir, err := filepath.Abs(dir)
	if err != nil {
		return 1, fmt.Errorf("resolve invocation directory: %w", err)
	}
	dir = absoluteDir
	capability := make([]byte, 32)
	if _, err := rand.Read(capability); err != nil {
		return 1, fmt.Errorf("create invocation capability: %w", err)
	}
	subject := hex.EncodeToString(capability)
	subjectFile := filepath.Join(dir, "subject")
	if err := os.WriteFile(subjectFile, []byte(subject), 0o600); err != nil {
		return 1, fmt.Errorf("write invocation capability: %w", err)
	}
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return 1, fmt.Errorf("listen for invocation credential exchange: %w", err)
	}
	endpoint := "http://" + listener.Addr().String()
	const audience = "urn:distributed:vault:exec"
	adc, err := gcp.ADCConfig(endpoint+"/token", endpoint+"/introspect", audience, subjectFile)
	if err != nil {
		return 1, errors.Join(err, listener.Close())
	}
	adcFile, cloudConfig := filepath.Join(dir, "adc.json"), filepath.Join(dir, "gcloud")
	if err := os.WriteFile(adcFile, adc, 0o600); err != nil {
		return 1, errors.Join(fmt.Errorf("write invocation ADC: %w", err), listener.Close())
	}
	if err := os.Mkdir(cloudConfig, 0o700); err != nil {
		return 1, errors.Join(fmt.Errorf("create invocation gcloud directory: %w", err), listener.Close())
	}
	exchange := &gcp.Exchange{
		Audience: audience, Subject: subject, Account: selected.GCP.ServiceAccount,
		Source: func(ctx context.Context) (gcp.Token, error) { return client.Token(ctx, selected.ID) },
	}
	mux := http.NewServeMux()
	mux.Handle("/token", exchange)
	mux.HandleFunc("/introspect", exchange.Introspect)
	// The process lifetime, including authorized graceful cleanup, owns this
	// server. A termination request must not revoke the child's cleanup credentials.
	serverCtx, cancelServer := context.WithCancel(context.WithoutCancel(ctx))
	server := &http.Server{
		Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second,
		BaseContext: func(net.Listener) context.Context { return serverCtx },
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	defer func() {
		cancelServer()
		closeErr := server.Close()
		serveErr := <-served
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
		err = errors.Join(err, closeErr, serveErr)
	}()
	if opts.Env == nil {
		opts.Env = os.Environ()
	}
	opts.Env = commandEnvironment(opts.Env, adcFile, cloudConfig, selected.GCP.DefaultProject)
	return runCommand(ctx, opts)
}
