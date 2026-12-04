package e2e_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	execution "github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node/nodetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// topicNode enrolls a node with the hub at hub and gives it one topic whose
// guest files are this machine's disk, and returns the node's id and the topic.
//
// Every topic runs in a sandbox VM, which the node binary cannot boot here, so
// the node runs in this process: a real node API on a loopback socket, a real
// hub link and the real hubd process on the other end of the tunnel. Only the
// guest behind the topic is replaced by nodetest.
func topicNode(t *testing.T, hub, enrollToken, root string, hubOutput *relayOutput) (nodeID, topic string) {
	t.Helper()
	topic = "tpc_e2e"
	n, err := execution.New(execution.Config{
		ID: "e2e-node", Endpoint: "http://127.0.0.1:1", Cols: 80, Rows: 24,
		Env: []string{"HOME=" + root, "PATH=" + os.Getenv("PATH")},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := nodetest.Use(t.Context(), n, nodetest.ReadySandbox{Topics: []string{topic}, Files: nodetest.DiskFiles{}}); err != nil {
		t.Fatal(err)
	}
	const apiToken = "e2e-node-api"
	api := httptest.NewServer((&httpapi.Server{Node: n, Token: apiToken, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	t.Cleanup(api.Close)

	enrolled := make(chan string, 1)
	link := &hublink.Link{
		Hub:            "ws" + hub[len("http"):] + "/enroll",
		Target:         api.Listener.Addr().String(),
		Token:          enrollToken,
		CredentialPath: filepath.Join(root, "credentials.json"),
		Describe: protocol.EnrollRequest{
			InstanceID: n.InstanceID(), Name: "e2e topic node", Platform: runtime.GOOS + "/" + runtime.GOARCH,
			Version: "e2e", ProjectDir: root, Home: root, Token: apiToken,
		},
		Enrolled: func(id string) {
			n.Adopt(id)
			select {
			case enrolled <- id:
			default:
			}
		},
	}
	// Cleanup cancels and joins the link; t.Context is canceled before cleanup.
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)
	go func() { done <- link.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("hub link: %v", err)
		}
	})
	select {
	case nodeID = <-enrolled:
	case err := <-done:
		t.Fatalf("hub link ended before enrolling: %v", err)
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	hubOutput.waitFor(t, regexp.MustCompile(`a node connected.*node=(`+regexp.QuoteMeta(nodeID)+`)\b`))
	return nodeID, topic
}
