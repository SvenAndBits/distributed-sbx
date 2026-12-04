package sshproof

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"golang.org/x/crypto/ssh"
)

const ModuleContents = "output \"proof\" { value = \"private-module-over-ssh\" }\n"

// ModuleRepository creates provider-free module content and returns the exact
// commit used by both process and VM Terraform tests.
func ModuleRepository(t *testing.T, ctx context.Context) (string, string) {
	t.Helper()
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "main.tf"), []byte(ModuleContents), 0o600); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = directory
		cmd.Env = append(processEnvironment(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("module fixture git: %v\n%s", err, output)
		}
		return strings.TrimSpace(string(output))
	}
	git("init", "-q", "--initial-branch=main")
	git("add", "main.tf")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "-c", "commit.gpgsign=false", "commit", "-qm", "private module")
	return directory, git("rev-parse", "HEAD")
}

// Repository serves authenticated Git pack protocols for one repository. Git
// itself generates the pack protocol; this is not an HTTP or canned-data clone.
type Repository struct {
	Address         string
	KnownHost       string
	mu              sync.Mutex
	connections     map[net.Conn]struct{}
	workers         sync.WaitGroup
	stopping        bool
	connectionsSeen atomic.Uint64
	authenticated   atomic.Uint64
	uploads         atomic.Uint64
	offers          atomic.Uint64
}

type RepositoryObservations struct{ Connections, Authenticated, Uploads, Offers uint64 }

// Only byte counts are retained: encrypted SSH traffic and authentication
// payloads never enter fixture diagnostics.
type handshakeConnection struct {
	net.Conn
	read    atomic.Uint64
	written atomic.Uint64
}

func (c *handshakeConnection) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(uint64(n))
	return n, err //nolint:wrapcheck // retain net.Conn error and EOF semantics
}

func (c *handshakeConnection) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.written.Add(uint64(n))
	return n, err //nolint:wrapcheck // retain net.Conn error and EOF semantics
}

func (r *Repository) Observations() RepositoryObservations {
	return RepositoryObservations{r.connectionsSeen.Load(), r.authenticated.Load(), r.uploads.Load(), r.offers.Load()}
}

func ServeRepository(t *testing.T, ctx context.Context, directory string, allowed []ssh.PublicKey) *Repository {
	t.Helper()
	return serveRepository(t, ctx, directory, allowed, false, "/module.git", false)
}

// ServeNamedRepository serves the real Git pack protocols at a namespace path.
// A writable fixture must use a disposable bare repository; no provider writes
// or API credentials are involved.
func ServeNamedRepository(t *testing.T, ctx context.Context, directory string, allowed []ssh.PublicKey, repositoryPath string, writable bool) *Repository {
	t.Helper()
	if !strings.HasPrefix(repositoryPath, "/") || strings.ContainsAny(repositoryPath, "'\"\n\r\x00") {
		t.Fatal("repository fixture requires an absolute path without shell syntax")
	}
	return serveRepository(t, ctx, directory, allowed, false, repositoryPath, writable)
}

// ServeGuestRepository listens on IPv4 loopback. The guest's network configuration
// must map this port explicitly so both host-alias address families reach it.
func ServeGuestRepository(t *testing.T, ctx context.Context, directory string, allowed []ssh.PublicKey) *Repository {
	t.Helper()
	return serveRepository(t, ctx, directory, allowed, true, "/module.git", false)
}

