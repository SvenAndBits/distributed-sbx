package api_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	fleetRPC "github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
	"golang.org/x/crypto/ssh"
)

type fleetAgentFixture struct {
	h       *hub
	node    nodes.Connected
	server  *httptest.Server
	machine store.FleetMachine
	open    fleetRPC.OpenRequest
	bind    []byte
	data    []byte
	key     ssh.PublicKey
	waiting chan struct{}
}

func newFleetAgentFixture(t *testing.T) fleetAgentFixture {
	t.Helper()
	h := newHub(t, "")
	node := h.online("Fleet executor", nothing()).connected()
	private, public, _ := newSigningKey(t)
	hostPrivate, hostPublic, _ := newSigningKey(t)
	host, err := ssh.ParsePrivateKey([]byte(hostPrivate))
	if err != nil {
		t.Fatal(err)
	}
	key, err := sshkeys.PublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := h.store.ImportFleetCredential(t.Context(), 0, "Fleet", []byte(private), nil)
	if err != nil {
		t.Fatal(err)
	}
	inv, err = h.store.SaveFleetMachine(t.Context(), inv.Revision, "", store.FleetMachineSettings{Name: "production", Endpoint: "db.example.com", Port: 2222, Account: "deploy", CredentialID: inv.Credentials[0].ID, HostKey: hostPublic, NodeIDs: []string{node.Record.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "fleet-agent", NodeID: node.Record.ID, Name: "Fleet", ProjectID: h.projectID(t, "owner/repo"), Repo: "owner/repo", Dir: "/work"}, "prepare", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SetTopicFleetShare(t.Context(), inv.Revision, "fleet-agent", inv.Machines[0].ID, store.FleetApproval); err != nil {
		t.Fatal(err)
	}
	open := fleetRPC.OpenRequest{TopicID: "fleet-agent", Generation: 1}
	open.Binding = sshkeys.Binding{Generation: 1, OperationID: "prepare", Epoch: 1, BootID: "actual-guest-boot"}
	if _, err := h.store.AcknowledgeTopicSSH(t.Context(), node.Record.ID, open.TopicID, open.Binding); err != nil {
		t.Fatal(err)
	}
	sid := []byte("real-kex-session")
	proof, err := host.Sign(rand.Reader, sid)
	if err != nil {
		t.Fatal(err)
	}
	bind := ssh.Marshal(struct {
		Host, Session, Signature []byte
		Forward                  byte
	}{host.PublicKey().Marshal(), sid, ssh.Marshal(proof), 0})
	data := ssh.Marshal(struct {
		Session               []byte
		Type                  byte
		User, Service, Method string
		Signed                byte
		Algorithm             string
		Key, Host             []byte
	}{sid, 50, "deploy", "ssh-connection", "publickey-hostbound-v00@openssh.com", 1, key.Type(), key.Marshal(), host.PublicKey().Marshal()})
	// The clock observes timer creation, which follows pending registration. This
	// synchronizes tests on the actual wait, without sleeps or readiness polling.
	waiting := make(chan struct{}, 8)
	now := time.Now().UTC()
	h.when.Store(&now)
	h.api.Now = func() time.Time {
		waiting <- struct{}{}
		return *h.when.Load()
	}
	reports := h.api.ReportsForConnection(node)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reports.ServeHTTP(w, r.WithContext(nodes.Reported(r.Context(), node.Record.ID)))
	}))
	t.Cleanup(server.Close)
	return fleetAgentFixture{h: h, node: node, server: server, machine: inv.Machines[0], open: open, bind: bind, data: data, key: key, waiting: waiting}
}

