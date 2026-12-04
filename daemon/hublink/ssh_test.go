package hublink

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

const sshControlTestTimeout = 10 * time.Second

// This fixture uses the production hub handler, registry, SQLite cipher, tunnel
// listener and node control client. Only enrollment's already-established caller
// context is supplied by the fixture; no SSH operation is replaced by a stub.
func connectSSHControl(t *testing.T, ctx context.Context, up *tunnel.Uplink, registry *nodes.Registry, hub *api.API, inventory protocol.LifecycleInventory) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	nodeAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var answer any
		switch r.URL.Path {
		case "/topic-lifecycle-inventory":
			answer = inventory
		case "/topics/topic/sandbox-file":
			query := r.URL.Query()
			if query.Get("dir") != "/work" || query.Get("provider") != "github" || query.Get("instance") != "https://github.com" || query.Get("namespace") != "owner/repo" || query.Has("repo") {
				t.Errorf("unexpected checkout request: %s", r.URL)
			}
			answer = protocol.SandboxFile{Present: true, Bytes: []byte("# SSH fixture sandbox\n"), HeadCommit: strings.Repeat("a", 40)}
		default:
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(nodeAPI.Close)
	listener, err := tunnel.Listen(ctx, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	connected := nodes.Connected{Record: store.Node{ID: "ssh-node"}, BaseURL: fmt.Sprintf("http://127.0.0.1:%d", listener.Port()), Token: "node-token", InstanceID: "ins_ssh-node"}
	registered := make(chan struct{})
	//nolint:contextcheck // NodeConnected owns a detached reconciliation worker; registered gates its start, and hub.Stop joins it.
	reconciled := hub.NodeConnected(connected, registered)
	registry.Connect(connected.Record, listener, connected.Token, connected.InstanceID)
	close(registered)
	handler := hub.Reports()
	hubServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(nodes.Reported(r.Context(), "ssh-node")))
	}), ReadHeaderTimeout: sshControlTestTimeout}
	go func() { _ = hubServer.Serve(listener.Streams()) }()
	t.Cleanup(func() { _ = hubServer.Close() })
	socket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = listener.Serve(r.Context(), ws)
	}))
	t.Cleanup(socket.Close)
	connectionCtx, disconnect := context.WithCancel(ctx)
	changes, unsubscribe := up.SubscribeConnectionChanges()
	defer unsubscribe()
	t.Cleanup(disconnect)
	client := &tunnel.Client{Hub: "ws" + strings.TrimPrefix(socket.URL, "http"), Target: nodeAPI.Listener.Addr().String(), Uplink: up}
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Run(connectionCtx) }()
	select {
	case <-changes:
		if !up.Connected() {
			t.Fatal("tunnel did not connect")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-reconciled:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return disconnect, done
}

func TestSSHControlSignsOverRealTunnelWithoutDeliveringPrivateKeys(t *testing.T) {
	dek, err := crypt.NewDEK()
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := crypt.NewCipher(dek)
	if err != nil {
		t.Fatal(err)
	}
	// The store opens before the ten-second clock starts, so the exchange is
	// all that clock times.
	db := storetest.Open(t, storetest.WithCipher(cipher))
	ctx, cancel := context.WithTimeout(t.Context(), sshControlTestTimeout)
	defer cancel()
	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)
	hub := &api.API{Store: db, Nodes: registry}
	t.Cleanup(hub.Stop)
	up := &tunnel.Uplink{}
	disconnect, done := connectSSHControl(t, ctx, up, registry, hub, protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{}})
	control := NewControl(up)
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var revision uint64
	type identity struct {
		key   sshkeys.Key
		flags agent.SignatureFlags
	}
	identities := []identity{}
	for _, fixture := range []struct {
		raw   crypto.PrivateKey
		flags agent.SignatureFlags
	}{{ed, 0}, {rsaKey, agent.SignatureFlagRsaSha512}, {ec, 0}} {
		block, err := ssh.MarshalPrivateKey(fixture.raw, "private-comment-never-on-wire")
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := db.ImportSSHKey(ctx, revision, "test", pem.EncodeToMemory(block), nil)
		if err != nil {
			t.Fatal(err)
		}
		revision = snapshot.Revision
		signer, err := ssh.NewSignerFromKey(fixture.raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range snapshot.Keys {
			if key.Fingerprint == ssh.FingerprintSHA256(signer.PublicKey()) {
				identities = append(identities, identity{key, fixture.flags})
			}
		}
	}
	if len(identities) != 3 {
		t.Fatal("test identities were not imported")
	}
	project, err := db.ResolveProject(ctx, projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://github.com", Namespace: "owner/repo"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateTopicLifecycle(ctx, store.Topic{ID: "topic", NodeID: "ssh-node", ProjectID: project.ProjectID, Name: "test", Dir: "/work"}, "operation", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	state, err := control.SSHContext(ctx, "topic", 1)
	if err != nil || state.Pending == nil || len(state.Pending.Snapshot.Keys) != 3 {
		t.Fatalf("context: %+v %v", state, err)
	}
	binding := state.Pending.Binding
	binding.BootID = "guest-boot"
	if _, err := control.SSHIdentities(ctx, "topic", binding); err == nil {
		t.Fatal("unapplied binding listed identities")
	}
	application, err := control.ApplySSH(ctx, "topic", binding)
	if err != nil || application.Binding != binding {
		t.Fatalf("apply: %+v %v", application, err)
	}
	if _, err := control.ApplySSH(ctx, "topic", binding); err != nil {
		t.Fatalf("duplicate application: %v", err)
	}
	keys, err := control.SSHIdentities(ctx, "topic", binding)
	if err != nil || len(keys) != 3 {
		t.Fatalf("identities: %+v %v", keys, err)
	}
	payload := []byte("binary SSH agent data\x00\xff")
	for _, identity := range identities {
		signature, err := control.SignSSH(ctx, "topic", binding, identity.key.ID, payload, identity.flags)
		if err != nil {
			t.Fatal(err)
		}
		public, err := sshkeys.PublicKey(identity.key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		if err := public.Verify(payload, signature); err != nil {
			t.Fatal(err)
		}
		if public.Type() == ssh.KeyAlgoRSA {
			if _, err := control.SignSSH(ctx, "topic", binding, identity.key.ID, payload, 0); err == nil {
				t.Fatal("RSA SHA-1 accepted")
			}
		}
	}
	if _, err := db.DeleteSSHKey(ctx, revision, identities[0].key.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := control.SignSSH(ctx, "topic", binding, identities[0].key.ID, payload, 0); err == nil {
		t.Fatal("open control connection signed a removed key")
	}
	if _, err := db.ApplyLifecycleProgress(ctx, "topic", lifecycle.Progress{OperationID: "operation", Generation: 1, Daemon: "ins_ssh-node", Seq: 1, Status: lifecycle.StatusSucceeded}, "ins_ssh-node"); err != nil {
		t.Fatal(err)
	}
	disconnect()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if up.Connected() {
		t.Fatal("uplink stayed connected after its client stopped")
	}
	// A pooled connection can report its close before a new dial observes
	// ErrNoTunnel. Neither transport path may return a signature during outage.
	var refusal *ResponseError
	if signature, err := control.SignSSH(ctx, "topic", binding, identities[1].key.ID, payload, identities[1].flags); err == nil || signature != nil || errors.As(err, &refusal) || ctx.Err() != nil {
		t.Fatalf("pooled outage: signature=%v error=%v context=%v", signature, err, ctx.Err())
	}
	control.client.CloseIdleConnections()
	if _, err := control.SignSSH(ctx, "topic", binding, identities[1].key.ID, payload, identities[1].flags); !errors.Is(err, tunnel.ErrNoTunnel) {
		t.Fatalf("outage: %v", err)
	}
	connectSSHControl(t, ctx, up, registry, hub, protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{
		TopicID: "topic", Daemon: "ins_ssh-node", Seq: 1, OperationID: "operation", Generation: 1, Outcome: protocol.OperationSucceeded, Evidence: protocol.LifecycleEvidenceReady,
	}}})
	state, err = control.SSHContext(ctx, "topic", 1)
	if err != nil || state.Pending != nil || state.Applied.Binding != binding || state.Applied.Snapshot.Revision != revision {
		t.Fatalf("reconnect recaptured configuration: %+v %v", state, err)
	}
	if _, err := control.SignSSH(ctx, "topic", binding, identities[1].key.ID, payload, identities[1].flags); err != nil {
		t.Fatal(err)
	}
}

func TestSSHControlDoesNotReplayAnUncertainSign(t *testing.T) {
	t.Parallel()
	var processed atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/ssh-agent/sign" {
			t.Error("unexpected signing route")
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
			return
		}
		processed.Add(1)
		// Close after processing the request, before the caller can learn whether
		// a signature was made. A retry would replay this uncertain operation.
		connection, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		if err := connection.Close(); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	control := &Control{client: server.Client(), baseURL: server.URL}
	if _, err := control.SignSSH(t.Context(), "topic", sshkeys.Binding{}, "key", []byte("data"), 0); err == nil {
		t.Fatal("uncertain signing returned success")
	}
	if processed.Load() != 1 {
		t.Fatalf("uncertain request processed %d times", processed.Load())
	}
}
