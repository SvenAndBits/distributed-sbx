package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// Real broker socket -> node notice producer -> retained outbox -> enrollment
// tunnel -> hub reconciliation and SQLite. No VM is involved in notice delivery.
func TestCredentialNoticesReconnect(t *testing.T) {
	const testTimeout = 30 * time.Second
	// Fixture migration uses the package's test budget, not the wire deadline.
	db := storetest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	await := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("notice reconnect synchronization timed out")
		}
	}
	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)
	hub := &api.API{Store: db, Nodes: registry}
	t.Cleanup(hub.Stop)
	type connection struct {
		registered <-chan struct{}
		proceed    chan struct{}
		ready      <-chan struct{}
	}
	connections := make(chan connection, 8)
	arrivals := make(chan struct{}, 16)
	deliveries := make(chan protocol.Notice, 16)
	disconnected := make(chan struct{}, 8)
	enroller := &nodes.Enroller{
		Store: db, Registry: registry,
		OnConnect: func(current nodes.Connected, registered <-chan struct{}) <-chan struct{} {
			// Hold the real reconciliation gate until replay has reached the hub.
			// This exercises the ordering between cleanup and early publication.
			proceed := make(chan struct{})
			ready := hub.NodeConnected(current, proceed)
			connections <- connection{registered, proceed, ready}
			return ready
		},
		OnDisconnect: func(nodes.Connected) { disconnected <- struct{}{} },
		Reports: func(current nodes.Connected) http.Handler {
			next := hub.ReportsForConnection(current)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/notices" {
					next.ServeHTTP(w, r)
					return
				}
				var body bytes.Buffer
				r.Body = struct {
					io.Reader
					io.Closer
				}{io.TeeReader(r.Body, &body), r.Body}
				arrivals <- struct{}{}
				next.ServeHTTP(w, r)
				var notice protocol.Notice
				if err := json.Unmarshal(body.Bytes(), &notice); err != nil {
					t.Error(err)
					return
				}
				deliveries <- notice
			})
		},
	}
	hubServer := httptest.NewServer(enroller)
	t.Cleanup(hubServer.Close)
	issued, err := db.CreateEnrollmentToken(ctx, store.TokenGrant{Uses: 1})
	if err != nil {
		t.Fatal(err)
	}
	uplink := &tunnel.Uplink{}
	outbox := hublink.NewNoticeReporter(ctx, hublink.NewControl(uplink), uplink, nil)
	t.Cleanup(outbox.Close)
	n, err := node.New(node.Config{ID: "node_notices", Cols: 80, Rows: 24, AnnounceNotice: outbox.Report})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close() })
	producer := newCredentialNotices(n.Notify)
	nodeServer := httptest.NewServer((&httpapi.Server{Node: n, Token: "fixture"}).Handler())
	t.Cleanup(nodeServer.Close)
	ready := make(chan struct{}, 8)
	link := &hublink.Link{
		Hub:    "ws" + strings.TrimPrefix(hubServer.URL, "http"),
		Target: strings.TrimPrefix(nodeServer.URL, "http://"), Token: issued.Token,
		CredentialPath: filepath.Join(t.TempDir(), "credentials.json"), Uplink: uplink,
		// Each connection is explicitly driven so conditions can change offline.
		RetryDelay: testTimeout, RetryMax: testTimeout,
		Describe: protocol.EnrollRequest{InstanceID: n.InstanceID(), Name: "fixture", Token: "fixture", Platform: "test"},
		Enrolled: n.Adopt,
		Ready: func(connection context.Context) {
			producer.replay(func(active []protocol.Notice) { outbox.Ready(connection, active) })
			ready <- struct{}{}
		},
	}
	connect := func(publications int) context.CancelFunc {
		t.Helper()
		connectionCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- link.Run(connectionCtx) }()
		var current connection
		select {
		case current = <-connections:
		case <-ctx.Done():
			t.Fatal("node did not connect")
		}
		await(current.registered)
		await(ready)
		if publications > 0 {
			await(arrivals)
		}
		close(current.proceed)
		await(current.ready)
		for range publications {
			select {
			case <-deliveries:
			case <-ctx.Done():
				t.Fatal("notice was not delivered after reconnect")
			}
		}
		// Drain arrival observations corresponding to deliveries, not events.
		for range max(0, publications-1) {
			await(arrivals)
		}
		return func() {
			registry.Disconnect(n.ID())
			await(disconnected)
			stop()
			select {
			case err := <-done:
				if err != nil && connectionCtx.Err() == nil {
					t.Error(err)
				}
			case <-ctx.Done():
				t.Fatal("node tunnel did not stop")
			}
		}
	}
	assertConditions := func(keys ...string) {
		t.Helper()
		actual, err := db.NodeNotices(ctx, n.ID())
		if err != nil {
			t.Fatal(err)
		}
		if len(actual) != len(keys) {
			t.Fatalf("open notices = %+v, want %v", actual, keys)
		}
		for _, key := range keys {
			found := false
			for _, notice := range actual {
				if notice.Key == key {
					found = true
					if notice.Count != 1 {
						t.Fatalf("condition published more than once in one connection: %+v", notice)
					}
				}
			}
			if !found {
				t.Fatalf("missing %s in %+v", key, actual)
			}
		}
	}

	home := t.TempDir()
	file := filepath.Join(home, "grant.json")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const healthy = `{"oauth":{"access":"fixture-access","refresh":"fixture-refresh"}}`
	write(healthy)
	grants, err := oauthgrant.NewStore(&sandbox.Catalog{Services: map[string]sandbox.Service{
		"claude": {OAuth: &sandbox.OAuthService{Source: &sandbox.GrantFile{Path: file, Object: "oauth", Access: "access", Refresh: "refresh"}}},
	}}, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	sentinels, err := oauthgrant.NewSentinelStore(home)
	if err != nil {
		t.Fatal(err)
	}
	minted, err := oauthgrant.NewMintStore(home)
	if err != nil {
		t.Fatal(err)
	}
	socketDir, err := os.MkdirTemp("", "notice-reconnect-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "broker.sock")
	broker, err := oauthgrant.Listen(ctx, socket, grants, sentinels, minted)
	if err != nil {
		t.Fatal(err)
	}
	broker.Notify = producer.grant
	brokerDone := make(chan error, 1)
	go func() { brokerDone <- broker.Serve(ctx) }()
	t.Cleanup(func() {
		if err := broker.Close(); err != nil {
			t.Error(err)
		}
		if err := <-brokerDone; err != nil {
			t.Error(err)
		}
	})
	request := func(action string, generation uint64) oauthgrant.Response {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close() //nolint:errcheck // response decode establishes completion
		deadline, _ := ctx.Deadline()
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(conn).Encode(oauthgrant.Request{Action: action, GrantID: "tpc_notice/claude", Generation: generation, Access: "new-access", Refresh: "new-refresh"}); err != nil {
			t.Fatal(err)
		}
		var response oauthgrant.Response
		if err := json.NewDecoder(conn).Decode(&response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	loaded := request("load", 0)
	if loaded.Error != "" || loaded.Generation == 0 {
		t.Fatal("precondition: healthy grant did not load")
	}
	write("{malformed")
	if response := request("commit", loaded.Generation); response.Error != "grant_unavailable" {
		t.Fatal("malformed commit did not report a write failure")
	}
	write(healthy)
	for range 3 {
		if response := request("load", 0); response.Error != "" {
			t.Fatal("read recovery failed")
		}
	}
	// Failure before readiness is one event, even when replay meets it in flight.
	stop := connect(1)
	assertConditions("grant-write-failed:claude")
	stop()
	// Hub cleanup closes the old row; an unresolved write failure returns once.
	stop = connect(1)
	assertConditions("grant-write-failed:claude")
	stop()
	// Change conditions while disconnected: resolve the write, then fail a read.
	if response := request("commit", loaded.Generation); response.OK == nil || !*response.OK {
		t.Fatal("write did not recover while disconnected")
	}
	write("{malformed")
	for range 3 {
		if response := request("load", 0); response.Error != "grant_unavailable" {
			t.Fatal("malformed read did not fail")
		}
	}
	stop = connect(2) // pending write clear and active read failure
	assertConditions("grant-unavailable:claude")
	write(healthy)
	if response := request("load", 0); response.Error != "" {
		t.Fatal("read did not recover")
	}
	await(arrivals)
	select {
	case notice := <-deliveries:
		if !notice.Cleared || notice.Key != "grant-unavailable:claude" {
			t.Fatalf("read recovery = %+v", notice)
		}
	case <-ctx.Done():
		t.Fatal("read recovery was not delivered")
	}
	assertConditions()
	stop()
	stop = connect(0)
	assertConditions()
	// The hub may have committed a recovery just before the old tunnel closed,
	// without its acknowledgment reaching the outbox. Retrying that clear is
	// valid; replaying the resolved failure is not.
	select {
	case notice := <-deliveries:
		if !notice.Cleared {
			t.Fatalf("resolved failure was replayed: %+v", notice)
		}
	default:
	}
	stop()
}
