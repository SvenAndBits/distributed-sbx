// Package sshagent transports bounded SSH agent list/sign messages. It holds no
// private keys and makes no authorization decisions on behalf of the signer.
package sshagent

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

// An idle broker stays reusable across hub outages. Once any byte arrives, the
// complete frame has a deadline: a peer cannot pin an allocation with a prefix.
func readConnFrame(ctx context.Context, conn net.Conn) ([]byte, error) {
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return nil, transportError(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, transportError(err)
	}
	var first [1]byte
	if _, err := io.ReadFull(conn, first[:]); err != nil {
		return nil, transportError(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(ExchangeTimeout)); err != nil {
		return nil, transportError(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, transportError(err)
	}
	return ReadFrame(io.MultiReader(bytes.NewReader(first[:]), conn))
}

const (
	MaxFrame           = 256 * 1024
	MaxClients         = 8
	ExchangeTimeout    = 10 * time.Second
	HandshakeTimeout   = 5 * time.Second
	SocketName         = "agent.sock"
	AnnouncementPrefix = "distributed-ssh-agent-v1 "
	MaxAnnouncement    = 64
	brokerHello        = "distributed-ssh-broker-v1"
	brokerApplied      = "applied"
	brokerReady        = "ready"
)

// ReadFrame checks the peer's length before allocating, including empty frames.
func ReadFrame(r io.Reader) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, transportError(err)
	}
	n := binary.BigEndian.Uint32(header[:])
	// Defend allocation against local clients and a malformed broker.
	if n == 0 || n > MaxFrame {
		return nil, errors.New("agent frame length outside bound")
	}
	p := make([]byte, int(n))
	_, err := io.ReadFull(r, p)
	return p, transportError(err)
}

func WriteFrame(w io.Writer, p []byte) error {
	// Defend the peer's framing contract against an invalid caller response.
	if len(p) == 0 || len(p) > MaxFrame {
		return errors.New("agent frame length outside bound")
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(p)))
	for _, part := range [][]byte{header[:], p} {
		for len(part) > 0 {
			n, err := w.Write(part)
			if err != nil {
				return transportError(err)
			}
			if n == 0 {
				return io.ErrShortWrite
			}
			part = part[n:]
		}
	}
	return nil
}

// ValidRequest refuses mutations, extensions and legacy RSA/SHA-1 before relay.
// The signer must independently validate both the request and its authority.
func ValidRequest(p []byte) bool {
	// Defend parsing against malformed local client frames.
	if len(p) == 0 || len(p) > MaxFrame {
		return false
	}
	switch p[0] {
	case 11: // SSH_AGENTC_REQUEST_IDENTITIES
		return len(p) == 1
	case 13: // SSH_AGENTC_SIGN_REQUEST
		var req struct {
			Key, Data []byte
			Flags     uint32
		}
		if ssh.Unmarshal(p[1:], &req) != nil {
			return false
		}
		key, err := ssh.ParsePublicKey(req.Key)
		if err != nil {
			return false
		}
		if key.Type() == ssh.KeyAlgoRSA {
			return req.Flags == 2 || req.Flags == 4
		}
		return req.Flags == 0
	default:
		return false
	}
}

func validResponse(request, response []byte) bool {
	// Defend local clients from a corrupt/mismatched broker response.
	if len(response) == 0 || len(response) > MaxFrame {
		return false
	}
	return (response[0] == 5 && len(response) == 1) ||
		(request[0] == 11 && response[0] == 12) || (request[0] == 13 && response[0] == 14)
}