func fleetPayload[T interface {
	fleetRPC.OpenRequest | fleetRPC.SocketRequest | fleetRPC.BindRequest | fleetRPC.SignRequest | fleetRPC.ConfigRequest
}](t *testing.T, payload T) []byte {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestFleetAgentPublicConfigBeforeAppliedBoot(t *testing.T) {
	t.Parallel()
	f := newFleetAgentFixture(t)
	topic := "fleet-before-boot"
	if _, err := f.h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: topic, NodeID: f.node.Record.ID, Name: "Preparing", ProjectID: f.h.projectID(t, "owner/repo"), Repo: "owner/repo", Dir: "/work"}, "new-prepare", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	inv, err := f.h.store.FleetInventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	inv, err = f.h.store.SetTopicFleetShare(t.Context(), inv.Revision, topic, f.machine.ID, store.FleetApproval)
	if err != nil {
		t.Fatal(err)
	}
	request := fleetRPC.ConfigRequest{TopicID: topic, Generation: 1}
	raw := sshPost(t, f.server, "/fleet-agent/config", fleetPayload(t, request), http.StatusOK)
	var response fleetRPC.ConfigResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Targets) != 1 || response.Targets[0].ID != f.machine.ID || response.Targets[0].Name != f.machine.Name || response.Targets[0].Host != f.machine.Endpoint || response.Targets[0].Account != f.machine.Account || response.Targets[0].HostKey != f.machine.HostKey || response.Targets[0].PublicKey != strings.TrimSpace(string(ssh.MarshalAuthorizedKey(f.key))) {
		t.Fatalf("public targets: %+v", response)
	}
	for _, secret := range []string{"PRIVATE KEY", "policy", "credentialId", "passphrase"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("config exposed %s: %s", secret, raw)
		}
	}
	sshPost(t, f.server, "/fleet-agent/open", fleetPayload(t, fleetRPC.OpenRequest{TopicID: topic, Generation: 1}), http.StatusForbidden)
	wrong := request
	wrong.Generation++
	sshPost(t, f.server, "/fleet-agent/config", fleetPayload(t, wrong), http.StatusForbidden)
	foreign := f.h.enroll("other owner")
	if _, err := f.h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "foreign-fleet", NodeID: foreign.ID, Name: "Foreign", ProjectID: f.h.projectID(t, "owner/repo"), Repo: "owner/repo", Dir: "/work"}, "foreign-prepare", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	sshPost(t, f.server, "/fleet-agent/config", fleetPayload(t, fleetRPC.ConfigRequest{TopicID: "foreign-fleet", Generation: 1}), http.StatusForbidden)
	inv, err = f.h.store.SetTopicFleetShare(t.Context(), inv.Revision, topic, f.machine.ID, store.FleetDeny)
	if err != nil {
		t.Fatal(err)
	}
	raw = sshPost(t, f.server, "/fleet-agent/config", fleetPayload(t, request), http.StatusOK)
	if strings.TrimSpace(string(raw)) != "{\"targets\":[]}" {
		t.Fatalf("denied config: %s", raw)
	}
	inv, err = f.h.store.SetTopicFleetShare(t.Context(), inv.Revision, topic, f.machine.ID, store.FleetApproval)
	if err != nil {
		t.Fatal(err)
	}
	settings := f.machine.FleetMachineSettings
	settings.NodeIDs = nil
	if _, err := f.h.store.SaveFleetMachine(t.Context(), inv.Revision, f.machine.ID, settings); err != nil {
		t.Fatal(err)
	}
	raw = sshPost(t, f.server, "/fleet-agent/config", fleetPayload(t, request), http.StatusOK)
	if strings.TrimSpace(string(raw)) != "{\"targets\":[]}" {
		t.Fatalf("ineligible config: %s", raw)
	}
	archived := true
	if _, err := f.h.store.SetTopicView(t.Context(), f.node.Record.ID, topic, store.TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	sshPost(t, f.server, "/fleet-agent/config", fleetPayload(t, request), http.StatusForbidden)
}

// Production enrollment, link and reverse HTTP streams prove the factory is
// wired with a connection tuple rather than a mutable registry lookup. Ordinary
// OpenSSH across node processes remains the parent integration's end-to-end test.
func TestFleetAgentReportsFactoryOverRealEnrollmentTunnel(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)
	h.api.Nodes = registry
	created := make(chan nodes.Connected, 1)
	dropped := make(chan nodes.Connected, 1)
	enroller := &nodes.Enroller{Store: h.store, Registry: registry, Logger: h.api.Logger, Reports: func(node nodes.Connected) http.Handler { created <- node; return h.api.ReportsForConnection(node) }, OnDisconnect: func(node nodes.Connected) { h.api.CancelFleetConnection(node); dropped <- node }}
	server := httptest.NewServer(enroller)
	t.Cleanup(server.Close)
	token, err := h.store.CreateEnrollmentToken(t.Context(), store.TokenGrant{})
	if err != nil {
		t.Fatal(err)
	}
	nodeAPI := httptest.NewServer(nothing())
	t.Cleanup(nodeAPI.Close)
	up := &tunnel.Uplink{}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	link := &hublink.Link{Hub: "ws" + strings.TrimPrefix(server.URL, "http"), Target: nodeAPI.Listener.Addr().String(), Token: token.Token, CredentialPath: filepath.Join(t.TempDir(), "credentials.json"), Describe: protocol.EnrollRequest{InstanceID: "ins_fleet", Name: "Fleet node", Platform: "linux", Version: "test", Token: "node-token"}, Uplink: up, Logger: h.api.Logger}
	done := make(chan error, 1)
	go func() { done <- link.Run(ctx) }()
	var connected nodes.Connected
	select {
	case connected = <-created:
	case err := <-done:
		t.Fatalf("enrollment: %v", err)
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if err := up.WaitConnected(t.Context()); err != nil {
		t.Fatal(err)
	}
	if connected.InstanceID != "ins_fleet" || connected.BaseURL == "" || connected.Record.ID == "" {
		t.Fatalf("captured connection: %+v", connected)
	}
	if _, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "fleet-tunnel", NodeID: connected.Record.ID, Name: "Fleet", ProjectID: h.projectID(t, "owner/repo"), Repo: "owner/repo", Dir: "/work"}, "prepare", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	boot := sshkeys.Binding{Generation: 1, OperationID: "prepare", Epoch: 1, BootID: "tunnel-boot"}
	if _, err := h.store.AcknowledgeTopicSSH(t.Context(), connected.Record.ID, "fleet-tunnel", boot); err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{DialContext: up.DialContext}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://hub/fleet-agent/open", bytes.NewReader(fleetPayload(t, fleetRPC.OpenRequest{TopicID: "fleet-tunnel", Generation: 1, Binding: boot})))
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var opened fleetRPC.OpenResponse
	if err := json.NewDecoder(response.Body).Decode(&opened); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || opened.SocketID == "" {
		t.Fatalf("tunnel open=%d %+v", response.StatusCode, opened)
	}
	cancel()
	select {
	case node := <-dropped:
		if node.Record.ID != connected.Record.ID || node.BaseURL != connected.BaseURL || node.InstanceID != connected.InstanceID {
			t.Fatalf("disconnected wrong connection: %+v", node)
		}
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
}

