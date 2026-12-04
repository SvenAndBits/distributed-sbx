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
	"crypto/x509/pkix"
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
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sharedir"
)

const (
	guestAuthGrant   = "DISTRIBUTED_OAUTH_access_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	guestAuthRefresh = "DISTRIBUTED_OAUTH_refresh_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type guestAuthTokenRequest struct {
	header http.Header
	body   map[string]any
}

// guestAuthTokenProxy is a trusted loopback CONNECT proxy for this disposable
// runtime alone. The pinned token URL stays unchanged; only the paid token
// endpoint is answered, by a TLS fixture the runtime trusts through
// NODE_EXTRA_CA_CERTS.
func guestAuthTokenProxy(t *testing.T) (string, []byte, <-chan guestAuthTokenRequest) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "guest-auth-fixture"}, DNSNames: []string{"platform.claude.com"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	encodedKey, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	certificate, err := tls.X509KeyPair(ca, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: encodedKey}))
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan guestAuthTokenRequest, 8)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.Host {
		// Native V2 refreshes its bundled catalog and probes optional local
		// model servers; this isolated fixture makes them unavailable.
		case "models.opencode.ai:443", "127.0.0.1:11434", "127.0.0.1:1234", "127.0.0.1:8000":
			http.Error(w, "optional native discovery is unavailable in this fixture", http.StatusBadGateway)
			return
		}
		if request.Method != http.MethodConnect || request.Host != "platform.claude.com:443" {
			t.Errorf("unexpected proxy target: %s %s", request.Method, request.Host)
			http.Error(w, "unexpected fixture authority", http.StatusBadGateway)
			return
		}
		connection, buffer, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = connection.Close() }()
		if _, err := buffer.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			t.Error(err)
			return
		}
		if err := buffer.Flush(); err != nil {
			t.Error(err)
			return
		}
		secure := tls.Server(connection, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12})
		ctx, cancel := context.WithTimeout(request.Context(), guestNativeFixtureBudget)
		defer cancel()
		if err := secure.HandshakeContext(ctx); err != nil {
			t.Error(err)
			return
		}
		reader := bufio.NewReader(secure)
		for {
			req, err := http.ReadRequest(reader)
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			body, err := io.ReadAll(io.LimitReader(req.Body, 64*1024))
			if err != nil {
				t.Error(err)
				return
			}
			if err := req.Body.Close(); err != nil {
				t.Error(err)
				return
			}
			if req.Method != http.MethodPost || req.URL.Path != "/v1/oauth/token" {
				t.Errorf("unexpected OAuth request: %s %s", req.Method, req.URL)
				return
			}
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Error(err)
				return
			}
			requests <- guestAuthTokenRequest{req.Header.Clone(), payload}
			response := `{"access_token":"` + guestAuthGrant + `","refresh_token":"` + guestAuthRefresh + `","expires_in":3600}`
			if _, err := fmt.Fprintf(secure, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(response), response); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL, ca, requests
}

// guestAuthRequest calls the fixture's native API and decodes a 2xx answer.
func guestAuthRequest(t *testing.T, client *http.Client, address, method, path string, body, answer any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, address+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth("opencode", "guest-native-proof")
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	content, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatal(readErr, closeErr)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		t.Fatalf("%s %s: %d %s", method, path, response.StatusCode, content)
	}
	if answer != nil {
		if err := json.Unmarshal(content, answer); err != nil {
			t.Fatalf("decode %s: %v: %s", path, err, content)
		}
	}
}

