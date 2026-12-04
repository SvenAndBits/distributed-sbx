package hublink

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

const networkAppliedTestTimeout = 5 * time.Second

func TestNetworkAppliedReporterDeliversExactBodyThroughTheTunnel(t *testing.T) {
	for _, test := range []struct {
		name       string
		fleetAllow []string
		want       string
	}{
		{"exact Fleet TCP rules", []string{"10.20.30.40:22", "[2001:db8::2]:2222"}, `{"topicId":"top_vm","environmentGeneration":19,"generation":7,"appliedAt":"2026-08-22T12:34:56.789Z","allow":["api.example.com:443","packages.example.com:443"],"fleetAllow":["10.20.30.40:22","[2001:db8::2]:2222"]}`},
		{"unproven Fleet rules", nil, `{"topicId":"top_vm","environmentGeneration":19,"generation":7,"appliedAt":"2026-08-22T12:34:56.789Z","allow":["api.example.com:443","packages.example.com:443"],"fleetAllow":null}`},
		{"known empty Fleet rules", []string{}, `{"topicId":"top_vm","environmentGeneration":19,"generation":7,"appliedAt":"2026-08-22T12:34:56.789Z","allow":["api.example.com:443","packages.example.com:443"],"fleetAllow":[]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			uplink := &tunnel.Uplink{}

			body := make(chan string, 1)
			_, _ = connectReportTunnel(t, ctx, uplink, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/topic-network-applied" {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				if contentType := r.Header.Get("Content-Type"); contentType != "application/json" {
					t.Errorf("Content-Type = %q, want application/json", contentType)
				}
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read body: %v", err)
				}
				body <- string(raw)
				w.WriteHeader(http.StatusNoContent)
			}))
			waitForNetworkAppliedTunnel(t, ctx, uplink)

			reporter := NewNetworkAppliedReporter(ctx, NewControl(uplink), uplink, nil)
			t.Cleanup(reporter.Close)
			reporter.Report(protocol.TopicNetworkApplied{
				TopicID: "top_vm",
				// The VM generation and network-overlay generation are independent facts.
				EnvironmentGeneration: 19,
				Generation:            7,

				AppliedAt:  time.Date(2026, time.August, 22, 12, 34, 56, 789000000, time.UTC),
				Allow:      []string{"api.example.com:443", "packages.example.com:443"},
				FleetAllow: test.fleetAllow,
			})

			select {
			case got := <-body:
				want := test.want
				if got != want {
					t.Fatalf("body = %s, want %s", got, want)
				}
			case <-time.After(networkAppliedTestTimeout):
				t.Fatal("the connected report did not arrive")
			}
		})
	}
}

func TestNetworkAppliedReporterRetainsAnInitialDisconnectedReportForReconnect(t *testing.T) {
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

	reporter := NewNetworkAppliedReporter(ctx, control, uplink, nil)
	t.Cleanup(reporter.Close)
	want := protocol.TopicNetworkApplied{
		TopicID: "top_vm", Generation: 3, AppliedAt: time.Unix(30, 0).UTC(),
		Allow: []string{"registry.example.com:443"},
	}
	reporter.Report(want)

	select {
	case err := <-firstAttempt:
		if err == nil {
			t.Fatal("the disconnected report unexpectedly succeeded")
		}
	case <-time.After(networkAppliedTestTimeout):
		t.Fatal("the reporter did not try the disconnected tunnel")
	}
	assertNetworkAppliedPending(t, reporter, "top_vm", 3)

	received := make(chan protocol.TopicNetworkApplied, 1)
	_, _ = connectReportTunnel(t, ctx, uplink, networkAppliedHandler(t, received, http.StatusNoContent))

	select {
	case got := <-received:
		if got.TopicID != want.TopicID || got.Generation != want.Generation ||
			!got.AppliedAt.Equal(want.AppliedAt) || len(got.Allow) != 1 || got.Allow[0] != want.Allow[0] {
			t.Fatalf("reconnected report = %+v, want %+v", got, want)
		}
	case <-time.After(networkAppliedTestTimeout):
		t.Fatal("the retained report did not arrive after reconnection")
	}
}

func TestNetworkAppliedReporterCoalescesByTopicAndKeepsTopicsIndependent(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	uplink := &tunnel.Uplink{}
	reporter := NewNetworkAppliedReporter(ctx, NewControl(uplink), uplink, nil)
	t.Cleanup(reporter.Close)

	reporter.Report(protocol.TopicNetworkApplied{TopicID: "top_a", Generation: 1})
	reporter.Report(protocol.TopicNetworkApplied{TopicID: "top_a", Generation: 2})
	reporter.Report(protocol.TopicNetworkApplied{TopicID: "top_b", Generation: 9})

	reporter.mu.Lock()
	if len(reporter.pending) != 2 || reporter.pending["top_a"].report.Generation != 2 ||
		reporter.pending["top_b"].report.Generation != 9 {
		t.Fatalf("pending = %+v, want newest top_a and independent top_b", reporter.pending)
	}
	reporter.mu.Unlock()

	received := make(chan protocol.TopicNetworkApplied, 2)
	_, _ = connectReportTunnel(t, ctx, uplink, networkAppliedHandler(t, received, http.StatusNoContent))
	got := make(map[string]int64, 2)
	for len(got) < 2 {
		select {
		case report := <-received:
			got[report.TopicID] = report.Generation
		case <-time.After(networkAppliedTestTimeout):
			t.Fatalf("received %v, want top_a generation 2 and top_b generation 9", got)
		}
	}
	if got["top_a"] != 2 || got["top_b"] != 9 {
		t.Fatalf("received %v, want top_a generation 2 and top_b generation 9", got)
	}
}

func TestNetworkAppliedReporterDiscardsA4xxWithoutBlockingOtherTopics(t *testing.T) {
	received := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		report := decodeNetworkApplied(t, r)
		received <- report.TopicID
		if report.TopicID == "top_deleted" {
			http.Error(w, `{"error":"topic not found"}`, http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	reporter := NewNetworkAppliedReporter(
		t.Context(), &Control{client: server.Client(), baseURL: server.URL}, &tunnel.Uplink{}, nil,
	)
	t.Cleanup(reporter.Close)
	reporter.Report(protocol.TopicNetworkApplied{TopicID: "top_deleted", Generation: 1})
	reporter.Report(protocol.TopicNetworkApplied{TopicID: "top_live", Generation: 2})

	seen := make(map[string]bool, 2)
	for len(seen) < 2 {
		select {
		case topic := <-received:
			seen[topic] = true
		case <-time.After(networkAppliedTestTimeout):
			t.Fatalf("received reports for %v, want deleted and live topics", seen)
		}
	}
	waitForNetworkAppliedPendingCount(t, reporter, 0)
}

func TestNetworkAppliedReporterRetainsA5xxForRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	uplink := &tunnel.Uplink{}
	attempts := make(chan protocol.TopicNetworkApplied, 2)
	var attemptCount atomic.Int32
	_, _ = connectReportTunnel(t, ctx, uplink, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		report := decodeNetworkApplied(t, r)
		attempt := attemptCount.Add(1)
		attempts <- report
		if attempt == 1 {
			http.Error(w, `{"error":"temporarily unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	waitForNetworkAppliedTunnel(t, ctx, uplink)

	reporter := NewNetworkAppliedReporter(ctx, NewControl(uplink), uplink, nil)
	t.Cleanup(reporter.Close)
	reporter.Report(protocol.TopicNetworkApplied{TopicID: "top_vm", Generation: 4})

	select {
	case <-attempts:
	case <-time.After(networkAppliedTestTimeout):
		t.Fatal("the first report attempt did not arrive")
	}
	assertNetworkAppliedPending(t, reporter, "top_vm", 4)

	select {
	case report := <-attempts:
		if report.TopicID != "top_vm" || report.Generation != 4 {
			t.Fatalf("retried report = %+v", report)
		}
	case <-time.After(networkAppliedTestTimeout):
		t.Fatal("the retained report was not retried")
	}
	waitForNetworkAppliedPendingCount(t, reporter, 0)
}

func TestNetworkAppliedReporterRetriesATransportFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	uplink := &tunnel.Uplink{}
	attempts := make(chan protocol.TopicNetworkApplied, 2)
	_, _ = connectReportTunnel(t, ctx, uplink, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts <- decodeNetworkApplied(t, r)
		w.WriteHeader(http.StatusNoContent)
	}))
	waitForNetworkAppliedTunnel(t, ctx, uplink)

	control := NewControl(uplink)
	transport := control.client.Transport
	var attemptCount atomic.Int32
	control.client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if attemptCount.Add(1) == 1 {
			return nil, errors.New("temporary transport failure")
		}
		return transport.RoundTrip(request)
	})
	reporter := NewNetworkAppliedReporter(ctx, control, uplink, nil)
	t.Cleanup(reporter.Close)
	reporter.Report(protocol.TopicNetworkApplied{TopicID: "top_vm", Generation: 5})

	select {
	case report := <-attempts:
		if report.TopicID != "top_vm" || report.Generation != 5 {
			t.Fatalf("retried report = %+v", report)
		}
	case <-time.After(networkAppliedTestTimeout):
		t.Fatal("the report was not retried after the transport failure")
	}
	if got := attemptCount.Load(); got != 2 {
		t.Fatalf("attempt count = %d, want 2", got)
	}
	waitForNetworkAppliedPendingCount(t, reporter, 0)
}

