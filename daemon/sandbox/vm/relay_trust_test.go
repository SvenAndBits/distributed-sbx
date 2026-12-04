package vm

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relayca"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func relayMaterial(t *testing.T) *protocol.RelayGuestTLS {
	t.Helper()
	now := time.Now()
	ca, err := relayca.New("relay.example", "guest", now)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Issue("t0123456789abcdef", now)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return &protocol.RelayGuestTLS{CA: string(ca.CertificatePEM), Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Certificate[0]})), PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})), ExpiresAt: leaf.Leaf.NotAfter.Format(time.RFC3339Nano)}
}

func TestRelayTrustValidatesTopicKeyIssuerAndExpiry(t *testing.T) {
	material := relayMaterial(t)
	authority := &protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"}
	if err := ValidateRelayTrust("tpc_0123456789abcdef", authority, material, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, variant := range []string{"topic", "key", "issuer", "expiry", "expired"} {
		t.Run(variant, func(t *testing.T) {
			bad := *material
			topic := "tpc_0123456789abcdef"
			now := time.Now()
			switch variant {
			case "topic":
				topic = "tpc_fedcba9876543210"
			case "key":
				bad.PrivateKey = relayMaterial(t).PrivateKey
			case "issuer":
				bad.CA = relayMaterial(t).CA
			case "expiry":
				bad.ExpiresAt = now.Format(time.RFC3339Nano)
			case "expired":
				now = now.Add(91 * 24 * time.Hour)
			}
			if err := ValidateRelayTrust(topic, authority, &bad, now); err == nil {
				t.Fatal("invalid trust accepted")
			}
		})
	}
	for _, formatted := range []string{fmt.Sprint(material), fmt.Sprintf("%+v", *material), fmt.Sprintf("%#v", material)} {
		if strings.Contains(formatted, material.PrivateKey) || !strings.Contains(formatted, "REDACTED") {
			t.Fatalf("credential formatting was not redacted: %q", formatted)
		}
	}
}

func TestRelayTrustNamesMissingDistroTrustCommands(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), bash, "-c", RelayTrustScript(""))
	command.Env = []string{"PATH=" + t.TempDir()}
	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "relay_guest_trust_unsupported") {
		t.Fatalf("missing trust commands: %v %s", err, output)
	}
}
