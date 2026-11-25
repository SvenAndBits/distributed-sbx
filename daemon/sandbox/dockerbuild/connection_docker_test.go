//go:build hostdocker

package dockerbuild

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Wrap the real CI Docker daemon with mutual TLS on loopback, then ask the real
// Docker CLI for its version using the isolated copied context. No fake engine
// implements the request and no certificate-verification bypass is used.
func TestNamedTLSContextStillAuthenticatesAfterIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	b := builder(t)
	original, err := b.currentConnection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := url.Parse(original.endpoint.Host)
	if err != nil {
		t.Fatal(err)
	}
	if endpoint.Scheme != "unix" {
		t.Fatal("the mutual-TLS proxy fixture needs the CI Docker daemon on a local Unix socket")
	}
	certPEM, keyPEM := dockerTestCertificate(t)
	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("invalid test CA")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", endpoint.Path)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "docker"})
	proxy.Transport = transport
	var authenticated atomic.Bool
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("Docker request did not authenticate with a client certificate")
			return
		}
		authenticated.Store(true)
		proxy.ServeHTTP(w, r)
	}))
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	server.StartTLS()
	t.Cleanup(server.Close)
	material := t.TempDir()
	for name, data := range map[string][]byte{"ca.pem": certPEM, "cert.pem": certPEM, "key.pem": keyPEM} {
		if err := os.WriteFile(filepath.Join(material, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	operatorConfig := t.TempDir()
	const unrelatedAuth = "dXNlcjp1bnJlbGF0ZWQtcmVnaXN0cnktc2VjcmV0"
	if err := os.WriteFile(filepath.Join(operatorConfig, "config.json"), []byte(`{"auths":{"private.example":{"auth":"`+unrelatedAuth+`"}},"credsStore":"must-not-copy"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_CONFIG", operatorConfig)
	t.Setenv("DOCKER_CONTEXT", "default")
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_TLS_VERIFY", "")
	t.Setenv("DOCKER_CERT_PATH", "")
	options := "host=tcp://" + server.Listener.Addr().String() + ",ca=" + filepath.Join(material, "ca.pem") + ",cert=" + filepath.Join(material, "cert.pem") + ",key=" + filepath.Join(material, "key.pem")
	create := exec.CommandContext(ctx, b.docker(), "--config", operatorConfig, "context", "create", "selected-tls", "--docker", options)
	if out, err := create.CombinedOutput(); err != nil {
		t.Fatalf("create TLS context: %v\n%s", err, out)
	}
	t.Setenv("DOCKER_CONTEXT", "selected-tls")
	selected, err := b.currentConnection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected.tls) != 3 || selected.endpoint.SkipTLSVerify {
		t.Fatal("selected context lost verified mutual TLS")
	}
	isolated, err := b.isolatedDockerConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(isolated) })
	if err := selected.install(isolated); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join(isolated, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(config), unrelatedAuth) || strings.Contains(string(config), "must-not-copy") {
		t.Fatal("registry authority escaped the selected-context boundary")
	}
	version := exec.CommandContext(ctx, b.docker(), "version", "--format", "{{.Server.Version}}")
	version.Env = b.dockerEnviron(isolated)
	if out, err := version.CombinedOutput(); err != nil || len(strings.TrimSpace(string(out))) == 0 {
		t.Fatalf("real Docker API through isolated TLS context: %v\n%s", err, out)
	}
	if !authenticated.Load() {
		t.Fatal("Docker CLI never reached the authenticated TLS connection")
	}
}

func dockerTestCertificate(t *testing.T) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certificate := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, certificate, certificate, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private})
}
