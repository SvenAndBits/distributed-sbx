package sshkeys

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

type fleetBindMessage struct {
	HostKey   []byte
	SessionID []byte
	Signature []byte
	Forward   byte
}

type fleetAuthMessage struct {
	SessionID []byte
	Type      byte
	Username  string
	Service   string
	Method    string
	Signed    byte
	Algorithm string
	Key       []byte
	HostKey   []byte
}

func fleetTestSigner(t *testing.T, algorithm string) ssh.Signer {
	t.Helper()
	var raw interface{}
	var err error
	switch algorithm {
	case ssh.KeyAlgoED25519:
		_, raw, err = ed25519.GenerateKey(rand.Reader)
	case ssh.KeyAlgoRSA:
		raw, err = rsa.GenerateKey(rand.Reader, 2048)
	case ssh.KeyAlgoECDSA256:
		raw, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case ssh.KeyAlgoECDSA384:
		raw, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	case ssh.KeyAlgoECDSA521:
		raw, err = ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	default:
		t.Fatalf("unsupported test algorithm %s", algorithm)
	}
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func fleetTestBind(t *testing.T, host ssh.Signer, flags agent.SignatureFlags) fleetBindMessage {
	t.Helper()
	sid := make([]byte, 32)
	if _, err := rand.Read(sid); err != nil {
		t.Fatal(err)
	}
	signature, err := Sign(host, sid, flags)
	if err != nil {
		t.Fatal(err)
	}
	return fleetBindMessage{HostKey: host.PublicKey().Marshal(), SessionID: sid, Signature: ssh.Marshal(signature)}
}

func fleetTestAuth(binding FleetSessionBinding, key ssh.PublicKey, algorithm string) fleetAuthMessage {
	return fleetAuthMessage{
		SessionID: binding.SessionID, Type: 50, Username: "deploy", Service: "ssh-connection",
		Method: "publickey-hostbound-v00@openssh.com", Signed: 1, Algorithm: algorithm,
		Key: key.Marshal(), HostKey: binding.HostKey,
	}
}

func TestFleetCryptoAlgorithms(t *testing.T) {
	for _, algorithm := range []string{ssh.KeyAlgoED25519, ssh.KeyAlgoRSA, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521} {
		t.Run(algorithm, func(t *testing.T) {
			signer := fleetTestSigner(t, algorithm)
			flagsList := []agent.SignatureFlags{0}
			if algorithm == ssh.KeyAlgoRSA {
				flagsList = []agent.SignatureFlags{agent.SignatureFlagRsaSha256, agent.SignatureFlagRsaSha512}
			}
			for _, flags := range flagsList {
				wire := ssh.Marshal(fleetTestBind(t, signer, flags))
				binding, err := ValidateFleetSessionBind(wire)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(binding.HostKey, signer.PublicKey().Marshal()) || len(binding.SessionID) != 32 {
					t.Fatal("binding did not preserve host and session")
				}
				signAlgorithm := algorithm
				switch flags {
				case agent.SignatureFlagRsaSha256:
					signAlgorithm = ssh.KeyAlgoRSASHA256
				case agent.SignatureFlagRsaSha512:
					signAlgorithm = ssh.KeyAlgoRSASHA512
				}
				data := ssh.Marshal(fleetTestAuth(binding, signer.PublicKey(), signAlgorithm))
				validated, err := ValidateFleetUserAuth(data, binding, "deploy", signer.PublicKey(), signer.PublicKey(), flags)
				if err != nil {
					t.Fatal(err)
				}
				signature, err := Sign(signer, validated, flags)
				if err != nil || signature.Format != signAlgorithm {
					t.Fatalf("Sign returned wrong algorithm or error: %v", err)
				}
				if err := signer.PublicKey().Verify(data, signature); err != nil {
					t.Fatal(err)
				}
				// Delayed approvals must not retain caller-owned mutable buffers.
				clear(wire)
				clear(data)
				if !bytes.Equal(binding.HostKey, signer.PublicKey().Marshal()) || validated[0] != 0 || validated[3] != 32 {
					t.Fatal("validated data aliases input")
				}
				if err := signer.PublicKey().Verify(validated, signature); err != nil {
					t.Fatal("validated signing data aliases input")
				}
			}
		})
	}
}

func fleetTestCertificate(t *testing.T, signer ssh.Signer, certType uint32) []byte {
	t.Helper()
	certificate := &ssh.Certificate{Key: signer.PublicKey(), CertType: certType, ValidBefore: ssh.CertTimeInfinity}
	if err := certificate.SignCert(rand.Reader, signer); err != nil {
		t.Fatal(err)
	}
	return certificate.Marshal()
}

func fleetTestHardwareKey(t *testing.T, signer ssh.Signer) []byte {
	t.Helper()
	var raw struct {
		Algorithm string
		Key       []byte
	}
	if err := ssh.Unmarshal(signer.PublicKey().Marshal(), &raw); err != nil {
		t.Fatal(err)
	}
	blob := ssh.Marshal(struct {
		Algorithm   string
		Key         []byte
		Application string
	}{Algorithm: ssh.KeyAlgoSKED25519, Key: raw.Key, Application: "ssh:"})
	// Prove this fixture is a supported library encoding, not merely malformed data.
	if _, err := ssh.ParsePublicKey(blob); err != nil {
		t.Fatal(err)
	}
	return blob
}

func TestFleetSessionBindRejectsInvalidProof(t *testing.T) {
	host := fleetTestSigner(t, ssh.KeyAlgoED25519)
	other := fleetTestSigner(t, ssh.KeyAlgoED25519)
	valid := fleetTestBind(t, host, 0)
	mutations := map[string]func(*fleetBindMessage){
		"forwarding":       func(m *fleetBindMessage) { m.Forward = 1 },
		"invalid boolean":  func(m *fleetBindMessage) { m.Forward = 2 },
		"empty SID":        func(m *fleetBindMessage) { m.SessionID = nil },
		"wrong SID":        func(m *fleetBindMessage) { m.SessionID = []byte("different session") },
		"wrong host":       func(m *fleetBindMessage) { m.HostKey = other.PublicKey().Marshal() },
		"malformed host":   func(m *fleetBindMessage) { m.HostKey = []byte("not a key") },
		"trailing host":    func(m *fleetBindMessage) { m.HostKey = append(bytes.Clone(m.HostKey), 0) },
		"host certificate": func(m *fleetBindMessage) { m.HostKey = fleetTestCertificate(t, host, ssh.HostCert) },
		"hardware host":    func(m *fleetBindMessage) { m.HostKey = fleetTestHardwareKey(t, host) },
		"bad signature":    func(m *fleetBindMessage) { m.Signature = []byte("not a signature") },
		"trailing signature": func(m *fleetBindMessage) {
			m.Signature = append(bytes.Clone(m.Signature), 0)
		},
		"unknown signature algorithm": func(m *fleetBindMessage) {
			m.Signature = ssh.Marshal(&ssh.Signature{Format: "unknown", Blob: []byte("invalid")})
		},
		"wrong signature algorithm": func(m *fleetBindMessage) {
			m.Signature = ssh.Marshal(&ssh.Signature{Format: ssh.KeyAlgoECDSA256, Blob: []byte("invalid")})
		},
		"forged signature": func(m *fleetBindMessage) {
			signature, err := other.Sign(rand.Reader, m.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			m.Signature = ssh.Marshal(signature)
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			message := valid
			mutate(&message)
			if _, err := ValidateFleetSessionBind(ssh.Marshal(message)); !errors.Is(err, ErrFleetSessionBind) {
				t.Fatalf("invalid proof accepted: %v", err)
			}
		})
	}
	for name, wire := range map[string][]byte{
		"trailing bytes": append(ssh.Marshal(valid), 0), "oversize": make([]byte, MaxFleetPayloadBytes+1),
		"bad length": {255, 255, 255, 255},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ValidateFleetSessionBind(wire); !errors.Is(err, ErrFleetSessionBind) {
				t.Fatalf("invalid encoding accepted: %v", err)
			}
		})
	}
	wire := ssh.Marshal(valid)
	for n := range len(wire) {
		if _, err := ValidateFleetSessionBind(wire[:n]); !errors.Is(err, ErrFleetSessionBind) {
			t.Fatalf("truncated binding accepted at %d", n)
		}
	}
	rsaHost := fleetTestSigner(t, ssh.KeyAlgoRSA)
	sha1 := fleetTestBind(t, rsaHost, agent.SignatureFlagRsaSha256)
	signature, err := rsaHost.Sign(rand.Reader, sha1.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	sha1.Signature = ssh.Marshal(signature)
	if _, err := ValidateFleetSessionBind(ssh.Marshal(sha1)); !errors.Is(err, ErrFleetSessionBind) {
		t.Fatalf("SHA-1 RSA KEX proof accepted: %v", err)
	}
}

