//go:build sandboxvm

package smoke

import (
	"crypto/x509"
	"errors"
	"net/http"
	"testing"
)

func configureSnapshotTransport(t *testing.T, source *snapshotSource) {
	t.Helper()
	t.Setenv("SSL_CERT_FILE", source.caFile)
	t.Setenv("SSL_CERT_DIR", "")
	// Isolate the named-service fixture from operator proxy configuration;
	// production acquisition does not need to inherit or authorize a proxy.
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(key, "")
	}
}

func TestSnapshotSourceRejectsAnotherTLSIdentity(t *testing.T) {
	source := newSnapshotSource(t)
	transport := source.client.Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.ServerName = "other.example"
	client := &http.Client{Transport: transport}
	t.Cleanup(client.CloseIdleConnections)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, source.url+"/user", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if response != nil {
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}
	var hostname x509.HostnameError
	if !errors.As(err, &hostname) {
		t.Fatalf("another TLS identity did not fail verified hostname trust: %v", err)
	}
}
