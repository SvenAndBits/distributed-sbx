package hublink

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

const lifecycleTestTimeout = 5 * time.Second

// A report produced while connected travels the tunnel byte for byte and is
// acknowledged away.
func TestLifecycleReporterDeliversThroughTheTunnel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	uplink := &tunnel.Uplink{}

	body := make(chan string, 1)
	_, _ = connectReportTunnel(t, ctx, uplink, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/topic-lifecycle-reports" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		body <- string(raw)
		w.WriteHeader(http.StatusNoContent)
	}))
	waitCtx, waitCancel := context.WithTimeout(ctx, lifecycleTestTimeout)
	defer waitCancel()
	if err := uplink.WaitConnected(waitCtx); err != nil {
		t.Fatal(err)
	}

	reporter := NewLifecycleReporter(ctx, NewControl(uplink), uplink, nil)
	t.Cleanup(reporter.Close)
	reporter.Report(protocol.LifecycleProgressReport{
		TopicID: "tpc_vm", OperationID: "opn_1", Generation: 2, Daemon: "ins_1", Seq: 3,
		Status: protocol.OperationRunning, Phase: "cloning",
	})

	select {
	case got := <-body:
		want := `{"topicId":"tpc_vm","operationId":"opn_1","generation":2,"daemon":"ins_1","seq":3,"status":"running","phase":"cloning"}`
		if got != want {
			t.Fatalf("body = %s, want %s", got, want)
		}
	case <-time.After(lifecycleTestTimeout):
		t.Fatal("the connected report did not arrive")
	}
	assertLifecycleDrained(t, reporter, "tpc_vm")
}

func TestLifecycleIdleStopReporterDeliversThroughTheTunnel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	uplink := &tunnel.Uplink{}

	body := make(chan string, 2)
	var attempts atomic.Int32
	_, _ = connectReportTunnel(t, ctx, uplink, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/topic-lifecycle-idle-stops" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		body <- string(raw)
		if attempts.Add(1) == 1 {
			http.Error(w, "temporary failure", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	waitCtx, waitCancel := context.WithTimeout(ctx, lifecycleTestTimeout)
	defer waitCancel()
	if err := uplink.WaitConnected(waitCtx); err != nil {
		t.Fatal(err)
	}

	reporter := NewLifecycleIdleStopReporter(ctx, NewControl(uplink), uplink, nil)
	t.Cleanup(reporter.Close)
	reporter.Report(protocol.LifecycleIdleStopReport{
		TopicID: "tpc_vm", Generation: 2, Daemon: "ins_1", Seq: 3, ObservedOperationID: "opn_1",
	})

	want := `{"topicId":"tpc_vm","daemon":"ins_1","seq":3,"generation":2,"observedOperationId":"opn_1"}`
	for attempt := 1; attempt <= 2; attempt++ {
		select {
		case got := <-body:
			if got != want {
				t.Fatalf("attempt %d body = %s, want %s", attempt, got, want)
			}
		case <-time.After(lifecycleTestTimeout):
			t.Fatalf("idle-stop delivery attempt %d did not arrive", attempt)
		}
	}
}

// A disconnected reporter retains the newest report per topic, keeps topics
// independent, and delivers what it holds when the tunnel comes up.
func TestLifecycleReporterRetainsTheNewestPerTopicForReconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	uplink := &tunnel.Uplink{}
	reporter := NewLifecycleReporter(ctx, NewControl(uplink), uplink, nil)
	t.Cleanup(reporter.Close)

	reporter.Report(protocol.LifecycleProgressReport{
		TopicID: "tpc_a", OperationID: "opn_1", Seq: 1, Status: protocol.OperationRunning, Phase: "cloning",
	})
	reporter.Report(protocol.LifecycleProgressReport{
		TopicID: "tpc_a", OperationID: "opn_1", Seq: 2, Status: protocol.OperationSucceeded,
	})
	reporter.Report(protocol.LifecycleProgressReport{
		TopicID: "tpc_b", OperationID: "opn_9", Seq: 5, Status: protocol.OperationRunning, Phase: "setup",
	})

	reporter.mu.Lock()
	if len(reporter.pending) != 2 || reporter.pending["tpc_a"].report.Seq != 2 ||
		reporter.pending["tpc_b"].report.Seq != 5 {
		t.Fatalf("pending = %+v, want the newest of tpc_a and tpc_b apart", reporter.pending)
	}
	reporter.mu.Unlock()

	received := make(chan protocol.LifecycleProgressReport, 2)
	_, _ = connectReportTunnel(t, ctx, uplink, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report protocol.LifecycleProgressReport
		raw, err := io.ReadAll(r.Body)
		if err == nil {
			err = json.Unmarshal(raw, &report)
		}
		if err != nil {
			t.Errorf("decode report: %v", err)
		}
		received <- report
		w.WriteHeader(http.StatusNoContent)
	}))

	got := map[string]uint64{}
	for len(got) < 2 {
		select {
		case report := <-received:
			got[report.TopicID] = report.Seq
		case <-time.After(lifecycleTestTimeout):
			t.Fatalf("received %v, want tpc_a seq 2 and tpc_b seq 5", got)
		}
	}
	if got["tpc_a"] != 2 || got["tpc_b"] != 5 {
		t.Fatalf("received %v, want tpc_a seq 2 and tpc_b seq 5", got)
	}
}

func assertLifecycleDrained(t *testing.T, reporter *LifecycleReporter, topicID string) {
	t.Helper()
	deadline := time.Now().Add(lifecycleTestTimeout)
	for {
		reporter.mu.Lock()
		_, held := reporter.pending[topicID]
		reporter.mu.Unlock()
		if !held {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the acknowledged report for %s is still pending", topicID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Drain is what an exiting node waits on: it returns once the hub has
// acknowledged every pending report, and gives up with the count when its
// context ends first.
func TestLifecycleIdleStopReporterDrains(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	uplink := &tunnel.Uplink{}
	reporter := NewLifecycleIdleStopReporter(ctx, NewControl(uplink), uplink, nil)
	t.Cleanup(reporter.Close)
	if err := reporter.Drain(ctx); err != nil {
		t.Fatalf("Drain with nothing pending: %v", err)
	}
	reporter.Report(protocol.LifecycleIdleStopReport{
		TopicID: "tpc_vm", Generation: 2, Daemon: "ins_1", Seq: 1, ObservedOperationID: "opn_1",
	})

	// Disconnected: nothing can be acknowledged.
	short, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop()
	if err := reporter.Drain(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Drain while disconnected = %v, want the deadline", err)
	}

	_, _ = connectReportTunnel(t, ctx, uplink, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	waitCtx, waitCancel := context.WithTimeout(ctx, lifecycleTestTimeout)
	defer waitCancel()
	if err := reporter.Drain(waitCtx); err != nil {
		t.Fatalf("Drain after the tunnel came up: %v", err)
	}
	reporter.mu.Lock()
	defer reporter.mu.Unlock()
	if len(reporter.pending) != 0 {
		t.Fatalf("pending after Drain = %+v", reporter.pending)
	}
}
