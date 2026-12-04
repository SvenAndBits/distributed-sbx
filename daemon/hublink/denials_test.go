package hublink

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

const denialTestTimeout = 5 * time.Second

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestDenialReporterDeliversTheLatestAggregateAfterReconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	uplink := &tunnel.Uplink{}
	control := NewControl(uplink)
	transport := control.client.Transport
	firstAttempt := make(chan error, 1)
	control.client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		response, err := transport.RoundTrip(request)
		select {
		case firstAttempt <- err:
		default:
		}
		return response, err
	})

	reporter := NewDenialReporter(ctx, control, uplink, nil)
	t.Cleanup(reporter.Close)
	reporter.Report(protocol.TopicDenials{
		TopicID: "top_vm", Hosts: []protocol.DeniedHost{{Peer: "old.example", Count: 1}},
	})

	select {
	case err := <-firstAttempt:
		if err == nil {
			t.Fatal("the disconnected report unexpectedly succeeded")
		}
	case <-time.After(denialTestTimeout):
		t.Fatal("the reporter did not try the disconnected tunnel")
	}

	// Coalesce while disconnected. The retained map is bounded at one complete
	// report for this topic, and reconnection must deliver the newest one without
	// another denial event.
	for count := 2; count <= 4; count++ {
		reporter.Report(protocol.TopicDenials{
			TopicID: "top_vm",
			Hosts:   []protocol.DeniedHost{{Peer: "latest.example", Count: count}},
		})
	}
	reporter.mu.Lock()
	if len(reporter.pending) != 1 || reporter.pending["top_vm"].report.Hosts[0].Count != 4 {
		t.Fatalf("pending = %+v, want one latest report for top_vm", reporter.pending)
	}
	reporter.mu.Unlock()

	received := make(chan protocol.TopicDenials, 1)
	_, _ = connectReportTunnel(t, ctx, uplink, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report protocol.TopicDenials
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Errorf("decode report: %v", err)
			http.Error(w, "bad report", http.StatusBadRequest)
			return
		}
		received <- report
		w.WriteHeader(http.StatusNoContent)
	}))

	select {
	case report := <-received:
		if len(report.Hosts) != 1 || report.Hosts[0].Peer != "latest.example" ||
			report.Hosts[0].Count != 4 {
			t.Fatalf("delivered = %+v, want the newest disconnected aggregate", report)
		}
	case <-time.After(denialTestTimeout):
		t.Fatal("the retained report did not arrive after tunnel reconnection")
	}
}

