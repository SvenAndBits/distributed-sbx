package sshkeys

import (
	"bytes"
	"errors"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// MaxFleetPayloadBytes bounds untrusted agent data before key parsing or crypto.
const MaxFleetPayloadBytes = 64 << 10

// SSH_MSG_USERAUTH_REQUEST is defined by RFC 4252 section 5.
const fleetUserAuthRequest = 50

var (
	ErrFleetSessionBind = errors.New("invalid Fleet SSH session binding")
	ErrFleetUserAuth    = errors.New("invalid Fleet host-bound SSH authentication request")
)

// FleetSessionBinding contains a verified host proof, not a grant or proof of a
// live connection. The caller owns this state per agent socket, rejects rebinding
// and retires it on close. Neither the forwarding flag nor topic identity is signed.
type FleetSessionBinding struct {
	HostKey   []byte
	SessionID []byte
}

// ValidateFleetSessionBind validates the extension data following the
// session-bind@openssh.com extension name (without agent framing or the name).
// The KEX signature proves only that the supplied host key signed the session ID;
// ValidateFleetUserAuth separately checks that key against the configured pin.
func ValidateFleetSessionBind(data []byte) (FleetSessionBinding, error) {
	// Caller validation: bound parsing and verification work for untrusted agent input.
	if len(data) > MaxFleetPayloadBytes {
		return FleetSessionBinding{}, ErrFleetSessionBind
	}
	var message struct {
		HostKey   []byte
		SessionID []byte
		Signature []byte
		Forward   byte
	}
	// Caller validation: only direct authentication bindings, with no trailing bytes.
	if ssh.Unmarshal(data, &message) != nil || message.Forward != 0 || len(message.SessionID) == 0 {
		return FleetSessionBinding{}, ErrFleetSessionBind
	}
	host, err := fleetRawKey(message.HostKey)
	if err != nil {
		return FleetSessionBinding{}, ErrFleetSessionBind
	}
	var signature ssh.Signature
	// Caller validation: reject malformed signatures, unsupported formats and RSA SHA-1.
	if ssh.Unmarshal(message.Signature, &signature) != nil || len(signature.Rest) != 0 || !fleetSignatureAlgorithm(host, signature.Format) {
		return FleetSessionBinding{}, ErrFleetSessionBind
	}
	if host.Verify(message.SessionID, &signature) != nil {
		return FleetSessionBinding{}, ErrFleetSessionBind
	}
	return FleetSessionBinding{
		HostKey: bytes.Clone(message.HostKey), SessionID: bytes.Clone(message.SessionID),
	}, nil
}

// ValidateFleetUserAuth checks exactly the host-bound SSH userauth signing data
// against a previously verified same-socket binding and authoritative machine
// account, credential and host pin. It returns an owned copy to pass to Sign with
// the same flags after authorization. It does not grant access or manage sockets.
func ValidateFleetUserAuth(data []byte, binding FleetSessionBinding, username string, credential, pinnedHost ssh.PublicKey, flags agent.SignatureFlags) ([]byte, error) {
	// Caller validation: refuse missing authority/binding and oversized agent input.
	if len(data) > MaxFleetPayloadBytes || len(binding.SessionID) == 0 || username == "" || credential == nil || pinnedHost == nil {
		return nil, ErrFleetUserAuth
	}
	var message struct {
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
	// Caller validation: signatures are restricted to the exact userauth schema,
	// account, session and host-bound method; ordinary publickey and SSHSIG are denied.
	if ssh.Unmarshal(data, &message) != nil || message.Type != fleetUserAuthRequest || message.Signed != 1 ||
		message.Service != "ssh-connection" || message.Method != "publickey-hostbound-v00@openssh.com" ||
		message.Username != username || !bytes.Equal(message.SessionID, binding.SessionID) {
		return nil, ErrFleetUserAuth
	}
	key, keyErr := fleetRawKey(message.Key)
	host, hostErr := fleetRawKey(message.HostKey)
	// Caller validation: raw supported keys must match both authoritative keys and
	// the initial KEX host key, not client-supplied labels or certificate identities.
	if keyErr != nil || hostErr != nil || !supported(credential) || !supported(pinnedHost) ||
		!bytes.Equal(key.Marshal(), credential.Marshal()) || !bytes.Equal(host.Marshal(), pinnedHost.Marshal()) ||
		!bytes.Equal(message.HostKey, binding.HostKey) {
		return nil, ErrFleetUserAuth
	}
	// Caller validation: select exactly the algorithm Sign will use, with no weak
	// RSA default, ambiguous flag combination or unknown flag bits.
	if !fleetSignatureAlgorithm(key, message.Algorithm) {
		return nil, ErrFleetUserAuth
	}
	var expected agent.SignatureFlags
	switch message.Algorithm {
	case ssh.KeyAlgoRSASHA256:
		expected = agent.SignatureFlagRsaSha256
	case ssh.KeyAlgoRSASHA512:
		expected = agent.SignatureFlagRsaSha512
	}
	if flags != expected {
		return nil, ErrFleetUserAuth
	}
	return bytes.Clone(data), nil
}

func fleetRawKey(blob []byte) (ssh.PublicKey, error) {
	key, err := ssh.ParsePublicKey(blob)
	// Caller validation: certificates, unsupported keys and noncanonical encodings
	// cannot act as raw Fleet identities, even when a library accepts their encoding.
	if err != nil || !supported(key) || !bytes.Equal(blob, key.Marshal()) {
		return nil, ErrUnsupportedKey
	}
	return key, nil
}

func fleetSignatureAlgorithm(key ssh.PublicKey, algorithm string) bool {
	if key.Type() == ssh.KeyAlgoRSA {
		return algorithm == ssh.KeyAlgoRSASHA256 || algorithm == ssh.KeyAlgoRSASHA512
	}
	return supported(key) && algorithm == key.Type()
}
