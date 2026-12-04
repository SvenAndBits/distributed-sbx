//go:build opencodev2

package vm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodecredentials"
)

const guestNativeFixtureBudget = 30 * time.Second

// A paid-provider boundary fixture sends only registered fake response values.
// The pinned native OpenAI refresh callback, not a test JWT parser, extracts the
// replacement accountID from access_token with an empty id_token fallback.
func TestOpenCodeGuestNativeProviderConsumesRegisteredJWTFirstAndReplacement(t *testing.T) {
	for _, refresh := range []bool{false, true} {
		name := "first"
		if refresh {
			name = "replacement"
		}
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			work := filepath.Join(home, "work")
			config := filepath.Join(home, "config", "opencode")
			if err := os.MkdirAll(work, 0o700); err != nil {
				t.Fatal(err)
			}
			database := createGuestNativeStore(t, home)
			initial, hostInitial := registeredJWTGuestSeed(t, "openai", "fixture-initial-account")
			replacement, hostReplacement := registeredJWTGuestSeed(t, "openai", "fixture-replacement-account")
			expected := initial
			wantRefreshes := 0
			if refresh {
				initial.Expires = 1
				expected = replacement
				wantRefreshes = 1
			} // Native refresh is required for replacement before provider activation.
			body, err := json.Marshal(OpenCodeGuestRequest{Seeds: []OpenCodeSeed{initial}, Configure: true})
			if err != nil {
				t.Fatal(err)
			}
			request, err := DecodeOpenCodeGuestRequest(bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if err := ApplyOpenCodeGuestRequest(t.Context(), database, config, request); err != nil {
				t.Fatal(err)
			}
			// This proof exercises the native built-in provider alone; the paired-package
			// installation and native HTTP config proof runs separately in this package.
			if err := os.WriteFile(filepath.Join(config, "opencode.json"), []byte(`{"providers":{"openai":{"settings":{"transport":"http"},"models":{"gpt-5.5":{"modelID":"gpt-5.5"}}}}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(work, "opencode.json"), []byte(`{"providers":{"openai":{"settings":{"transport":"http"}}}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			proof := filepath.Join(config, "jwt-proof")
			if err := os.Mkdir(proof, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(proof, "package.json"), []byte(`{"type":"module","exports":{".":"./index.js"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(proof, "index.js"), []byte(`import {Plugin,Rpc} from '@opencode/plugin';export default Plugin.define({id:'distributed.guest-jwt-proof',async setup(ctx){await ctx.rpc.register(Rpc.define({id:'distributed.guest-jwt-proof',methods:{resolve:{input:{type:'object',properties:{},additionalProperties:false},output:{type:'object',additionalProperties:true}}},events:{}}),{resolve:async()=>{const connection=await ctx.integration.connection.active('openai');if(!connection)throw new Error('No native OpenAI connection');const value=await ctx.integration.connection.resolve(connection);return {accountID:value.metadata?.accountID??null}}})}});`), 0o600); err != nil {
				t.Fatal(err)
			}
			projectConfig, err := json.Marshal(map[string]any{"plugins": []map[string]string{{"package": proof}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(work, "opencode.json"), projectConfig, 0o600); err != nil {
				t.Fatal(err)
			}
			proxy, trust, observed := guestNativeOAuthProxy(t, home, initial, replacement)
			address, client, announcement := startGuestNativeFixture(t, home, work, []string{"HTTPS_PROXY=" + proxy, "HTTP_PROXY=" + proxy, "NODE_EXTRA_CA_CERTS=" + trust})
			query := url.Values{"location[directory]": {work}}
			activation, err := http.NewRequestWithContext(t.Context(), http.MethodPost, address+"/api/rpc/distributed.guest-jwt-proof/resolve?"+query.Encode(), strings.NewReader(`{"input":{}}`))
			if err != nil {
				t.Fatal(err)
			}
			activation.SetBasicAuth("opencode", "guest-native-proof")
			activation.Header.Set("Content-Type", "application/json")
			activated, err := client.Do(activation)
			if err != nil {
				t.Fatal("native JWT resolver activation failed")
			}
			activationBody, readErr := io.ReadAll(io.LimitReader(activated.Body, 1<<20))
			closeErr := activated.Body.Close()
			if readErr != nil || closeErr != nil {
				t.Fatal("read native JWT resolver response failed")
			}
			if activated.StatusCode != http.StatusOK {
				problem := string(activationBody)
				for _, value := range []string{initial.Access, initial.Refresh, replacement.Access, replacement.Refresh, hostInitial.Access, hostInitial.Refresh, hostReplacement.Access, hostReplacement.Refresh} {
					problem = strings.ReplaceAll(problem, value, "[redacted]")
				}
				t.Fatalf("native JWT resolver returned HTTP %d; %s; %s", activated.StatusCode, observed.summary(), problem)
			}
			var decoded struct {
				Output struct {
					AccountID string `json:"accountID"`
				}
			}
			expectedAccount := "fixture-initial-account"
			if refresh {
				expectedAccount = "fixture-replacement-account"
			}
			if json.Unmarshal(activationBody, &decoded) != nil || decoded.Output.AccountID != expectedAccount {
				t.Fatal("native JWT resolver did not use the registered account metadata")
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address+"/api/provider/openai?"+query.Encode(), nil)
			if err != nil {
				t.Fatal(err)
			}
			req.SetBasicAuth("opencode", "guest-native-proof")
			response, err := client.Do(req)
			if err != nil {
				t.Fatal("native provider activation failed")
			}
			result, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20))
			closeErr = response.Body.Close()
			if readErr != nil || closeErr != nil {
				t.Fatal("read native provider response failed")
			}
			if response.StatusCode != http.StatusOK {
				t.Fatalf("native provider activation returned HTTP %d", response.StatusCode)
			}
			var provider struct {
				Data struct {
					Headers  map[string]string
					Settings map[string]any
				}
			}
			if json.Unmarshal(result, &provider) != nil {
				t.Fatal("decode native provider response failed")
			}
			if provider.Data.Headers["chatgpt-account-id"] != expectedAccount {
				t.Fatal("native provider did not use the JWT account metadata")
			}
			if provider.Data.Settings["transport"] != "http" {
				t.Fatal("native provider did not retain HTTP transport")
			}
			if err := observed.validate(wantRefreshes); err != nil {
				t.Fatal(err)
			}
			store, err := opencodecredentials.Open(t.Context(), database, opencodecredentials.ReadOnly)
			if err != nil {
				t.Fatal(err)
			}
			selected, readErr := store.Active(t.Context(), "openai")
			closeErr = store.Close()
			if readErr != nil || closeErr != nil {
				t.Fatal("read refreshed native credential failed")
			}
			value, err := selected.Value.OAuth()
			if err != nil {
				t.Fatal(err)
			}
			if value.Access != expected.Access || value.Refresh != expected.Refresh {
				t.Fatal("native provider did not retain registered sentinels")
			}
			var metadata struct {
				AccountID string `json:"accountID"`
			}
			if json.Unmarshal(value.Metadata, &metadata) != nil || metadata.AccountID != expectedAccount {
				t.Fatal("native credential did not retain JWT account metadata")
			}
			for _, host := range []oauthgrant.Grant{hostInitial, hostReplacement} {
				for _, guestData := range []string{string(body), string(result), selected.Value.Raw(), announcement.text()} {
					if strings.Contains(guestData, host.Access) || strings.Contains(guestData, host.Refresh) {
						t.Fatal("host fixture credential reached guest data or native output")
					}
				}
			}
		})
	}
}

// createGuestNativeStore has the pinned OpenCode create and migrate its store,
// as a new guest root does before seeding, and validates it as the helper does.
func createGuestNativeStore(t *testing.T, home string) string {
	t.Helper()
	binary, err := filepath.Abs(os.Getenv("OPENCODE_V2_BINARY"))
	if err != nil || os.Getenv("OPENCODE_V2_BINARY") == "" {
		t.Fatal("OPENCODE_V2_BINARY must name the pinned standalone CLI; run make opencode-v2-proof")
	}
	cmd := exec.CommandContext(t.Context(), binary, "auth", "list", "--standalone")
	cmd.Dir = home
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_DATA_HOME=" + filepath.Join(home, "data"), "XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "XDG_STATE_HOME=" + filepath.Join(home, "state"), "XDG_CACHE_HOME=" + filepath.Join(home, "cache")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pinned OpenCode did not create its store: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(home, "state", "opencode", "service.json")); !os.IsNotExist(err) {
		t.Fatalf("store creation started the background service: %v", err)
	}
	database := filepath.Join(home, "data", "opencode", "opencode.db")
	if err := PrepareOpenCodeGuestStore(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	return database
}

func startGuestNativeFixture(t *testing.T, home, work string, extraEnv []string) (string, *http.Client, *guestNativeAnnouncement) {
	t.Helper()
	binary, err := filepath.Abs(os.Getenv("OPENCODE_V2_BINARY"))
	if err != nil || os.Getenv("OPENCODE_V2_BINARY") == "" {
		t.Fatal("OPENCODE_V2_BINARY must name the pinned standalone CLI; run make opencode-v2-proof")
	}
	if _, err := os.Stat(binary); err != nil {
		t.Fatal("pinned V2 fixture is required")
	}
	// t.Context is canceled before cleanup runs, and CommandContext would then
	// kill the group leader alone; the group kill below would find only
	// exited members, which macOS refuses with EPERM. The server lives until
	// that kill, and its context is canceled after it.
	serverContext, cancelServer := context.WithCancel(context.WithoutCancel(t.Context()))
	t.Cleanup(cancelServer)
	cmd := exec.CommandContext(serverContext, binary, "serve", "--hostname", "127.0.0.1", "--port", "0")
	cmd.Dir = work
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_DATA_HOME=" + filepath.Join(home, "data"), "XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "XDG_STATE_HOME=" + filepath.Join(home, "state"), "XDG_CACHE_HOME=" + filepath.Join(home, "cache"), "OPENCODE_PASSWORD=guest-native-proof"}, extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	announcement := &guestNativeAnnouncement{ready: make(chan string, 1)}
	cmd.Stdout, cmd.Stderr = announcement, announcement
	if err := cmd.Start(); err != nil {
		t.Fatal("start pinned native fixture failed")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
			t.Errorf("stop pinned native fixture failed: %v", err)
		}
		<-done
	})
	var address string
	select {
	case address = <-announcement.ready:
	case err := <-done:
		done <- err
		t.Fatal("pinned native fixture exited before readiness")
	case <-time.After(guestNativeFixtureBudget):
		t.Fatal("pinned native fixture did not announce readiness")
	}
	client := &http.Client{Timeout: guestNativeFixtureBudget, Transport: &http.Transport{Proxy: nil}}
	t.Cleanup(client.CloseIdleConnections)
	return address, client, announcement
}

type guestOAuthObservations struct {
	mu        sync.Mutex
	refreshes int
	failures  []error
}

func (o *guestOAuthObservations) record(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err != nil {
		o.failures = append(o.failures, err)
	} else {
		o.refreshes++
	}
}

func (o *guestOAuthObservations) summary() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return fmt.Sprintf("%d OAuth refreshes; %v", o.refreshes, o.failures)
}

func (o *guestOAuthObservations) validate(wantRefreshes int) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.refreshes != wantRefreshes || len(o.failures) != 0 {
		return fmt.Errorf("native OAuth fixture: %d refreshes; %v", o.refreshes, o.failures)
	}
	return nil
}

func guestNativeOAuthProxy(t *testing.T, home string, initial, replacement OpenCodeSeed) (string, string, *guestOAuthObservations) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certificate := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"auth.openai.com"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, certificate, certificate, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	trust := filepath.Join(home, "oauth-fixture-ca.pem")
	if err := os.WriteFile(trust, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	observed := &guestOAuthObservations{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Native V2 refreshes its bundled catalog and probes optional local model
		// servers during activation. This isolated fixture makes those services
		// unavailable; the real bundled catalog and OpenAI provider still load.
		switch r.Host {
		case "models.opencode.ai:443", "127.0.0.1:11434", "127.0.0.1:1234", "127.0.0.1:8000":
			http.Error(w, "optional native discovery is unavailable in this fixture", http.StatusBadGateway)
			return
		}
		if r.Method != http.MethodConnect || r.Host != "auth.openai.com:443" {
			http.Error(w, "unexpected fixture authority", http.StatusBadGateway)
			observed.record(fmt.Errorf("native OAuth requested unexpected authority %s", r.Host))
			return
		}
		conn, buffer, err := w.(http.Hijacker).Hijack()
		if err != nil {
			observed.record(errors.New("hijack native OAuth fixture connection failed"))
			return
		}
		defer conn.Close() //nolint:errcheck // the TLS connection close is checked below
		if _, err := buffer.WriteString("HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
			observed.record(errors.New("write native OAuth CONNECT response failed"))
			return
		}
		if err := buffer.Flush(); err != nil {
			observed.record(errors.New("flush native OAuth CONNECT response failed"))
			return
		}
		secured := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12})
		if err := secured.SetDeadline(time.Now().Add(guestNativeFixtureBudget)); err != nil {
			observed.record(errors.New("set native OAuth fixture deadline failed"))
			return
		}
		if err := secured.HandshakeContext(t.Context()); err != nil {
			observed.record(fmt.Errorf("native OAuth fixture TLS handshake failed: %w", err))
			return
		}
		upstream, err := http.ReadRequest(bufio.NewReader(secured))
		if err != nil {
			observed.record(errors.New("read native OAuth fixture request failed"))
			return
		}
		body, readErr := io.ReadAll(io.LimitReader(upstream.Body, OpenCodeGuestRequestLimit+1))
		closeErr := upstream.Body.Close()
		if readErr != nil || closeErr != nil || len(body) > OpenCodeGuestRequestLimit {
			observed.record(errors.New("read native OAuth fixture form failed"))
			return
		}
		form, err := url.ParseQuery(string(body))
		if err != nil || upstream.Method != http.MethodPost || upstream.URL.Path != "/oauth/token" || form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != initial.Refresh {
			observed.record(errors.New("native OAuth did not submit the registered refresh sentinel"))
			return
		}
		response, err := json.Marshal(map[string]any{"id_token": "", "access_token": replacement.Access, "refresh_token": replacement.Refresh, "expires_in": 3600})
		if err != nil {
			observed.record(errors.New("encode registered OAuth fixture response failed"))
			return
		}
		out := http.Response{StatusCode: http.StatusOK, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(response)), ContentLength: int64(len(response)), Close: true}
		writeErr := out.Write(secured)
		closeErr = secured.Close()
		if errors.Join(writeErr, closeErr) != nil {
			observed.record(errors.New("write registered OAuth fixture response failed"))
			return
		}
		observed.record(nil)
	}))
	t.Cleanup(server.Close)
	return server.URL, trust, observed
}
