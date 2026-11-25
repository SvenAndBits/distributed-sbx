package store

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestRelayAuthoritiesStayEncryptedAndSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	s := openAt(t, path)
	browser, guest, err := s.RelayAuthorities(t.Context(), "relay.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(browser.CertificatePEM, guest.CertificatePEM) || bytes.Equal(browser.PrivateKeyPEM, guest.PrivateKeyPEM) {
		t.Fatal("CAs share material")
	}
	var relayKey, guestKey string
	if err := s.writer.QueryRowContext(t.Context(), "SELECT relay_key, guest_key FROM relay_authorities WHERE id=1").Scan(&relayKey, &guestKey); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{relayKey, guestKey} {
		if key == "" || strings.Contains(key, "PRIVATE KEY") {
			t.Fatal("CA key is not encrypted")
		}
		if _, present, err := s.decryptSecret(key); err != nil || !present {
			t.Fatalf("invalid encrypted key: %v", err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openAt(t, path)
	reopened, _, err := s.RelayAuthorities(t.Context(), "relay.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(browser.CertificatePEM, reopened.CertificatePEM) || !bytes.Equal(browser.PrivateKeyPEM, reopened.PrivateKeyPEM) {
		t.Fatal("root changed at restart")
	}
	if _, _, err := s.RelayAuthorities(t.Context(), "other.example.com"); err == nil {
		t.Fatal("host edit rotated trusted CAs")
	}
	if _, err := s.writer.ExecContext(t.Context(), "UPDATE relay_authorities SET guest_key='' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RelayAuthorities(t.Context(), "relay.example.com"); err == nil {
		t.Fatal("missing key silently replaced")
	}
}

func TestRelayCertificateIsPublicButCreationNeedsEncryption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	locked, err := openTest(t.Context(), path, nil, DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := locked.RelayAuthorities(t.Context(), "relay.example.com"); !errors.Is(err, ErrSecretsUnavailable) {
		t.Fatalf("missing key: %v", err)
	}
	if err := locked.Close(); err != nil {
		t.Fatal(err)
	}
	s := openAt(t, path)
	browser, _, err := s.RelayAuthorities(t.Context(), "relay.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	locked, err = openTest(t.Context(), path, nil, DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := locked.Close(); err != nil {
			t.Error(err)
		}
	})
	cert, err := locked.RelayCertificate(t.Context())
	if err != nil || !bytes.Equal(cert, browser.CertificatePEM) {
		t.Fatalf("public certificate: %v", err)
	}
	if _, _, err := locked.RelayAuthorities(t.Context(), "relay.example.com"); !errors.Is(err, ErrSecretsUnavailable) {
		t.Fatalf("private read without key: %v", err)
	}
}