func TestDenialReporterContinuesPastAPermanentlyRejectedTopic(t *testing.T) {
	received := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report protocol.TopicDenials
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Errorf("decode report: %v", err)
		}
		received <- report.TopicID
		if report.TopicID == "top_deleted" {
			http.Error(w, `{"error":"topic not found"}`, http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithCancel(t.Context())
	reporter := NewDenialReporter(
		ctx, &Control{client: server.Client(), baseURL: server.URL}, &tunnel.Uplink{}, nil,
	)
	t.Cleanup(func() {
		cancel()
		reporter.Close()
	})
	reporter.Report(protocol.TopicDenials{TopicID: "top_deleted"})
	reporter.Report(protocol.TopicDenials{TopicID: "top_live"})

	seen := map[string]bool{}
	for len(seen) < 2 {
		select {
		case topic := <-received:
			seen[topic] = true
		case <-time.After(denialTestTimeout):
			t.Fatalf("received reports for %v, want deleted and live topics", seen)
		}
	}
	reporter.Report(protocol.TopicDenials{TopicID: "top_followup"})
	for !seen["top_followup"] {
		select {
		case topic := <-received:
			seen[topic] = true
		case <-time.After(denialTestTimeout):
			t.Fatalf("follow-up was blocked; received reports for %v", seen)
		}
	}
	deadline := time.Now().Add(denialTestTimeout)
	for {
		reporter.mu.Lock()
		_, followupPending := reporter.pending["top_followup"]
		_, deletedPending := reporter.pending["top_deleted"]
		reporter.mu.Unlock()
		if !followupPending {
			if deletedPending {
				t.Fatal("the permanently rejected topic remained pending")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the acknowledged follow-up remained pending")
		}
		runtime.Gosched()
	}
}

func TestDenialReporterDeliversAfterAnEstablishedTunnelReconnects(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	uplink := &tunnel.Uplink{}
	reporter := NewDenialReporter(ctx, NewControl(uplink), uplink, nil)
	t.Cleanup(reporter.Close)

	first := make(chan protocol.TopicDenials, 1)
	disconnect, disconnected := connectReportTunnel(t, ctx, uplink, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report protocol.TopicDenials
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Errorf("decode report: %v", err)
		}
		first <- report
		w.WriteHeader(http.StatusNoContent)
	}))
	reporter.Report(protocol.TopicDenials{
		TopicID: "top_vm", Hosts: []protocol.DeniedHost{{Peer: "first.example", Count: 1}},
	})
	select {
	case <-first:
	case <-time.After(denialTestTimeout):
		t.Fatal("the first connected report did not arrive")
	}

	disconnect()
	select {
	case <-disconnected:
	case <-time.After(denialTestTimeout):
		t.Fatal("the first tunnel did not disconnect")
	}
	if uplink.Connected() {
		t.Fatal("the first tunnel returned without releasing the uplink")
	}
	reporter.Report(protocol.TopicDenials{
		TopicID: "top_vm", Hosts: []protocol.DeniedHost{{Peer: "second.example", Count: 2}},
	})

	second := make(chan protocol.TopicDenials, 1)
	_, _ = connectReportTunnel(t, ctx, uplink, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report protocol.TopicDenials
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Errorf("decode report: %v", err)
		}
		second <- report
		w.WriteHeader(http.StatusNoContent)
	}))
	// At-least-once has a legitimate stale arrival here: when the disconnect
	// lands while the first report's acknowledgement is still in flight, the
	// reconnected tunnel may deliver that retry before the retained newer
	// report — the sibling older-ack test pins that the newer one still
	// follows. So the assertion is that the newer report arrives, not that
	// it arrives first.
	deadline := time.After(denialTestTimeout)
	for {
		select {
		case report := <-second:
			if len(report.Hosts) == 1 && report.Hosts[0].Peer == "second.example" {
				return
			}
			if len(report.Hosts) != 1 || report.Hosts[0].Peer != "first.example" {
				t.Fatalf("reconnected report = %+v, want the retained report or the first one's retry", report)
			}
		case <-deadline:
			t.Fatal("the report retained across reconnection did not arrive")
		}
	}
}

func TestOlderDenialAcknowledgementDoesNotEraseANewerReport(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	received := make(chan protocol.TopicDenials, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report protocol.TopicDenials
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Errorf("decode report: %v", err)
		}
		received <- report
		if report.Hosts[0].Count == 1 {
			close(started)
			<-release
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithCancel(t.Context())
	control := &Control{client: server.Client(), baseURL: server.URL}
	reporter := NewDenialReporter(ctx, control, &tunnel.Uplink{}, nil)
	t.Cleanup(func() {
		cancel()
		reporter.Close()
	})

	reporter.Report(protocol.TopicDenials{
		TopicID: "top_vm", Hosts: []protocol.DeniedHost{{Peer: "example.com", Count: 1}},
	})
	select {
	case <-started:
	case <-time.After(denialTestTimeout):
		t.Fatal("the first report never entered the Hub handler")
	}
	reporter.Report(protocol.TopicDenials{
		TopicID: "top_vm", Hosts: []protocol.DeniedHost{{Peer: "example.com", Count: 2}},
	})
	close(release)

	first := <-received
	if first.Hosts[0].Count != 1 {
		t.Fatalf("first report = %+v", first)
	}
	select {
	case second := <-received:
		if second.Hosts[0].Count != 2 {
			t.Fatalf("second report = %+v, want the newer aggregate", second)
		}
	case <-time.After(denialTestTimeout):
		t.Fatal("the older acknowledgement erased the newer pending report")
	}
}

func connectReportTunnel(
	t *testing.T, ctx context.Context, uplink *tunnel.Uplink, handler http.Handler,
) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	connectionCtx, disconnect := context.WithCancel(ctx)
	t.Cleanup(disconnect)

	listener, err := tunnel.Listen(ctx, "", nil)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	hub := &http.Server{Handler: handler, ReadHeaderTimeout: denialTestTimeout}
	go func() { _ = hub.Serve(listener.Streams()) }()
	t.Cleanup(func() { _ = hub.Close() })

	socket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = listener.Serve(r.Context(), ws)
	}))
	t.Cleanup(socket.Close)

	client := &tunnel.Client{
		Hub: "ws" + strings.TrimPrefix(socket.URL, "http"), Target: "127.0.0.1:1", Uplink: uplink,
	}
	disconnected := make(chan struct{})
	go func() {
		defer close(disconnected)
		_ = client.Run(connectionCtx)
	}()
	return disconnect, disconnected
}