func TestOlderNetworkAppliedAcknowledgementDoesNotEraseANewerReport(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	received := make(chan protocol.TopicNetworkApplied, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		report := decodeNetworkApplied(t, r)
		received <- report
		if report.Generation == 1 {
			close(started)
			<-release
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	reporter := NewNetworkAppliedReporter(
		t.Context(), &Control{client: server.Client(), baseURL: server.URL}, &tunnel.Uplink{}, nil,
	)
	t.Cleanup(reporter.Close)
	reporter.Report(protocol.TopicNetworkApplied{TopicID: "top_vm", Generation: 1})
	select {
	case <-started:
	case <-time.After(networkAppliedTestTimeout):
		t.Fatal("the first report never entered the Hub handler")
	}
	reporter.Report(protocol.TopicNetworkApplied{TopicID: "top_vm", Generation: 2})
	close(release)

	first := <-received
	if first.Generation != 1 {
		t.Fatalf("first report = %+v", first)
	}
	select {
	case second := <-received:
		if second.Generation != 2 {
			t.Fatalf("second report = %+v, want generation 2", second)
		}
	case <-time.After(networkAppliedTestTimeout):
		t.Fatal("the older acknowledgement erased the newer pending report")
	}
}

func TestNetworkAppliedReporterIsolatesTheRetainedAllowSlice(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	uplink := &tunnel.Uplink{}
	reporter := NewNetworkAppliedReporter(ctx, NewControl(uplink), uplink, nil)
	t.Cleanup(reporter.Close)

	allow := []string{"original.example.com:443"}
	reporter.Report(protocol.TopicNetworkApplied{TopicID: "top_vm", Generation: 1, Allow: allow})
	allow[0] = "mutated.example.com:443"

	received := make(chan protocol.TopicNetworkApplied, 1)
	_, _ = connectReportTunnel(t, ctx, uplink, networkAppliedHandler(t, received, http.StatusNoContent))
	select {
	case report := <-received:
		if len(report.Allow) != 1 || report.Allow[0] != "original.example.com:443" {
			t.Fatalf("Allow = %v, want the values passed to Report", report.Allow)
		}
	case <-time.After(networkAppliedTestTimeout):
		t.Fatal("the retained report did not arrive")
	}
}

func TestNetworkAppliedReporterClosesCleanly(t *testing.T) {
	uplink := &tunnel.Uplink{}
	control := NewControl(uplink)
	transport := control.client.Transport
	attempted := make(chan struct{}, 1)
	control.client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		response, err := transport.RoundTrip(request)
		attempted <- struct{}{}
		return response, err
	})
	reporter := NewNetworkAppliedReporter(t.Context(), control, uplink, nil)
	reporter.Report(protocol.TopicNetworkApplied{TopicID: "top_vm", Generation: 1})
	select {
	case <-attempted:
	case <-time.After(networkAppliedTestTimeout):
		t.Fatal("the reporter did not try the disconnected tunnel")
	}

	closed := make(chan struct{})
	go func() {
		reporter.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(networkAppliedTestTimeout):
		t.Fatal("Close did not wait for the reporter to stop")
	}

	// Cancel and receive from a closed done channel are both repeatable.
	reporter.Close()
}

