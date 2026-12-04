package httpapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// TestATopicWithNoVMRefusesItsStats is the refusal a topic gets when this
// node has no VM for it: a status, not an empty dashboard drawn
// from the host's processes.
func TestATopicWithNoVMRefusesItsStats(t *testing.T) {
	server, _ := listenerAPI(t)

	resp := do(t, server, http.MethodGet, "/topics/tpc_sandboxed/stats", nil)
	var refusal protocol.ErrorResponse
	decodeBody(t, resp, http.StatusConflict, &refusal)
	// What the operator reads, whole: a sentence about the sandbox.
	if refusal.Error != "the sandbox for this topic is not ready" {
		t.Errorf("the refusal reads %q", refusal.Error)
	}
}

// TestATopicWhoseVMPredatesTheVerbIsGone is the other refusal, and
// the reason the two have different statuses: a VM that is not running may be
// running in a minute, while a VM whose read-only layer has never heard of the
// verb will not answer it in this VM's lifetime. 410 rather than 409 is what
// tells a client to stop retrying and say so.
func TestATopicWhoseVMPredatesTheVerbIsGone(t *testing.T) {
	server, topic := guestStatsAPI(t, refusingShell{})

	resp := do(t, server, http.MethodGet, "/topics/"+topic+"/stats", nil)
	var refusal protocol.ErrorResponse
	decodeBody(t, resp, http.StatusGone, &refusal)
	if !strings.Contains(refusal.Error, "restart the topic") {
		t.Errorf("the refusal does not say what to do: %q", refusal.Error)
	}
}

// TestATopicStreamsItsGuestsReading is the stream itself: the node runs the
// verb in the topic's guest and relays what it read as stats events.
func TestATopicStreamsItsGuestsReading(t *testing.T) {
	server, topic := guestStatsAPI(t, answeringShell{})

	reading := readStats(t, server, "/topics/"+topic+"/stats")

	if len(reading.Processes) != 1 || reading.Processes[0].PID != 42 {
		t.Errorf("the stream carries %+v, want the guest's one process", reading.Processes)
	}
	if reading.Memory.Total != 1<<30 {
		t.Errorf("memory total = %d, want the guest's", reading.Memory.Total)
	}
}

// guestStatsAPI is the REST surface over a node whose topic has a running VM
// answering the stats verb through the given root shell.
func guestStatsAPI(t *testing.T, root node.RootShell) (*httptest.Server, string) {
	t.Helper()

	const topic = "tpc_stats_sandbox"
	api := nodeAPI(t, nil)
	cat, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatalf("DefaultCatalog: %v", err)
	}
	api.Node.UseSandbox(
		readySandbox{Topics: []string{topic}, Root: root}, cat,
		func(context.Context, string) (node.CloneCredential, error) {
			return node.CloneCredential{Repo: "acme/widgets", Token: "ghp_test", Present: true}, nil
		},
		func(context.Context, string, string, string, bool) (node.RegistryCredential, error) {
			return node.RegistryCredential{Username: "acme", Token: "dckr_pat", Present: true}, nil
		},
	)
	if err := api.Node.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)

	return server, topic
}

// answeringShell is a guest whose distributed-node answers the verb with one
// process, as `distributed-node stats` prints it.
type answeringShell struct{}

func (answeringShell) Home(context.Context) (string, error) { return "/home/agent", nil }

func (answeringShell) RunAsRoot(
	context.Context, string, string, map[string]string,
) (string, string, int, error) {
	snapshot := stats.Snapshot{
		At: time.Now(), CPUs: 2, Memory: 1 << 30,
		Processes: []stats.Process{{PID: 42, PPID: 1, Command: "sleep 600", Resident: 4096}},
		Ports:     []stats.Port{},
	}
	out, err := json.Marshal(snapshot)
	return string(out), "", 0, err
}

// refusingShell is a guest whose distributed-node predates the verb.
type refusingShell struct{}

func (refusingShell) Home(context.Context) (string, error) { return "/home/agent", nil }

func (refusingShell) RunAsRoot(
	context.Context, string, string, map[string]string,
) (string, string, int, error) {
	return "", `distributed-node: unknown command "stats" for "distributed-node"` + "\n", 1, nil
}

// readStats opens the stream, reads until the first `stats` event, and closes
// it. The first event is the second reading — the stream's own contract — so
// this waits out one interval, which is what a rate costs.
func readStats(t *testing.T, server *httptest.Server, path string) protocol.TopicStats {
	t.Helper()

	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(stop)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("opening the stream: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("content type = %q", got)
	}

	lines := bufio.NewScanner(resp.Body)
	named := false
	for lines.Scan() {
		line := lines.Text()
		if line == "event: stats" {
			named = true

			continue
		}
		if !named || !strings.HasPrefix(line, "data: ") {
			continue
		}

		var reading protocol.TopicStats
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &reading); err != nil {
			t.Fatalf("decoding a stats event: %v", err)
		}
		if reading.At.IsZero() {
			t.Error("a stats event carries no time")
		}

		return reading
	}
	t.Fatalf("the stream ended before a stats event: %v", lines.Err())

	return protocol.TopicStats{}
}

// listenerAPI is the API over a plain node.
func listenerAPI(t *testing.T) (*httptest.Server, *node.Node) {
	t.Helper()

	n, err := node.New(node.Config{
		ID:       "nod_stats",
		Endpoint: "http://127.0.0.1:7777",
		Env: []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + os.Getenv("HOME"),
		},
		Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatalf("new node: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	server := httptest.NewServer((&httpapi.Server{Node: n, Token: testToken}).Handler())
	t.Cleanup(server.Close)

	return server, n
}
