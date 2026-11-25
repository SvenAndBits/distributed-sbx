package relayca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"math/big"
	"net"
	"testing"
	"time"
)

func TestRootConstraintsRejectForeignDNSAndAllIPAddresses(t *testing.T) {
	now := time.Now()
	ca, err := New("relay.example.com", "relay", now)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.Certificate)
	for _, name := range []string{"app.t0123456789abcdef.relay.example.com", "foreign.example.com", "relay.example.com", "127.0.0.1", "2001:db8::1"} {
		t.Run(name, func(t *testing.T) {
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			leaf := &x509.Certificate{SerialNumber: big.NewInt(123), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
			if ip := net.ParseIP(name); ip != nil {
				leaf.IPAddresses = []net.IP{ip}
			} else {
				leaf.DNSNames = []string{name}
			}
			der, err := x509.CreateCertificate(rand.Reader, leaf, ca.Certificate, &key.PublicKey, ca.key)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := x509.ParseCertificate(der)
			if err != nil {
				t.Fatal(err)
			}
			_, err = parsed.Verify(x509.VerifyOptions{Roots: roots, DNSName: name, CurrentTime: now})
			if (err == nil) != (name == "app.t0123456789abcdef.relay.example.com") {
				t.Fatalf("constraint verification for %s: %v", name, err)
			}
		})
	}
	critical := false
	for _, ext := range ca.Certificate.Extensions {
		if ext.Id.String() == "2.5.29.30" {
			critical = ext.Critical
		}
	}
	if !critical {
		t.Fatal("name constraints are not critical")
	}
}

func TestTopicLeavesAndSeparateGuestTrust(t *testing.T) {
	now := time.Now()
	browser, err := New("relay.example.com", "relay", now)
	if err != nil {
		t.Fatal(err)
	}
	guest, err := New("relay.example.com", "guest", now)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(browser.Certificate)
	leaf, err := browser.Issue("t0123456789abcdef", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(leaf.Leaf.DNSNames) != 1 || leaf.Leaf.DNSNames[0] != "*.t0123456789abcdef.relay.example.com" {
		t.Fatalf("SAN: %v", leaf.Leaf.DNSNames)
	}
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "app.t0123456789abcdef.relay.example.com", CurrentTime: now}); err != nil {
		t.Fatal(err)
	}
	guestLeaf, err := guest.Issue("t0123456789abcdef", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := guestLeaf.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "app.t0123456789abcdef.relay.example.com", CurrentTime: now}); err == nil {
		t.Fatal("browser trusted guest CA")
	}
	for _, label := range []string{"", "app", "t0123456789abcdeg", "t0123456789abcde."} {
		if _, err := browser.Issue(label, now); err == nil {
			t.Fatalf("accepted topic label %q", label)
		}
	}
	if _, err := Load("other.example", browser.CertificatePEM, browser.PrivateKeyPEM, now); err == nil {
		t.Fatal("changed authority host accepted")
	}
}