// The guest's login plugin, installed by the production install steps and
// declared by guestPluginOrder after the Anthropic authentication plugin,
// replaces that plugin's Claude Pro/Max method in a real pinned OpenCode: the
// code exchange carries the brokered grant marker to the token endpoint, and
// a refresh keeps the credential's identity and sends no marker.
func TestNativeGuestAnthropicAuthorizationMarker(t *testing.T) {
	proxy, ca, requests := guestAuthTokenProxy(t)
	home := t.TempDir()
	config := filepath.Join(home, "config", "opencode")
	work := filepath.Join(home, "work")
	probes := filepath.Join(work, ".opencode", "plugins")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(probes, 0o700); err != nil {
		t.Fatal(err)
	}

	share, err := filepath.Abs("../../../bin/share/distributed")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(sharedir.Env, share)
	install, err := guestHarnessInstallScripts(config)
	if err != nil {
		t.Fatal("build the OpenCode login plugin before the native proof", err)
	}
	for _, step := range install.Steps {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", step)
		cmd.Env = append(os.Environ(), "HOME="+home)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("package installation: %v %s", err, out)
		}
	}
	guestPackage := filepath.Join(config, OpenCodeGuestPackageDirectory)
	if err := os.WriteFile(filepath.Join(guestPackage, "oauth-routing.json"), []byte(`{"anthropicGrant":"`+guestAuthGrant+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// The Anthropic plugin the guest declares, bundled from the login
	// package's own pinned dependency so the runtime installs nothing.
	candidate := filepath.Join(home, "anthropic")
	if err := os.Mkdir(candidate, 0o700); err != nil {
		t.Fatal(err)
	}
	login, err := filepath.Abs("../opencodelogin")
	if err != nil {
		t.Fatal(err)
	}
	build := exec.CommandContext(t.Context(), filepath.Join(login, "node_modules", ".bin", "esbuild"), "node_modules/@ex-machina/opencode-anthropic-auth/dist/index.js", "--bundle", "--format=esm", "--platform=node", "--external:@opencode/*", "--outfile="+filepath.Join(candidate, "index.js"))
	build.Dir = login
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("Anthropic plugin build: %v: %s", err, output)
	}
	if err := os.WriteFile(filepath.Join(candidate, "package.json"), []byte(`{"type":"module","exports":{".":"./index.js"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	document := map[string]any{"plugins": []any{map[string]any{"package": candidate}}}
	if err := guestPluginOrder(document, false, guestPackage); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "opencode.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}

	// A project probe resolves the active Anthropic connection the way a
	// provider call does, which is what runs the method's refresh. Its ready
	// method is dispatched first: RPC dispatch awaits plugin activation.
	proof := `import {Plugin,Rpc} from '@opencode/plugin';export default Plugin.define({id:'distributed.auth-proof',async setup(ctx){await ctx.rpc.register(Rpc.define({id:'distributed.auth-proof',methods:{ready:{input:{type:'object',properties:{},additionalProperties:false},output:{type:'object',additionalProperties:true}},resolve:{input:{type:'object',properties:{},additionalProperties:false},output:{type:'object',additionalProperties:true}}},events:{}}),{ready:async()=>({}),resolve:async()=>{const connection=await ctx.integration.connection.active('anthropic');if(!connection)throw new Error('No native Anthropic connection');return await ctx.integration.connection.resolve(connection)}})}});`
	if err := os.WriteFile(filepath.Join(probes, "anthropic-proof.js"), []byte(proof), 0o600); err != nil {
		t.Fatal(err)
	}
	trust := filepath.Join(home, "provider-ca.pem")
	if err := os.WriteFile(trust, ca, 0o600); err != nil {
		t.Fatal(err)
	}

	address, client, announcement := startGuestNativeFixture(t, home, work, []string{"HTTPS_PROXY=" + proxy, "NODE_EXTRA_CA_CERTS=" + trust, "OPENCODE_DISABLE_MODELS_FETCH=1"})
	request := func(method, path string, body, answer any) {
		t.Helper()
		guestAuthRequest(t, client, address, method, path, body, answer)
	}
	request(http.MethodPost, "/api/rpc/distributed.auth-proof/ready", map[string]any{"input": map[string]any{}}, nil)

	var integration struct {
		Data struct{ Methods []struct{ ID, Label string } }
	}
	request(http.MethodGet, "/api/integration/anthropic", nil, &integration)
	label := ""
	for _, method := range integration.Data.Methods {
		if method.ID == "claude-max" {
			label = method.Label
		}
	}
	if label != "Claude Pro/Max (Distributed sandbox)" {
		t.Fatalf("wrong native method registration order: got %q\n%s", label, announcement.text())
	}
	var inventory struct{ Data []struct{ ID string } }
	request(http.MethodGet, "/api/plugin", nil, &inventory)
	providerIndex, loginIndex := -1, -1
	for index, plugin := range inventory.Data {
		switch plugin.ID {
		case "ex-machina.anthropic-auth":
			providerIndex = index
		case "distributed-login":
			loginIndex = index
		}
	}
	if providerIndex < 0 || loginIndex <= providerIndex {
		t.Fatalf("native package order changed: %+v", inventory)
	}

	var attempt struct {
		Data struct{ AttemptID, URL, Mode string }
	}
	request(http.MethodPost, "/api/integration/anthropic/connect/oauth", map[string]string{"methodID": "claude-max"}, &attempt)
	if attempt.Data.AttemptID == "" || attempt.Data.Mode != "code" {
		t.Fatalf("native authorize callback was not registered: %+v", attempt)
	}
	authorization, err := url.Parse(attempt.Data.URL)
	if err != nil {
		t.Fatal(err)
	}
	state := authorization.Query().Get("state")
	if state == "" {
		t.Fatal("native authorization has no PKCE state")
	}
	request(http.MethodPost, "/api/integration/anthropic/connect/oauth/"+attempt.Data.AttemptID+"/complete", map[string]string{"code": "fixture-code#" + state}, nil)
	select {
	case exchange := <-requests:
		if exchange.header.Get("X-Distributed-OAuth-Grant") != guestAuthGrant {
			t.Fatalf("wrong native authorization marker: %q", exchange.header.Get("X-Distributed-OAuth-Grant"))
		}
		if exchange.body["grant_type"] != "authorization_code" || exchange.body["state"] != state || exchange.body["client_id"] != "9d1c250a-e61b-44d9-88ed-5944d1962f5e" {
			t.Fatalf("native code exchange changed pinned fields: %+v", exchange.body)
		}
	case <-time.After(guestNativeFixtureBudget):
		t.Fatal("native authorization callback did not reach the provider fixture")
	}
	var status struct{ Data struct{ Status string } }
	request(http.MethodGet, "/api/integration/anthropic/connect/oauth/"+attempt.Data.AttemptID, nil, &status)
	if status.Data.Status != "complete" {
		t.Fatalf("native credential was not committed: %+v", status)
	}
	select {
	case duplicate := <-requests:
		t.Fatalf("native code exchange was retried: %+v", duplicate)
	default:
	}

	request(http.MethodPost, "/api/credential", map[string]any{"integrationID": "anthropic", "activate": true, "value": map[string]any{"type": "oauth", "methodID": "claude-max", "access": guestAuthGrant, "refresh": guestAuthRefresh, "expires": 1, "metadata": map[string]string{"account": "native-fixture"}}}, nil)
	var resolved struct {
		Output struct {
			MethodID, Refresh string
			Metadata          map[string]string
		}
	}
	request(http.MethodPost, "/api/rpc/distributed.auth-proof/resolve", map[string]any{"input": map[string]any{}}, &resolved)
	if resolved.Output.MethodID != "claude-max" || resolved.Output.Refresh != guestAuthRefresh || resolved.Output.Metadata["account"] != "native-fixture" {
		t.Fatalf("native guest refresh lost credential identity or metadata: %+v", resolved)
	}
	select {
	case refresh := <-requests:
		if refresh.header.Get("X-Distributed-OAuth-Grant") != "" || refresh.body["grant_type"] != "refresh_token" || refresh.body["refresh_token"] != guestAuthRefresh {
			t.Fatalf("refresh did not use the authoritative body sentinel: %+v", refresh)
		}
	case <-time.After(guestNativeFixtureBudget):
		t.Fatal("native guest refresh did not reach the provider fixture")
	}
}