func (f fleetAgentFixture) socket(t *testing.T) string {
	t.Helper()
	var opened fleetRPC.OpenResponse
	if err := json.Unmarshal(sshPost(t, f.server, "/fleet-agent/open", fleetPayload(t, f.open), http.StatusOK), &opened); err != nil {
		t.Fatal(err)
	}
	if opened.SocketID == "" {
		t.Fatal("empty socket ID")
	}
	sshPost(t, f.server, "/fleet-agent/bind", fleetPayload(t, fleetRPC.BindRequest{SocketID: opened.SocketID, Data: f.bind}), http.StatusNoContent)
	return opened.SocketID
}

type fleetSignAnswer struct {
	status int
	body   []byte
	err    error
}

func (f fleetAgentFixture) sign(t *testing.T, socket string) <-chan fleetSignAnswer {
	t.Helper()
	raw := fleetPayload(t, fleetRPC.SignRequest{SocketID: socket, MachineID: f.machine.ID, Data: f.data})
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.server.URL+"/fleet-agent/sign", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	answers := make(chan fleetSignAnswer, 1)
	go func() {
		response, err := f.server.Client().Do(request)
		if err != nil {
			answers <- fleetSignAnswer{err: err}
			return
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		answers <- fleetSignAnswer{status: response.StatusCode, body: body, err: err}
	}()
	return answers
}

func (f fleetAgentFixture) wait(t *testing.T) {
	t.Helper()
	select {
	case <-f.waiting:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
}

func (f fleetAgentFixture) answer(t *testing.T, answers <-chan fleetSignAnswer, status int) {
	t.Helper()
	select {
	case answer := <-answers:
		if answer.err != nil || answer.status != status {
			t.Fatalf("sign status=%d err=%v body=%s", answer.status, answer.err, answer.body)
		}
		if status == http.StatusOK {
			var signature sshkeys.SignResponse
			if err := json.Unmarshal(answer.body, &signature); err != nil {
				t.Fatal(err)
			}
			if err := f.key.Verify(f.data, &ssh.Signature{Format: signature.Format, Blob: signature.Blob}); err != nil {
				t.Fatal(err)
			}
		}
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
}

func (f fleetAgentFixture) requests() []store.FleetRequest {
	var response struct {
		Requests []store.FleetRequest `json:"requests"`
	}
	f.h.call(http.MethodGet, "/api/fleet/requests", nil, http.StatusOK, &response)
	return response.Requests
}

func TestFleetAgentConcurrentOnce(t *testing.T) {
	t.Parallel()
	f := newFleetAgentFixture(t)
	first, second := f.socket(t), f.socket(t)
	var identities fleetRPC.IdentitiesResponse
	if err := json.Unmarshal(sshPost(t, f.server, "/fleet-agent/identities", fleetPayload(t, fleetRPC.SocketRequest{SocketID: first}), http.StatusOK), &identities); err != nil {
		t.Fatal(err)
	}
	if len(identities.Identities) != 1 || identities.Identities[0].MachineID != f.machine.ID {
		t.Fatalf("identities: %+v", identities)
	}
	a := f.sign(t, first)
	f.wait(t)
	requests := f.requests()
	if len(requests) != 1 {
		t.Fatalf("requests: %+v", requests)
	}
	id := requests[0].ID
	if requests[0].Machine != "production" || requests[0].Account != "deploy" || requests[0].Address != "db.example.com" || requests[0].Port != 2222 || requests[0].TopicID != f.open.TopicID || requests[0].NodeID != f.node.Record.ID {
		t.Fatalf("request facts: %+v", requests[0])
	}
	b := f.sign(t, second)
	f.wait(t)
	requests = f.requests()
	if len(requests) != 2 {
		t.Fatalf("concurrent requests: %+v", requests)
	}
	other := requests[0].ID
	if other == id {
		other = requests[1].ID
	}
	f.h.call(http.MethodPost, "/api/fleet/requests/"+id+"/decision", map[string]string{"decision": "once"}, http.StatusNoContent, nil)
	f.answer(t, a, http.StatusOK)
	f.h.call(http.MethodPost, "/api/fleet/requests/"+id+"/decision", map[string]string{"decision": "once"}, http.StatusConflict, nil)
	requests = f.requests()
	if len(requests) != 1 || requests[0].ID != other {
		t.Fatalf("Once affected another socket: %+v", requests)
	}
	f.h.call(http.MethodPost, "/api/fleet/requests/"+other+"/decision", map[string]string{"decision": "deny"}, http.StatusNoContent, nil)
	f.answer(t, b, http.StatusConflict)
	// No response replay: the same socket/payload creates a new attempt.
	a = f.sign(t, first)
	f.wait(t)
	if requests = f.requests(); len(requests) != 1 || requests[0].ID == id {
		t.Fatalf("new attempt: %+v", requests)
	}
	sshPost(t, f.server, "/fleet-agent/close", fleetPayload(t, fleetRPC.SocketRequest{SocketID: first}), http.StatusNoContent)
	f.answer(t, a, http.StatusConflict)
	if len(f.requests()) != 0 {
		t.Fatal("socket close retained approval")
	}
}

func TestFleetAgentApprovalCancellationAndReconnect(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"expiry", "policy", "allow", "machine", "remove", "reconnect", "instance", "disconnect", "stop"} {
		t.Run(event, func(t *testing.T) {
			f := newFleetAgentFixture(t)
			socket := f.socket(t)
			answers := f.sign(t, socket)
			f.wait(t)
			requests := f.requests()
			if len(requests) != 1 {
				t.Fatalf("requests: %+v", requests)
			}
			status := http.StatusConflict
			switch event {
			case "expiry":
				later := f.h.when.Load().Add(store.DefaultFleetApprovalLifetime)
				f.h.when.Store(&later)
				f.h.api.WakeFleetRequests()
			case "policy":
				inv, err := f.h.store.FleetInventory(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				f.h.call(http.MethodPut, "/api/topics/"+f.open.TopicID+"/fleet/"+f.machine.ID, struct {
					Revision uint64 `json:"revision"`
					Policy   string `json:"policy"`
				}{inv.Revision, "deny"}, http.StatusOK, nil)
				status = http.StatusForbidden
			case "allow":
				inv, err := f.h.store.FleetInventory(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				f.h.call(http.MethodPut, "/api/topics/"+f.open.TopicID+"/fleet/"+f.machine.ID, struct {
					Revision uint64 `json:"revision"`
					Policy   string `json:"policy"`
				}{inv.Revision, "allow"}, http.StatusOK, nil)
				status = http.StatusOK
			case "machine":
				inv, err := f.h.store.FleetInventory(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				settings := f.machine.FleetMachineSettings
				settings.Endpoint = "db-new.example.com"
				if _, err := f.h.store.SaveFleetMachine(t.Context(), inv.Revision, f.machine.ID, settings); err != nil {
					t.Fatal(err)
				}
				f.h.api.WakeFleetRequests()
			case "remove":
				inv, err := f.h.store.FleetInventory(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				f.h.call(http.MethodDelete, "/api/fleet/machines/"+f.machine.ID, struct {
					Revision uint64 `json:"revision"`
				}{inv.Revision}, http.StatusOK, nil)
				status = http.StatusForbidden
			case "reconnect":
				f.h.connect(f.node.Record, nothing())
				f.h.api.CancelFleetConnection(f.node)
				sshPost(t, f.server, "/fleet-agent/open", fleetPayload(t, f.open), http.StatusForbidden)
			case "instance":
				replacement := f.node
				replacement.InstanceID = "new-instance"
				f.h.fleet.put(f.node.Record.ID, replacement)
				f.h.api.CancelFleetConnection(f.node)
				sshPost(t, f.server, "/fleet-agent/open", fleetPayload(t, f.open), http.StatusForbidden)
			case "disconnect":
				f.h.fleet.Disconnect(f.node.Record.ID)
				f.h.api.CancelFleetConnection(f.node)
			case "stop":
				f.h.api.Stop()
			}
			f.answer(t, answers, status)
			f.h.call(http.MethodPost, "/api/fleet/requests/"+requests[0].ID+"/decision", map[string]string{"decision": "topic"}, http.StatusConflict, nil)
			if len(f.requests()) != 0 {
				t.Fatal("cancelled request retained attention")
			}
		})
	}
}

func TestFleetAgentBindingsAndOperatorAuthentication(t *testing.T) {
	t.Parallel()
	f := newFleetAgentFixture(t)
	wrong := f.open
	wrong.Binding.BootID = "unapplied-boot"
	sshPost(t, f.server, "/fleet-agent/open", fleetPayload(t, wrong), http.StatusForbidden)
	wrong = f.open
	wrong.TopicID = "unknown"
	sshPost(t, f.server, "/fleet-agent/open", fleetPayload(t, wrong), http.StatusForbidden)
	var opened fleetRPC.OpenResponse
	if err := json.Unmarshal(sshPost(t, f.server, "/fleet-agent/open", fleetPayload(t, f.open), http.StatusOK), &opened); err != nil {
		t.Fatal(err)
	}
	sshPost(t, f.server, "/fleet-agent/bind", fleetPayload(t, fleetRPC.BindRequest{SocketID: opened.SocketID, Data: []byte("malformed")}), http.StatusBadRequest)
	sshPost(t, f.server, "/fleet-agent/sign", fleetPayload(t, fleetRPC.SignRequest{SocketID: opened.SocketID, MachineID: f.machine.ID, Data: f.data}), http.StatusForbidden)
	sshPost(t, f.server, "/fleet-agent/bind", fleetPayload(t, fleetRPC.BindRequest{SocketID: opened.SocketID, Data: f.bind}), http.StatusNoContent)
	sshPost(t, f.server, "/fleet-agent/bind", fleetPayload(t, fleetRPC.BindRequest{SocketID: opened.SocketID, Data: f.bind}), http.StatusBadRequest)
	sshPost(t, f.server, "/fleet-agent/sign", fleetPayload(t, fleetRPC.SignRequest{SocketID: opened.SocketID, MachineID: f.machine.ID, Data: []byte("ordinary-publickey")}), http.StatusBadRequest)
	if len(f.requests()) != 0 {
		t.Fatal("invalid auth created an approval request")
	}
	answers := f.sign(t, opened.SocketID)
	f.wait(t)
	requests := f.requests()
	if len(requests) != 1 {
		t.Fatalf("requests: %+v", requests)
	}
	id := requests[0].ID
	token := f.h.token
	f.h.token = ""
	f.h.call(http.MethodGet, "/api/fleet/requests", nil, http.StatusUnauthorized, nil)
	f.h.call(http.MethodPost, "/api/fleet/requests/"+id+"/decision", map[string]string{"decision": "once"}, http.StatusUnauthorized, nil)
	f.h.token = token
	f.h.call(http.MethodPost, "/api/fleet/requests/"+id+"/decision", struct {
		Decision string `json:"decision"`
		Duration int    `json:"duration"`
	}{"timed", 999}, http.StatusBadRequest, nil)
	f.h.call(http.MethodPost, "/api/fleet/requests/"+id+"/decision", map[string]string{"decision": "forever"}, http.StatusBadRequest, nil)
	f.h.call(http.MethodPost, "/api/fleet/requests/"+id+"/decision", map[string]string{"decision": "topic"}, http.StatusNoContent, nil)
	f.answer(t, answers, http.StatusOK)
	// Topic permit authorizes fresh signatures, not stored signature responses.
	f.answer(t, f.sign(t, opened.SocketID), http.StatusOK)
	sshPost(t, f.server, "/fleet-agent/close", fleetPayload(t, fleetRPC.SocketRequest(opened)), http.StatusNoContent)
	sshPost(t, f.server, "/fleet-agent/identities", fleetPayload(t, fleetRPC.SocketRequest(opened)), http.StatusForbidden)
	noConnection := httptest.NewServer(f.h.api.Reports())
	t.Cleanup(noConnection.Close)
	sshPost(t, noConnection, "/fleet-agent/open", fleetPayload(t, f.open), http.StatusForbidden)
}
