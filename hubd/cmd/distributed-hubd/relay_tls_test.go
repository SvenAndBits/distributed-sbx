package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestRelayTLSListenerPublicCertificateAndRestart(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "dek")
	if err := os.WriteFile(keyFile, bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	db := storetest.New(t)
	args := []string{"--relay-host", "relay.example.com:31000", "--relay-listen", "127.0.0.1:0", "--dek-file", keyFile}
	h := start(t, hubdArgs(t, db), args...)
	certificate := publicRelayCertificate(t, h)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certificate) {
		t.Fatal("download was not a PEM certificate")
	}
	s := db.Open(t)
	grant, err := s.CreateEnrollmentToken(t.Context(), store.TokenGrant{})
	if err != nil {
		t.Fatal(err)
	}
	node, err := s.Enroll(t.Context(), grant.Token, protocol.EnrollRequest{Name: "tls", Platform: "linux", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTopicLifecycle(t.Context(), store.Topic{ID: "tpc_0123456789abcdef", NodeID: node.Node.ID}, "prepare", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	address := regexp.MustCompile(`relay TLS listening on (\S+)`).FindStringSubmatch(h.said)
	if len(address) != 2 {
		t.Fatalf("no relay listener announced: %s", h.said)
	}
	connection, err := (&tls.Dialer{Config: &tls.Config{RootCAs: roots, ServerName: "app.t0123456789abcdef.relay.example.com", MinVersion: tls.VersionTLS12}}).DialContext(t.Context(), "tcp", address[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	h.shutDown()
	h = start(t, hubdArgs(t, db), args...)
	if !bytes.Equal(publicRelayCertificate(t, h), certificate) {
		t.Fatal("restart replaced installed browser CA")
	}
}

func publicRelayCertificate(t *testing.T, h *hub) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+h.addr+"/api/settings/relay/ca", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := h.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("Cache-Control") != "no-store" || bytes.Contains(data, []byte("PRIVATE KEY")) {
		t.Fatalf("public CA response: %d %s", response.StatusCode, data)
	}
	return data
}
