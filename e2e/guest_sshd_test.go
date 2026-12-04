package e2e_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	execution "github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node/nodetest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The guest sshd stream across the reverse tunnel. hubd's operator routes and
// the node's API are the real handlers, each on a loopback socket; the tunnel
// client is the tunnel-probe process, carrying the hub's requests to the node
// API; a loopback server stands in for the guest's sshd behind the node's
// relay seam, which is where a VM would be.
//
// The tunnel has no flow control: a stream is dropped when more than 8 MiB is
// queued for it, or more than 1 MiB with nothing taken for 5 seconds
// (tunnel/client.go). One test proves that a transfer far larger than those
// bounds, in both directions at once, arrives intact when the guest reads as
// fast as it is sent to. The other proves that a guest that stops reading gets
// its stream dropped and the operator sees the stream close.

// sshdTransfer is how much goes each way.
const sshdTransfer = 32 << 20

// sshdChunk is the size of one write, below protocol.GuestSSHDFrameMost.
const sshdChunk = 32 << 10

const sshdE2ETopic = "tpc_e2e_sshd"

// sshdGuest is the node's sandbox with the guest sshd seams: sshd "starts"
// at once and the relay dials the loopback echo server for the reserved port.
type sshdGuest struct {
	nodetest.ReadySandbox
	sshd string
}

func (sshdGuest) EnsureGuestSSHD(context.Context, string, uint64, string, map[string]string, string) (vm.GuestSSHD, error) {
	return vm.GuestSSHD{User: "agent", HostKeys: []string{"ssh-ed25519 AAAAhost"}}, nil
}

func (g sshdGuest) GuestRelay(string, uint64) (vm.RelayTarget, bool) {
	return loopbackRelay{address: g.sshd}, true
}

type loopbackRelay struct{ address string }

func (r loopbackRelay) Confirm(_ context.Context, port int) (string, error) {
	if port != vm.GuestSSHDPort {
		return "", errors.New("guest port not listening")
	}
	return r.address, nil
}

func (loopbackRelay) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, address) //nolint:wrapcheck // the node wraps relay errors
}

func (loopbackRelay) Close() error { return nil }

// guestListener serves each connection to the stand-in guest sshd with serve.
func guestListener(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				serve(conn)
			}()
		}
	}()
	return listener.Addr().String()
}

func TestGuestSSHDStreamCarriesALargeTransferThroughTheTunnel(t *testing.T) {
	t.Parallel()
	// The guest's sshd: an echo server, so every byte sent comes back.
	bothWays(t, openGuestSSHDStream(t, guestListener(t, func(conn net.Conn) { _, _ = io.Copy(conn, conn) })))
}

