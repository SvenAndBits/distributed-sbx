package api

import (
	"crypto/tls"
	"crypto/x509"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestGuestRelayTLSUsesGuestCAAndFreshDeliveryKeys(t *testing.T) {
	cipher, err := crypt.NewCipher(make([]byte, crypt.DEKSize))
	if err != nil {
		t.Fatal(err)
	}
	s := storetest.Open(t, storetest.WithCipher(cipher))
	a := &API{Store: s}
	command := protocol.LifecycleCommand{TopicID: "tpc_0123456789abcdef", Relay: &protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"}, RelayLeases: []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: 3000}}}
	if err := a.relayGuestTLS(t.Context(), &command); err != nil {
		t.Fatal(err)
	}
	first := command.RelayTLS
	if first == nil {
		t.Fatal("no guest TLS material")
	}
	pair, err := tls.X509KeyPair([]byte(first.Certificate), []byte(first.PrivateKey))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(first.CA)) {
		t.Fatal("invalid guest CA")
	}
	if _, err := pair.Leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: time.Now(), DNSName: "app.t0123456789abcdef.relay.example"}); err != nil {
		t.Fatal(err)
	}
	browser, err := s.RelayCertificate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	roots = x509.NewCertPool()
	if !roots.AppendCertsFromPEM(browser) {
		t.Fatal("invalid browser CA")
	}
	if _, err := pair.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "app.t0123456789abcdef.relay.example"}); err == nil {
		t.Fatal("browser CA trusted guest leaf")
	}
	if err := a.relayGuestTLS(t.Context(), &command); err != nil {
		t.Fatal(err)
	}
	if command.RelayTLS.PrivateKey == first.PrivateKey || command.RelayTLS.CA != first.CA {
		t.Fatal("delivery did not rotate only its leaf")
	}
}
