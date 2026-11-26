package e2e_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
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

	"github.com/SvenAndBits/distributed-sbx/daemon/httpapi"
	execution "github.com/SvenAndBits/distributed-sbx/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/daemon/node/nodetest"
	"github.com/SvenAndBits/distributed-sbx/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

// The guest sshd stream across the reverse tunnel. hubd's operator routes and
// the node's API are the real handlers, each on a loopback socket; the tunnel
// client is the tunnel-probe process, carrying the hub's requests to the node
// API; a loopback echo server stands in for the guest's sshd behind the
// node's relay seam, which is where a VM would be.
//
// The tunnel has no flow control: a stream is dropped when more than 8 MiB is
// queued for it, or more than 1 MiB with nothing taken for 5 seconds
// (tunnel/client.go). An SFTP transfer is a long one-directional burst, so this
// test sends far more than that, in both directions at once.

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

func TestGuestSSHDStreamCarriesALargeTransferThroughTheTunnel(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	// The guest's sshd: an echo server, so every byte sent comes back.
	echo, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echo.Close() })
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()

	// The node, its topic prepared through a lifecycle command.
	n := sshdNode(t, root, sshdGuest{sshd: echo.Addr().String()}, quiet)
	const nodeToken = "e2e-sshd-node-api"
	nodeAPI := httptest.NewServer((&httpapi.Server{Node: n, Token: nodeToken, Logger: quiet}).Handler())
	t.Cleanup(nodeAPI.Close)

	// hubd: the enrolment socket and the gated operator API.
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
	operator, err := db.CreateOperatorSession(t.Context(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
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
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(protocol.GuestSSHDFrameMost)
	stream := websocket.NetConn(t.Context(), conn, websocket.MessageBinary)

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

// sshdNode is a node API's node with the ad-hoc topic prepared ready: every
// store a sandboxed preparation needs, and a lifecycle command that stamps the
// topic's environment as hubd would.
func sshdNode(t *testing.T, root string, guest sshdGuest, logger *slog.Logger) *execution.Node {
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
		TopicID: sshdE2ETopic, OperationID: "opn_e2e_sshd", Kind: protocol.OperationPrepare,
		Generation: 1, Revision: 1, ImageTag: "2.1.0", ProfileHash: "e2e",
		EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: []byte("env:\n  vars: {E2E: sshd}\n"), RuntimeConfigHash: "e2e"},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the topic to be prepared", func() bool {
		p, ok := n.TopicPreparation(sshdE2ETopic)
		if ok && p.Status == "failed" {
			t.Fatalf("preparation failed: %+v", p)
		}
		return ok && p.Status == "ready"
	})
	return n
}