func serveRepository(t *testing.T, ctx context.Context, directory string, allowed []ssh.PublicKey, guest bool, repositoryPath string, writable bool) *Repository {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	r := &Repository{connections: make(map[net.Conn]struct{})}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, offered ssh.PublicKey) (*ssh.Permissions, error) {
		r.offers.Add(1)
		for _, key := range allowed {
			if bytes.Equal(key.Marshal(), offered.Marshal()) {
				return &ssh.Permissions{}, nil
			}
		}
		return nil, errors.New("private module requires its imported authentication identity")
	}}
	config.AddHostKey(host)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.Address = listener.Addr().String()
	address := listener.Addr().(*net.TCPAddr)
	listeners := []net.Listener{listener}
	if guest {
		r.Address = fmt.Sprintf("%s:%d", vm.RuntimeHostAlias, address.Port)
	}
	hostname, _, err := net.SplitHostPort(r.Address)
	if err != nil {
		t.Fatal(err)
	}
	r.KnownHost = fmt.Sprintf("[%s]:%d %s", hostname, address.Port, ssh.MarshalAuthorizedKey(host.PublicKey()))
	for _, listener := range listeners {
		r.workers.Add(1)
		go func() {
			defer r.workers.Done()
			for {
				connection, err := listener.Accept()
				if errors.Is(err, net.ErrClosed) {
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				r.mu.Lock()
				if r.stopping {
					r.mu.Unlock()
					if err := connection.Close(); err != nil {
						t.Error(err)
					}
					return
				}
				r.connections[connection] = struct{}{}
				connectionID := r.connectionsSeen.Add(1)
				acceptedAt := time.Now()
				t.Logf("SSH repository connection %d accepted", connectionID)
				r.mu.Unlock()
				r.workers.Add(1)
				go func() {
					defer r.workers.Done()
					defer func() {
						r.mu.Lock()
						delete(r.connections, connection)
						r.mu.Unlock()
						if err := connection.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
							t.Error(err)
						}
					}()
					if err := connection.SetDeadline(time.Now().Add(Timeout)); err != nil {
						t.Error(err)
						return
					}
					observed := &handshakeConnection{Conn: connection}
					connectionConfig := *config
					var offers atomic.Uint64
					connectionConfig.PreAuthConnCallback = func(ssh.ServerPreAuthConn) {
						t.Logf("SSH repository connection %d reached user authentication after %s", connectionID, time.Since(acceptedAt))
					}
					connectionConfig.PublicKeyCallback = func(metadata ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
						offers.Add(1)
						return config.PublicKeyCallback(metadata, key)
					}
					connectionConfig.AuthLogCallback = func(_ ssh.ConnMetadata, method string, err error) {
						t.Logf("SSH repository connection %d authentication method %s after %s: %v", connectionID, method, time.Since(acceptedAt), err)
					}
					server, channels, requests, err := ssh.NewServerConn(observed, &connectionConfig)
					// Negative controls intentionally fail authentication/host trust.
					if err != nil {
						t.Logf("SSH repository connection %d handshake failed after %s (received=%d sent=%d offers=%d): %v", connectionID, time.Since(acceptedAt), observed.read.Load(), observed.written.Load(), offers.Load(), err)
						return
					}
					r.authenticated.Add(1)
					t.Logf("SSH repository connection %d authenticated after %s", connectionID, time.Since(acceptedAt))
					defer func() {
						if err := server.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
							t.Error(err)
						}
					}()
					go ssh.DiscardRequests(requests)
					for incoming := range channels {
						if incoming.ChannelType() != "session" {
							if err := incoming.Reject(ssh.UnknownChannelType, "session required"); err != nil {
								t.Error(err)
							}
							continue
						}
						channel, requests, err := incoming.Accept()
						if err != nil {
							t.Error(err)
							return
						}
						var inputCopied chan error
						for request := range requests {
							var command struct{ Command string }
							service := ""
							if request.Type == "exec" && ssh.Unmarshal(request.Payload, &command) == nil {
								if command.Command == "git-upload-pack '"+repositoryPath+"'" {
									service = "upload-pack"
								} else if writable && command.Command == "git-receive-pack '"+repositoryPath+"'" {
									service = "receive-pack"
								}
							}
							accepted := service != ""
							if err := request.Reply(accepted, nil); err != nil {
								t.Error(err)
								break
							}
							if !accepted {
								continue
							}
							cmd := exec.CommandContext(ctx, "git", service, directory)
							if service == "upload-pack" {
								r.uploads.Add(1)
							}
							t.Logf("SSH repository connection %d starts %s after %s", connectionID, service, time.Since(acceptedAt))
							cmd.Env = append(processEnvironment(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
							cmd.Stdout, cmd.Stderr = channel, channel.Stderr()
							// Git can finish after a protocol flush while SSH input stays
							// open awaiting exit-status. Let Wait observe the child exit
							// without waiting for os/exec's implicit stdin-copy goroutine.
							stdin, err := cmd.StdinPipe()
							if err != nil {
								t.Error(err)
								break
							}
							if err := cmd.Start(); err != nil {
								t.Error(err)
								if closeErr := stdin.Close(); closeErr != nil {
									t.Error(closeErr)
								}
								break
							}
							inputCopied = make(chan error, 1)
							go func() {
								_, copyErr := io.Copy(stdin, channel)
								closeErr := stdin.Close()
								// Wait closes the child's input at exit. A writer racing
								// that close may observe either a closed file or EPIPE.
								if errors.Is(copyErr, os.ErrClosed) || errors.Is(copyErr, syscall.EPIPE) {
									copyErr = nil
								}
								if errors.Is(closeErr, os.ErrClosed) {
									closeErr = nil
								}
								inputCopied <- errors.Join(copyErr, closeErr)
							}()
							status := uint32(0)
							if err := cmd.Wait(); err != nil {
								t.Logf("SSH repository connection %d %s failed after %s: %v", connectionID, service, time.Since(acceptedAt), err)
								status = 1
							}
							t.Logf("SSH repository connection %d %s finished after %s with status %d", connectionID, service, time.Since(acceptedAt), status)
							if _, err := channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status})); err != nil {
								t.Error(err)
							}
							break
						}
						if err := channel.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
							t.Error(err)
						}
						if inputCopied != nil {
							if err := <-inputCopied; err != nil {
								t.Error(err)
							}
						}
					}
				}()
			}
		}()
	}
	t.Cleanup(func() {
		r.mu.Lock()
		r.stopping = true
		r.mu.Unlock()
		for _, listener := range listeners {
			if err := listener.Close(); err != nil {
				t.Error(err)
			}
		}
		r.mu.Lock()
		for conn := range r.connections {
			if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				t.Error(err)
			}
		}
		r.mu.Unlock()
		r.workers.Wait()
	})
	return r
}
