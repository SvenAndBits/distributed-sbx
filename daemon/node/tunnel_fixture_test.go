package node_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// startControlTunnel connects both real endpoints. The caller must defer stop
// before canceling ctx or closing the listener or the target HTTP server.
func startControlTunnel(t *testing.T, ctx context.Context, listener *tunnel.Listener, target string) (*tunnel.Uplink, func()) {
	t.Helper()
	tunnelCtx, cancel := context.WithCancel(ctx)
	accepted := make(chan *websocket.Conn, 1)
	started := make(chan struct{})
	handlerDone := make(chan struct{})
	served := make(chan error, 1)
	socket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		defer close(handlerDone)
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			served <- err
			return
		}
		accepted <- ws
		served <- listener.Serve(tunnelCtx, ws)
	}))
	up := &tunnel.Uplink{}
	client := &tunnel.Client{Hub: "ws" + strings.TrimPrefix(socket.URL, "http"), Target: target, Uplink: up}
	stopped := make(chan error, 1)
	go func() { stopped <- client.Run(tunnelCtx) }()
	var peer *websocket.Conn
	var nodeErr error
	nodeStopped := false
	stop := func() {
		t.Helper()
		defer cancel()
		normalClosed := false
		if peer != nil {
			if err := peer.Close(websocket.StatusNormalClosure, ""); err != nil {
				t.Errorf("close tunnel socket normally: %v", err)
			} else {
				normalClosed = true
			}
		}
		// Failed setup or handshake cannot complete the normal protocol; cancel
		// the owned endpoints before joining, including a late accepted socket.
		if !normalClosed {
			cancel()
			if err := listener.Close(); err != nil {
				t.Errorf("close hub tunnel listener: %v", err)
			}
		}
		if !nodeStopped {
			nodeErr = <-stopped
		}
		if nodeErr != nil {
			t.Errorf("stop node tunnel: %v", nodeErr)
		}
		if !normalClosed {
			socket.Close()
		}
		// A failed dial may never enter the handler; Server.Close above has
		// stopped admission in that case. Join only an acquired handler.
		select {
		case <-started:
			<-handlerDone
			err := <-served
			// Close can consume the peer's close frame before Serve reads it.
			// Only our successful normal handshake permits local net.ErrClosed;
			// a live peer EOF or any other tunnel error must still fail.
			if err != nil && (!normalClosed || !errors.Is(err, net.ErrClosed)) {
				t.Errorf("stop hub tunnel: %v", err)
			}
		default:
		}
		if normalClosed {
			socket.Close()
		}
	}
	ready := false
	defer func() {
		// Fatal setup assertions still drain the client and any acquired handler.
		if !ready {
			stop()
		}
	}()
	select {
	case peer = <-accepted:
	case nodeErr = <-stopped:
		nodeStopped = true
		t.Fatalf("node tunnel stopped before connection: %v", nodeErr)
	case <-ctx.Done():
		t.Fatalf("accept tunnel socket: %v", ctx.Err())
	}
	if err := up.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	ready = true
	return up, stop
}
