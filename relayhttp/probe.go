// Package relayhttp contains the HTTP transport rules shared by relay hops.
package relayhttp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

const (
	TLSRecordHeaderSize = 5
	probeTimeout        = 3 * time.Second
	probeHeaderLimit    = 64 * 1024
)

// ProbeScheme selects plaintext only after a valid HTTP response, never merely
// because TLS failed. The caller's dialer establishes local-target authority.
func ProbeScheme(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), address, publicHost string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*probeTimeout)
	defer cancel()
	connection, err := dial(ctx, "tcp", address)
	if err != nil {
		return "", fmt.Errorf("dial relay probe: %w", err)
	}
	observed := &probeConn{Conn: connection}
	// Targets are explicitly authorized local applications, including self-signed TLS.
	client := tls.Client(observed, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // topic-owned local TLS
	tlsCtx, cancelTLS := context.WithTimeout(ctx, probeTimeout)
	err = client.HandshakeContext(tlsCtx)
	cancelTLS()
	_ = connection.Close()
	if err == nil {
		return "https", nil
	}
	if len(observed.prefix) > 0 && observed.prefix[0] >= 20 && observed.prefix[0] <= 23 {
		return "", fmt.Errorf("probing target TLS: %w", err)
	}
	var record tls.RecordHeaderError
	var timeout net.Error
	nonTLS := errors.As(err, &record) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || (errors.As(err, &timeout) && timeout.Timeout())
	if !nonTLS {
		return "", fmt.Errorf("probing target TLS: %w", err)
	}
	transport := &http.Transport{DialContext: dial, DisableKeepAlives: true, ResponseHeaderTimeout: probeTimeout, MaxResponseHeaderBytes: probeHeaderLimit}
	defer transport.CloseIdleConnections()
	request, requestErr := http.NewRequestWithContext(ctx, http.MethodHead, "http://"+address+"/", nil)
	if requestErr != nil {
		return "", fmt.Errorf("building relay probe: %w", requestErr)
	}
	if publicHost != "" {
		request.Host = publicHost
	}
	response, httpErr := transport.RoundTrip(request)
	if httpErr != nil {
		return "", fmt.Errorf("probing target TLS: %w; probing target HTTP: %w", err, httpErr)
	}
	if err := response.Body.Close(); err != nil {
		return "", fmt.Errorf("closing HTTP probe: %w", err)
	}
	return "http", nil
}

type probeConn struct {
	net.Conn
	prefix []byte
}

func (c *probeConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.prefix = append(c.prefix, p[:min(n, TLSRecordHeaderSize-len(c.prefix))]...)
	if err != nil {
		return n, fmt.Errorf("read relay probe: %w", err)
	}
	return n, nil
}