func TestFleetUserAuthRejectsInvalidRequest(t *testing.T) {
	host := fleetTestSigner(t, ssh.KeyAlgoED25519)
	key := fleetTestSigner(t, ssh.KeyAlgoED25519)
	other := fleetTestSigner(t, ssh.KeyAlgoED25519)
	binding, err := ValidateFleetSessionBind(ssh.Marshal(fleetTestBind(t, host, 0)))
	if err != nil {
		t.Fatal(err)
	}
	valid := fleetTestAuth(binding, key.PublicKey(), key.PublicKey().Type())
	mutations := map[string]func(*fleetAuthMessage){
		"wrong SID":           func(m *fleetAuthMessage) { m.SessionID = []byte("different session") },
		"empty SID":           func(m *fleetAuthMessage) { m.SessionID = nil },
		"wrong packet":        func(m *fleetAuthMessage) { m.Type = 51 },
		"wrong account":       func(m *fleetAuthMessage) { m.Username = "root" },
		"empty account":       func(m *fleetAuthMessage) { m.Username = "" },
		"wrong service":       func(m *fleetAuthMessage) { m.Service = "ssh-userauth" },
		"ordinary auth":       func(m *fleetAuthMessage) { m.Method = "publickey" },
		"unknown method":      func(m *fleetAuthMessage) { m.Method = "unknown" },
		"unsigned":            func(m *fleetAuthMessage) { m.Signed = 0 },
		"invalid boolean":     func(m *fleetAuthMessage) { m.Signed = 2 },
		"unknown algorithm":   func(m *fleetAuthMessage) { m.Algorithm = "unknown" },
		"wrong algorithm":     func(m *fleetAuthMessage) { m.Algorithm = ssh.KeyAlgoECDSA256 },
		"wrong key":           func(m *fleetAuthMessage) { m.Key = other.PublicKey().Marshal() },
		"malformed key":       func(m *fleetAuthMessage) { m.Key = []byte("invalid") },
		"trailing key":        func(m *fleetAuthMessage) { m.Key = append(bytes.Clone(m.Key), 0) },
		"user certificate":    func(m *fleetAuthMessage) { m.Key = fleetTestCertificate(t, key, ssh.UserCert) },
		"hardware credential": func(m *fleetAuthMessage) { m.Key = fleetTestHardwareKey(t, key) },
		"wrong host":          func(m *fleetAuthMessage) { m.HostKey = other.PublicKey().Marshal() },
		"malformed host":      func(m *fleetAuthMessage) { m.HostKey = []byte("invalid") },
		"host certificate":    func(m *fleetAuthMessage) { m.HostKey = fleetTestCertificate(t, host, ssh.HostCert) },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			message := valid
			mutate(&message)
			if _, err := ValidateFleetUserAuth(ssh.Marshal(message), binding, "deploy", key.PublicKey(), host.PublicKey(), 0); !errors.Is(err, ErrFleetUserAuth) {
				t.Fatalf("invalid authentication accepted: %v", err)
			}
		})
	}
	wire := ssh.Marshal(valid)
	for n := range len(wire) {
		if _, err := ValidateFleetUserAuth(wire[:n], binding, "deploy", key.PublicKey(), host.PublicKey(), 0); !errors.Is(err, ErrFleetUserAuth) {
			t.Fatalf("truncated authentication accepted at %d", n)
		}
	}
	for name, data := range map[string][]byte{
		"trailing": append(bytes.Clone(wire), 0), "oversize": make([]byte, MaxFleetPayloadBytes+1),
		"arbitrary": []byte("arbitrary signing payload"), "sshsig": []byte("SSHSIG"), "bad length": {255, 255, 255, 255},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ValidateFleetUserAuth(data, binding, "deploy", key.PublicKey(), host.PublicKey(), 0); !errors.Is(err, ErrFleetUserAuth) {
				t.Fatalf("invalid encoding accepted: %v", err)
			}
		})
	}
	for name, invalidBinding := range map[string]FleetSessionBinding{
		"unbound": {}, "wrong initial host": {HostKey: other.PublicKey().Marshal(), SessionID: binding.SessionID},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ValidateFleetUserAuth(wire, invalidBinding, "deploy", key.PublicKey(), host.PublicKey(), 0); !errors.Is(err, ErrFleetUserAuth) {
				t.Fatalf("invalid binding accepted: %v", err)
			}
		})
	}
	if _, err := ValidateFleetUserAuth(wire, binding, "deploy", key.PublicKey(), other.PublicKey(), 0); !errors.Is(err, ErrFleetUserAuth) {
		t.Fatalf("wrong configured pin accepted: %v", err)
	}
	for _, authority := range []struct {
		username string
		key      ssh.PublicKey
		host     ssh.PublicKey
	}{
		{"", key.PublicKey(), host.PublicKey()},
		{"root", key.PublicKey(), host.PublicKey()},
		{"deploy", nil, host.PublicKey()},
		{"deploy", key.PublicKey(), nil},
		{"deploy", other.PublicKey(), host.PublicKey()},
	} {
		if _, err := ValidateFleetUserAuth(wire, binding, authority.username, authority.key, authority.host, 0); !errors.Is(err, ErrFleetUserAuth) {
			t.Fatalf("missing or mismatched authority accepted: %v", err)
		}
	}
	for _, flags := range []agent.SignatureFlags{1, 2, 4, 6, 8} {
		if _, err := ValidateFleetUserAuth(wire, binding, "deploy", key.PublicKey(), host.PublicKey(), flags); !errors.Is(err, ErrFleetUserAuth) {
			t.Fatalf("non-RSA flags %d accepted: %v", flags, err)
		}
	}
	rsaKey := fleetTestSigner(t, ssh.KeyAlgoRSA)
	for _, algorithm := range []string{ssh.KeyAlgoRSA, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512, "unknown"} {
		for _, flags := range []agent.SignatureFlags{0, 1, 2, 4, 6, 8} {
			data := ssh.Marshal(fleetTestAuth(binding, rsaKey.PublicKey(), algorithm))
			_, err := ValidateFleetUserAuth(data, binding, "deploy", rsaKey.PublicKey(), host.PublicKey(), flags)
			wantValid := algorithm == ssh.KeyAlgoRSASHA256 && flags == 2 || algorithm == ssh.KeyAlgoRSASHA512 && flags == 4
			if (err == nil) != wantValid {
				t.Fatalf("RSA algorithm %s flags %d: %v", algorithm, flags, err)
			}
		}
	}
}
