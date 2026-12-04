package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
	"github.com/coder/websocket"
)

func TestRegistryCredentialTunnelCarriesVaultRequirement(t *testing.T) {
	// Not t.Context(): it is cancelled before the cleanup runs, which would end
	// the tunnel under the HTTP server (see hubOverTunnel).
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	t.Cleanup(cancel)
	listener, err := tunnel.Listen(ctx, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	const topic = "topic &requireVault=false"
	const host = "registry.example:443"
	const operation = "op_current &requireVault=false"
	var approved atomic.Bool
	type request struct {
		required    bool
		operationID string
	}
	seen := make(chan request, 5)
	hub := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/registry-credential" || q.Get("topic") != topic || q.Get("host") != host {
			t.Error("wrong registry credential route or unescaped authority")
		}
		required := q.Get("requireVault") == "true"
		if q.Has("requireVault") && !required {
			t.Error("nonrestrictive registry request should omit requireVault")
		}
		if q.Has("operationId") && q.Get("operationId") == "" {
			t.Error("operation-free registry request should omit operationId")
		}
		seen <- request{required, q.Get("operationId")}
		if required && (!approved.Load() || q.Get("operationId") != operation) {
			w.WriteHeader(http.StatusForbidden)
			if _, err := w.Write([]byte(`{"error":"source-secret-not-for-node-errors"}`)); err != nil {
				t.Error(err)
			}
			return
		}
		username := "saved-static"
		var expiresAt time.Time
		if required {
			username = "oauth2accesstoken"
			expiresAt = time.Now().Add(time.Hour).UTC()
		}
		if err := json.NewEncoder(w).Encode(struct {
			Username  string    `json:"username"`
			Token     string    `json:"token"`
			ExpiresAt time.Time `json:"expiresAt"`
		}{username, "credential", expiresAt}); err != nil {
			t.Error(err)
		}
	})}
	hubDone := make(chan error, 1)
	go func() { hubDone <- hub.Serve(listener.Streams()) }()
	served := make(chan error, 1)
	accepted := make(chan *websocket.Conn, 1)
	socket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		accepted <- ws
		served <- listener.Serve(ctx, ws)
	}))
	t.Cleanup(socket.Close)
	nodeAPI := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(nodeAPI.Close)
	up := &tunnel.Uplink{}
	client := &tunnel.Client{Hub: "ws" + strings.TrimPrefix(socket.URL, "http"), Target: nodeAPI.Listener.Addr().String(), Uplink: up}
	clientDone := make(chan error, 1)
	go func() { clientDone <- client.Run(ctx) }()
	t.Cleanup(func() {
		defer cancel()
		if err := hub.Close(); err != nil {
			t.Error(err)
		}
		// Join both tunnel endpoints before cancelling their contexts, so the
		// remote client must observe the normal close handshake.
		closedLocally := false
		select {
		case ws := <-accepted:
			if err := ws.Close(websocket.StatusNormalClosure, ""); err != nil {
				t.Error(err)
			} else {
				closedLocally = true
			}
		case <-time.After(5 * time.Second):
			t.Error("tunnel WebSocket was not accepted")
		}
		select {
		case err := <-served:
			// Local WebSocket Close competes with Serve for the reader lock. If
			// Close consumes the peer's close frame, Serve sees net.ErrClosed
			// instead. Only a successful local close permits that result.
			if err != nil && (!closedLocally || !errors.Is(err, net.ErrClosed)) {
				t.Errorf("tunnel listener: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("tunnel listener did not stop")
		}
		for name, done := range map[string]<-chan error{"HTTP server": hubDone, "tunnel client": clientDone} {
			select {
			case err := <-done:
				if err != nil && (name != "HTTP server" || !errors.Is(err, http.ErrServerClosed)) {
					t.Errorf("%s: %v", name, err)
				}
			case <-time.After(5 * time.Second):
				t.Errorf("%s did not stop", name)
			}
		}
	})
	ready, readyCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readyCancel()
	if err := up.WaitConnected(ready); err != nil {
		t.Fatal(err)
	}
	fetch := newRegistryCredentials(up)
	credential, err := fetch(ctx, topic, "", host, false)
	if err != nil || !credential.Present || credential.Username != "saved-static" {
		t.Fatalf("static lookup: %v", err)
	}
	if request := <-seen; request.required || request.operationID != "" {
		t.Fatal("static lookup acquired vault or operation authority")
	}
	credential, err = fetch(ctx, topic, operation, host, true)
	if err == nil || credential.Present || credential.Token != "" || strings.Contains(err.Error(), "source-secret") {
		t.Fatal("mapped refusal fell back to credentials or leaked the response")
	}
	if request := <-seen; !request.required || request.operationID != operation {
		t.Fatal("mapped lookup lost its vault requirement or operation identity")
	}
	approved.Store(true)
	credential, err = fetch(ctx, topic, operation, host, true)
	if err != nil || credential.Username != "oauth2accesstoken" || credential.ExpiresAt.IsZero() {
		t.Fatalf("approved cloud lookup: %v", err)
	}
	if request := <-seen; !request.required || request.operationID != operation {
		t.Fatal("approved lookup lost its vault requirement or operation identity")
	}
	credential, err = fetch(ctx, topic, "op_old", host, true)
	if err == nil || credential.Present || credential.Token != "" {
		t.Fatal("old operation borrowed a current operation's cloud credential")
	}
	if request := <-seen; !request.required || request.operationID != "op_old" {
		t.Fatal("old operation was retargeted in transit")
	}
	credential, err = fetch(ctx, topic, "", host, true)
	if err == nil || credential.Present || credential.Token != "" {
		t.Fatal("operation-free lookup borrowed a mapped cloud credential")
	}
	if request := <-seen; !request.required || request.operationID != "" {
		t.Fatal("operation-free request acquired an implicit operation")
	}
}
