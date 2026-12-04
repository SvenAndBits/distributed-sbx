package vm

import (
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relayca"
)

func serviceTrustBundle(t *testing.T) string {
	t.Helper()
	ca, err := relayca.New("trust.example", "guest", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "service-ca.pem")
	if err := os.WriteFile(file, ca.CertificatePEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestUpstreamCertificateBundleValidatesConfiguredPEM(t *testing.T) {
	valid := serviceTrustBundle(t)
	certificate, err := os.ReadFile(valid)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"empty", nil},
		{"not PEM", []byte("not a certificate")},
		{"invalid DER", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("invalid DER")})},
		{"invalid second certificate", append(append([]byte{}, certificate...), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("invalid DER")})...)},
		{"incomplete second block", append(append([]byte{}, certificate...), []byte("-----BEGIN CERTIFICATE-----\nincomplete")...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "bad-ca.pem")
			if err := os.WriteFile(file, tc.body, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SSL_CERT_FILE", file)
			if _, err := upstreamCertificateBundle(); err == nil || !strings.Contains(err.Error(), "SSL_CERT_FILE") {
				t.Fatalf("invalid configured bundle was ignored: %v", err)
			}
		})
	}
	for _, file := range []string{filepath.Join(t.TempDir(), "missing.pem"), t.TempDir()} {
		t.Run(file, func(t *testing.T) {
			t.Setenv("SSL_CERT_FILE", file)
			if _, err := upstreamCertificateBundle(); err == nil || !strings.Contains(err.Error(), "SSL_CERT_FILE") {
				t.Fatalf("unreadable configured bundle was ignored: %v", err)
			}
		})
	}
	t.Run("valid relative path", func(t *testing.T) {
		t.Chdir(filepath.Dir(valid))
		t.Setenv("SSL_CERT_FILE", filepath.Base(valid))
		got, err := upstreamCertificateBundle()
		if err != nil || got != valid {
			t.Fatalf("runtime CA path = %q, %v; want absolute %q", got, err, valid)
		}
	})
	t.Run("absent", func(t *testing.T) {
		t.Setenv("SSL_CERT_FILE", "")
		got, err := upstreamCertificateBundle()
		if err != nil || got != "" {
			t.Fatalf("native trust was replaced: %q, %v", got, err)
		}
	})
}