// openGuestSSHDStream runs a node whose guest sshd is at guest, hubd and the
// tunnel-probe between them, and opens the operator's stream to the topic.
func openGuestSSHDStream(t *testing.T, guest string) net.Conn {
	t.Helper()
	root := t.TempDir()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	// The node, its topic prepared through a lifecycle command.
	n := sshdNode(t, root, sshdGuest{sshd: guest}, sshdE2ETopic, quiet)
	hub, db, nodeID := sshdHub(t, root, n, quiet)
	operator, err := db.CreateOperatorSession(t.Context(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateTopicLifecycle(t.Context(), store.Topic{
		ID: sshdE2ETopic, NodeID: nodeID, Name: "sshd", NameSource: store.NameUser,
	}, store.NewID("opn"), store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}

	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	conn, response, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(hub.URL, "http")+"/api/topics/"+sshdE2ETopic+"/sshd/stream", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":             {"Bearer " + operator},
			protocol.GuestSSHDKeyHeader: {strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))},
		},
	})
	if err != nil {
		status := 0
		if response != nil {
			status = response.StatusCode
			_ = response.Body.Close()
		}
		t.Fatalf("open the stream: status %d: %v", status, err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	conn.SetReadLimit(protocol.GuestSSHDFrameMost)
	return websocket.NetConn(t.Context(), conn, websocket.MessageBinary)
}

func bothWays(t *testing.T, stream net.Conn) {
	t.Helper()
	// Both directions at once, as an SFTP put and its acknowledgements run.
	sent := sha256.New()
	writeErr := make(chan error, 1)
	go func() {
		chunk := make([]byte, sshdChunk)
		for written := 0; written < sshdTransfer; written += len(chunk) {
			if _, err := rand.Read(chunk); err != nil {
				writeErr <- err
				return
			}
			sent.Write(chunk)
			if _, err := stream.Write(chunk); err != nil {
				writeErr <- err
				return
			}
		}
		writeErr <- nil
	}()
	received := sha256.New()
	readDone := make(chan error, 1)
	go func() {
		_, err := io.CopyN(received, stream, sshdTransfer)
		readDone <- err
	}()
	select {
	case err := <-readDone:
		if err != nil {
			t.Fatalf("read the echo: %v", err)
		}
	case <-time.After(2 * time.Minute):
		t.Fatal("the echo of the transfer did not arrive within 2 minutes")
	}
	if err := <-writeErr; err != nil {
		t.Fatalf("write the transfer: %v", err)
	}
	if string(sent.Sum(nil)) != string(received.Sum(nil)) {
		t.Fatal("the bytes that came back are not the bytes that went in")
	}
}

// A guest that accepts the connection and never reads from it: the operator
// keeps sending, the node's tunnel client queues what the node API cannot
// take, and past the tunnel's ceiling the stream is dropped. The operator's
// side sees the stream close instead of a write or read that never returns.
// The ceiling, not the 5-second stall, ends it here: the operator never
// pauses, so the queue passes 8 MiB within the stall; the stall branch itself
// is covered by tunnel/stream_internal_test.go.
func TestGuestSSHDStreamIsDroppedWhenTheGuestStopsReading(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	stream := openGuestSSHDStream(t, guestListener(t, func(net.Conn) { <-release }))

	ended := make(chan error, 2)
	go func() {
		chunk := make([]byte, sshdChunk)
		for {
			if _, err := stream.Write(chunk); err != nil {
				ended <- fmt.Errorf("write: %w", err)
				return
			}
		}
	}()
	go func() {
		_, err := stream.Read(make([]byte, 1))
		ended <- fmt.Errorf("read: %w", err)
	}()
	select {
	case err := <-ended:
		// The guest never wrote, so the read ends only at the stream's end,
		// and a write fails only on a closed stream.
		t.Logf("operator side ended: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("the stream to a guest that stopped reading was not dropped within a minute")
	}
}

// sshdHub serves node n's API, and hubd's enrolment socket and gated operator
// API, each on a loopback socket, and connects them through the tunnel-probe
// process. It answers hubd's URL, its store and the enrolled node's id.
func sshdHub(t *testing.T, root string, n *execution.Node, quiet *slog.Logger) (*httptest.Server, *store.Store, string) {
	t.Helper()
	const nodeToken = "e2e-sshd-node-api"
	nodeAPI := httptest.NewServer((&httpapi.Server{Node: n, Token: nodeToken, Logger: quiet}).Handler())
	t.Cleanup(nodeAPI.Close)

	db := storetest.Open(t)
	way, err := auth.New(db, auth.Config{})
	if err != nil {
		t.Fatal(err)
	}
	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)
	hubAPI := &api.API{Store: db, Nodes: registry, Auth: way, Client: &http.Client{}, Logger: quiet}
	t.Cleanup(hubAPI.Stop)
	mux := http.NewServeMux()
	mux.Handle(nodes.Path, &nodes.Enroller{Store: db, Registry: registry, Logger: quiet})
	mux.Handle("/", hubAPI.Handler())
	hub := httptest.NewServer(mux)
	t.Cleanup(hub.Close)
	issued, err := db.CreateEnrollmentToken(t.Context(), store.TokenGrant{})
	if err != nil {
		t.Fatal(err)
	}

	// The tunnel client, in a process of its own.
	probe := filepath.Join(root, "tunnel-probe")
	build(t, "./daemon/cmd/tunnel-probe", probe)
	run(t, probe,
		"--hub", "ws"+strings.TrimPrefix(hub.URL, "http")+nodes.Path,
		"--target", nodeAPI.Listener.Addr().String(),
		"--token", issued.Token,
		"--api-token", nodeToken,
		"--credentials", filepath.Join(root, "probe.json"),
	)
	var nodeID string
	waitFor(t, "the probe to enroll", func() bool {
		connected := registry.List()
		if len(connected) == 0 {
			return false
		}
		nodeID = connected[0].Record.ID
		return true
	})
	return hub, db, nodeID
}

// sshdNode is a node API's node with an ad-hoc topic prepared ready: every
// store a sandboxed preparation needs, and a lifecycle command that stamps the
// topic's environment as hubd would.
func sshdNode(t *testing.T, root string, guest execution.SandboxManager, topicID string, logger *slog.Logger) *execution.Node {
	t.Helper()
	n, err := execution.New(execution.Config{
		ID: "e2e-sshd-node", Endpoint: "http://127.0.0.1:1", Cols: 80, Rows: 24,
		Env: []string{"HOME=" + root, "PATH=" + os.Getenv("PATH")}, Logger: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(guest, catalog,
		func(context.Context, string) (execution.CloneCredential, error) {
			return execution.CloneCredential{}, errors.New("an ad-hoc topic has no repository")
		},
		func(context.Context, string, string, string, bool) (execution.RegistryCredential, error) {
			return execution.RegistryCredential{Username: "acme", Token: "dckr_pat", Present: true}, nil
		})
	n.UseSandboxDiagnostics(func(context.Context) (protocol.SandboxDiagnostics, error) {
		return protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogOff}, nil
	})
	state := filepath.Join(root, "node-state")
	sentinels, err := oauthgrant.NewSentinelStore(state)
	if err != nil {
		t.Fatal(err)
	}
	minted, err := oauthgrant.NewMintStore(state)
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandboxOAuth(sentinels, filepath.Join(state, "oauth.sock"), nil, minted)
	n.UseSandboxPreparations(&sandbox.PreparedStore{Dir: filepath.Join(state, "prepared")})
	n.UseLifecycleCustody(&execution.AcceptanceStore{Dir: filepath.Join(state, "lifecycle")}, nil)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topicID, OperationID: "opn_" + topicID, Kind: protocol.OperationPrepare,
		Generation: 1, Revision: 1, ImageTag: "2.1.0", ProfileHash: "e2e",
		EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: []byte("env:\n  vars: {E2E: sshd}\n"), RuntimeConfigHash: "e2e"},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the topic to be prepared", func() bool {
		p, ok := n.TopicPreparation(topicID)
		if ok && p.Status == "failed" {
			t.Fatalf("preparation failed: %+v", p)
		}
		return ok && p.Status == "ready"
	})
	return n
}
