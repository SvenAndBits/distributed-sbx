package sshagent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"
)

// Handler executes exactly one request. It must honor cancellation; errors become
// ordinary agent failure responses, allowing a later request after hub recovery.
type Handler func(context.Context, []byte) ([]byte, error)

// ConnectBroker completes application acknowledgment before the helper opens its
// Unix socket. The caller owns conn and must retain it for ServeBroker's lifetime.
func ConnectBroker(ctx context.Context, conn net.Conn, apply func(context.Context) error) (result error) {
	stop := interruptOnCancel(ctx, conn)
	defer func() { result = errors.Join(result, stop()) }()
	if err := conn.SetDeadline(time.Now().Add(HandshakeTimeout)); err != nil {
		return fmt.Errorf("setting broker handshake deadline: %w", err)
	}
	p, err := ReadFrame(conn)
	if err != nil {
		return err
	}
	// Defend the versioned broker handshake against competing guest clients.
	if string(p) != brokerHello {
		return errors.New("invalid agent broker handshake")
	}
	if err := apply(ctx); err != nil {
		return err
	}
	if err := WriteFrame(conn, []byte(brokerApplied)); err != nil {
		return err
	}
	p, err = ReadFrame(conn)
	if err != nil {
		return err
	}
	if string(p) != brokerReady {
		return errors.New("agent socket not ready")
	}
	return transportError(conn.SetDeadline(time.Time{}))
}

// ServeBroker serializes requests with no replay. validate fences the VM binding
// both before the signer runs and immediately before delivering its response.
// On any transport ambiguity the owner must retire this connection.
func ServeBroker(ctx context.Context, conn net.Conn, validate func(context.Context) error, handle Handler) (result error) {
	stop := interruptOnCancel(ctx, conn)
	defer func() { result = errors.Join(result, stop()) }()
	for {
		p, err := readConnFrame(ctx, conn)
		if err != nil {
			return err
		}
		if !ValidRequest(p) {
			return errors.New("invalid broker agent request")
		}
		request, cancel := context.WithTimeout(ctx, ExchangeTimeout)
		err = validate(request)
		if err != nil {
			cancel()
			return err
		}
		response, callErr := handle(request, p)
		if callErr != nil {
			response = []byte{5}
		}
		err = validate(request)
		if err == nil {
			err = request.Err()
		}
		if err == nil && !validResponse(p, response) {
			err = errors.New("invalid signer response")
		}
		if err == nil {
			err = conn.SetWriteDeadline(time.Now().Add(ExchangeTimeout))
		}
		if err == nil {
			err = WriteFrame(conn, response)
		}
		cancel()
		if err != nil {
			return err
		}
	}
}

// Synchronize the cancellation callback before returning, so a late callback
// cannot expire a connection after its owner has completed the handshake.
func interruptOnCancel(ctx context.Context, conn net.Conn) func() error {
	done := make(chan struct{})
	var err error
	stop := context.AfterFunc(ctx, func() { err = conn.SetDeadline(time.Now()); close(done) })
	return func() error {
		if !stop() {
			<-done
		}
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		return transportError(err)
	}
}

func transportError(err error) error {
	if err != nil {
		return fmt.Errorf("SSH agent transport: %w", err)
	}
	return nil
}