func networkAppliedHandler(
	t *testing.T, received chan<- protocol.TopicNetworkApplied, status int,
) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- decodeNetworkApplied(t, r)
		w.WriteHeader(status)
	})
}

func decodeNetworkApplied(t *testing.T, r *http.Request) protocol.TopicNetworkApplied {
	t.Helper()
	var report protocol.TopicNetworkApplied
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read report: %v", err)
		return report
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Errorf("decode report: %v", err)
	}
	return report
}

func waitForNetworkAppliedTunnel(t *testing.T, ctx context.Context, uplink *tunnel.Uplink) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, networkAppliedTestTimeout)
	defer cancel()
	if err := uplink.WaitConnected(waitCtx); err != nil {
		t.Fatal(err)
	}
}

func assertNetworkAppliedPending(
	t *testing.T, reporter *NetworkAppliedReporter, topicID string, generation int64,
) {
	t.Helper()
	reporter.mu.Lock()
	defer reporter.mu.Unlock()
	pending, ok := reporter.pending[topicID]
	if !ok || pending.report.Generation != generation {
		t.Fatalf("pending[%q] = %+v, %t; want generation %d", topicID, pending, ok, generation)
	}
}

func waitForNetworkAppliedPendingCount(
	t *testing.T, reporter *NetworkAppliedReporter, want int,
) {
	t.Helper()
	deadline := time.Now().Add(networkAppliedTestTimeout)
	for {
		reporter.mu.Lock()
		got := len(reporter.pending)
		reporter.mu.Unlock()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending count = %d, want %d", got, want)
		}
		runtime.Gosched()
	}
}
