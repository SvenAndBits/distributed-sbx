package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

func sshPost(t *testing.T, server *httptest.Server, path string, payload []byte, status int) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status {
		t.Fatalf("%s = %d: %s", path, response.StatusCode, body)
	}
	return body
}

func sshPayload(t *testing.T, path, topic string, binding sshkeys.Binding, keyID string) []byte {
	t.Helper()
	var request any
	switch path {
	case "/ssh-agent/context":
		request = sshkeys.ContextRequest{TopicID: topic, Generation: binding.Generation}
	case "/ssh-agent/applied", "/ssh-agent/identities":
		request = sshkeys.BindingRequest{TopicID: topic, Binding: binding}
	case "/ssh-agent/sign":
		request = sshkeys.SignRequest{TopicID: topic, Binding: binding, KeyID: keyID, Data: []byte("payload")}
	default:
		t.Fatalf("unknown SSH test path: %s", path)
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func sshTopic(t *testing.T, h *hub) (string, string, sshkeys.Binding, sshkeys.Key) {
	t.Helper()
	h.useProjectMetadata(t, "owner/repo", 71)
	private, _, _ := newSigningKey(t)
	snapshot, err := h.store.ImportSSHKey(t.Context(), 0, "test", []byte(private), nil)
	if err != nil {
		t.Fatal(err)
	}
	node := h.online("SSH owner", &machine{})
	nodeID := node.record.ID
	select {
	case <-h.api.NodeConnected(node.connected(), alreadyRegistered()):
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	topicID := "ssh-topic"
	if _, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: topicID, NodeID: nodeID, ProjectID: h.projectID(t, "owner/repo"), Repo: "owner/repo", Dir: "/work", Name: "SSH"}, "ssh-op", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	binding := sshkeys.Binding{OperationID: "ssh-op", Generation: 1, Epoch: 1, Revision: snapshot.Revision, BootID: "guest-boot"}
	if _, err := h.store.AcknowledgeTopicSSH(t.Context(), nodeID, topicID, binding); err != nil {
		t.Fatal(err)
	}
	return nodeID, topicID, binding, snapshot.Keys[0]
}

func sshPendingRestart(t *testing.T, h *hub, nodeID, topic string) sshkeys.Binding {
	t.Helper()
	ready, err := h.store.ApplyLifecycleProgress(t.Context(), topic, lifecycle.Progress{
		OperationID: "ssh-op", Generation: 1, Daemon: "ins_" + nodeID, Seq: 1, Status: lifecycle.StatusSucceeded,
	}, "ins_"+nodeID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.IntendLifecycle(t.Context(), topic, lifecycle.KindRestart, "ssh-restart", ready.Revision); err != nil {
		t.Fatal(err)
	}
	state, err := h.store.TopicSSHState(t.Context(), topic)
	if err != nil || state.Pending == nil {
		t.Fatalf("test requires pending application: %+v %v", state, err)
	}
	binding := state.Pending.Binding
	binding.BootID = "pending-boot"
	return binding
}

// Observing Done locates the request at its context-aware wait without sleeping
// or depending on HTTP goroutine scheduling. Body consumption is tracked separately.
type sshWaitingContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *sshWaitingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

type sshReadObserved struct {
	io.ReadCloser
	read *atomic.Bool
}

func (b *sshReadObserved) Read(p []byte) (int, error) {
	b.read.Store(true)
	return b.ReadCloser.Read(p) //nolint:wrapcheck // Preserve the io.Reader EOF contract.
}

func TestSSHReconnectWaitsForInventoryBeforeEveryAgentOperation(t *testing.T) {
	t.Parallel()
	const timeout = 5 * time.Second
	paths := []string{"/ssh-agent/context", "/ssh-agent/applied", "/ssh-agent/identities", "/ssh-agent/sign"}
	h := newHub(t, "")
	nodeID, topic, binding, key := sshTopic(t, h)
	before, err := h.store.TopicSSHState(t.Context(), topic)
	if err != nil {
		t.Fatal(err)
	}
	inventoryEntered, releaseInventory := make(chan struct{}), make(chan struct{})
	unblockInventory := sync.OnceFunc(func() { close(releaseInventory) })
	defer unblockInventory()
	current, ok := h.fleet.Get(nodeID)
	if !ok {
		t.Fatal("node is missing")
	}
	reconnected := h.connect(current.Record, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sandboxFileFixture(w, r) {
			return
		}
		if r.URL.Path != "/topic-lifecycle-inventory" {
			http.NotFound(w, r)
			return
		}
		close(inventoryEntered)
		select {
		case <-releaseInventory:
		case <-r.Context().Done():
			return
		}
		write(t, w, protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{
			TopicID: topic, Daemon: "ins_" + nodeID, Seq: 1, OperationID: binding.OperationID, Generation: binding.Generation,
			Outcome: protocol.OperationFailed, Evidence: protocol.LifecycleEvidenceNone,
			Failure: &protocol.LifecycleFailure{Category: "infrastructure", Code: "process_lost", Message: "preparation was interrupted", Generation: binding.Generation},
		}}})
	}))
	reconciled := h.api.NodeConnected(reconnected.connected(), alreadyRegistered())
	select {
	case <-inventoryEntered:
	case <-time.After(timeout):
		t.Fatal("inventory was not requested")
	}
	type observedRequest struct {
		waiting *sshWaitingContext
		read    *atomic.Bool
	}
	observed := make(chan observedRequest, len(paths))
	handler := h.api.Reports()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		waiting := &sshWaitingContext{Context: r.Context(), waiting: make(chan struct{})}
		read := &atomic.Bool{}
		r.Body = &sshReadObserved{ReadCloser: r.Body, read: read}
		observed <- observedRequest{waiting: waiting, read: read}
		//nolint:contextcheck // waiting embeds r.Context(); observing Done preserves its cancellation and values, which the analyzer cannot trace through the wrapper.
		handler.ServeHTTP(w, r.WithContext(nodes.Reported(waiting, nodeID)))
	}))
	t.Cleanup(server.Close)
	type answer struct {
		response *http.Response
		err      error
	}
	answers := make(chan answer, len(paths))
	for _, path := range paths {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, bytes.NewReader(sshPayload(t, path, topic, binding, key.ID)))
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			response, err := server.Client().Do(request)
			answers <- answer{response: response, err: err}
		}()
	}
	for range paths {
		var request observedRequest
		select {
		case request = <-observed:
		case <-time.After(timeout):
			t.Fatal("SSH request did not arrive")
		}
		select {
		case <-request.waiting.waiting:
		case <-time.After(timeout):
			t.Fatal("SSH request never reached reconciliation wait")
		}
		if request.read.Load() {
			t.Fatal("SSH consumed its payload before lifecycle reconciliation completed")
		}
	}
	during, err := h.store.TopicSSHState(t.Context(), topic)
	if err != nil || !reflect.DeepEqual(before, during) {
		t.Fatal("blocked SSH request changed application state")
	}
	unblockInventory()
	select {
	case <-reconciled:
	case <-time.After(timeout):
		t.Fatal("reconciliation failed to finish")
	}
	for range paths {
		select {
		case result := <-answers:
			if result.err != nil {
				t.Fatal(result.err)
			}
			data, err := io.ReadAll(result.response.Body)
			closeErr := result.response.Body.Close()
			if err != nil || closeErr != nil {
				t.Fatalf("read SSH response: %v %v", err, closeErr)
			}
			if result.response.StatusCode != http.StatusForbidden || bytes.Contains(data, []byte(`"blob"`)) {
				t.Fatalf("retired binding was authorized: %d %s", result.response.StatusCode, data)
			}
		case <-time.After(timeout):
			t.Fatal("SSH did not resume after reconciliation")
		}
	}
	after, err := h.store.TopicSSHState(t.Context(), topic)
	if err != nil || after.Epoch <= binding.Epoch {
		t.Fatalf("failed reconciliation did not retire epoch: %+v %v", after, err)
	}
}

func TestSSHRouteBoundsAcceptLargePayloadsWithoutChangingOtherRoutes(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	nodeID, topic, binding, key := sshTopic(t, h)
	server := h.reports(nodeID)
	for _, size := range []int{64 << 10, sshkeys.MaxSignDataBytes} {
		data := bytes.Repeat([]byte("s"), size)
		request, err := json.Marshal(sshkeys.SignRequest{TopicID: topic, Binding: binding, KeyID: key.ID, Data: data})
		if err != nil {
			t.Fatal(err)
		}
		response := sshPost(t, server, "/ssh-agent/sign", request, http.StatusOK)
		var signature sshkeys.SignResponse
		if err := json.Unmarshal(response, &signature); err != nil {
			t.Fatal(err)
		}
		public, err := sshkeys.PublicKey(key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		if err := public.Verify(data, &ssh.Signature{Format: signature.Format, Blob: signature.Blob}); err != nil {
			t.Fatal(err)
		}
	}
	settings := sshkeys.Settings{AdditionalKnownHosts: strings.Repeat("git.example.test "+key.PublicKey+"\n", 1024)}
	if len(settings.AdditionalKnownHosts) <= 64<<10 {
		t.Fatal("host trust fixture does not cross the old HTTP bound")
	}
	h.call(http.MethodPut, "/api/settings/ssh", map[string]any{"revision": binding.Revision, "settings": settings}, http.StatusNoContent, nil)
	stored, err := h.store.SSHSettings(t.Context())
	if err != nil || stored.AdditionalKnownHosts != settings.AdditionalKnownHosts {
		t.Fatalf("large host trust was not stored: %v", err)
	}
	// The old default still protects unrelated endpoints.
	h.call(http.MethodPut, "/api/settings/sandbox-log-level", json.RawMessage(`{"level":"debug","extra":"`+strings.Repeat("x", 64<<10)+`"}`), http.StatusRequestEntityTooLarge, nil)
	tooLarge, err := json.Marshal(sshkeys.SignRequest{TopicID: topic, Binding: binding, KeyID: key.ID, Data: make([]byte, sshkeys.MaxSignDataBytes+1)})
	if err != nil {
		t.Fatal(err)
	}
	sshPost(t, server, "/ssh-agent/sign", tooLarge, http.StatusRequestEntityTooLarge)
	for _, malformed := range [][]byte{[]byte(`{"data":"secret-not-base64"}`), []byte(`{} {"secret":"second-value"}`), []byte(`{"privateKey":"unexpected-secret"}`)} {
		body := sshPost(t, server, "/ssh-agent/sign", malformed, http.StatusBadRequest)
		if bytes.Contains(body, []byte("secret")) {
			t.Fatal("malformed signing request was echoed")
		}
	}
}

func TestSSHReportsRequireCurrentOwnerInstanceAndAppliedBoot(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	nodeID, topic, binding, key := sshTopic(t, h)
	owner := h.reports(nodeID)
	other := h.online("other", &machine{}).record.ID
	otherConnection, ok := h.fleet.Get(other)
	if !ok {
		t.Fatal("other node is not connected")
	}
	select {
	case <-h.api.NodeConnected(otherConnection, alreadyRegistered()):
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	foreign := h.reports(other)
	noTunnel := httptest.NewServer(h.api.Reports())
	t.Cleanup(noTunnel.Close)
	paths := []string{"/ssh-agent/context", "/ssh-agent/applied", "/ssh-agent/identities", "/ssh-agent/sign"}
	for _, path := range paths {
		body := sshPayload(t, path, topic, binding, key.ID)
		sshPost(t, noTunnel, path, body, http.StatusForbidden)
		sshPost(t, foreign, path, body, http.StatusForbidden)
		answer := sshPost(t, owner, path, body, http.StatusOK)
		if bytes.Contains(answer, []byte("PRIVATE KEY")) || bytes.Contains(answer, []byte("privateKey")) {
			t.Fatal("control route returned private material")
		}
		wrong := binding
		wrong.Generation++
		sshPost(t, owner, path, sshPayload(t, path, topic, wrong, key.ID), http.StatusForbidden)
	}
	for _, path := range paths[1:] {
		for _, mutate := range []func(*sshkeys.Binding){func(b *sshkeys.Binding) { b.Epoch++ }, func(b *sshkeys.Binding) { b.BootID = "old" }, func(b *sshkeys.Binding) { b.OperationID = "old" }, func(b *sshkeys.Binding) { b.Revision++ }} {
			wrong := binding
			mutate(&wrong)
			sshPost(t, owner, path, sshPayload(t, path, topic, wrong, key.ID), http.StatusForbidden)
		}
	}
	current, ok := h.fleet.Get(nodeID)
	if !ok {
		t.Fatal("missing node")
	}
	current.InstanceID = "replacement-instance"
	h.fleet.put(nodeID, current)
	for _, path := range paths {
		sshPost(t, owner, path, sshPayload(t, path, topic, binding, key.ID), http.StatusForbidden)
	}
}

type sshGatedBody struct {
	io.ReadCloser
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *sshGatedBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.entered); <-b.release })
	return b.ReadCloser.Read(p) //nolint:wrapcheck // Preserve io.Reader's exact EOF contract through the gate.
}

func TestSSHReportsRecheckInstanceBeforeDeliveringEveryAnswer(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/ssh-agent/context", "/ssh-agent/applied", "/ssh-agent/identities", "/ssh-agent/sign"} {
		t.Run(path, func(t *testing.T) {
			h := newHub(t, "")
			nodeID, topic, binding, key := sshTopic(t, h)
			if path == "/ssh-agent/applied" {
				binding = sshPendingRestart(t, h, nodeID, topic)
			}
			before, err := h.store.TopicSSHState(t.Context(), topic)
			if err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			handler := h.api.Reports()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Body = &sshGatedBody{ReadCloser: r.Body, entered: entered, release: release}
				handler.ServeHTTP(w, r.WithContext(nodes.Reported(r.Context(), nodeID)))
			}))
			t.Cleanup(server.Close)
			payload := sshPayload(t, path, topic, binding, key.ID)
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, bytes.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			responses := make(chan *http.Response, 1)
			failures := make(chan error, 1)
			go func() {
				response, err := server.Client().Do(request)
				if err != nil {
					failures <- err
					return
				}
				responses <- response
			}()
			select {
			case <-entered:
			case err := <-failures:
				t.Fatal(err)
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			current, ok := h.fleet.Get(nodeID)
			if !ok {
				t.Fatal("node was not current at the first check")
			}
			current.InstanceID = "superseding-instance"
			h.fleet.put(nodeID, current)
			// Sending releases the one blocked read; deferred close covers failures.
			release <- struct{}{}
			select {
			case response := <-responses:
				defer func() { _ = response.Body.Close() }()
				body, err := io.ReadAll(response.Body)
				if err != nil {
					t.Fatal(err)
				}
				if response.StatusCode != http.StatusForbidden || bytes.Contains(body, []byte("blob")) {
					t.Fatalf("stale response delivered: %d %s", response.StatusCode, body)
				}
			case err := <-failures:
				t.Fatal(err)
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			after, err := h.store.TopicSSHState(t.Context(), topic)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("rejected old request mutated SSH state: before=%+v after=%+v err=%v", before, after, err)
			}
		})
	}
}

func TestSSHPendingApplicationCommitCannotBeCrossedByInstanceReplacement(t *testing.T) {
	t.Parallel()
	const timeout = 10 * time.Second
	h := newHub(t, "")
	nodeID, topic, _, key := sshTopic(t, h)
	binding := sshPendingRestart(t, h, nodeID, topic)
	pending, err := h.store.TopicSSHState(t.Context(), topic)
	if err != nil || pending.Pending == nil || pending.Pending.Binding.OperationID != binding.OperationID {
		t.Fatalf("test requires pending restart application: %+v %v", pending, err)
	}
	current, ok := h.fleet.Get(nodeID)
	if !ok {
		t.Fatal("node is not connected")
	}
	other := h.database.Raw(t)
	transaction, err := other.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()
	if _, err := transaction.ExecContext(t.Context(), "UPDATE topic_ssh SET access_epoch = access_epoch WHERE topic_id = ?", topic); err != nil {
		t.Fatal(err)
	}
	guarded := make(chan struct{})
	h.fleet.mu.Lock()
	h.fleet.connectionApplyStarted = guarded
	h.fleet.mu.Unlock()
	server := h.reports(nodeID)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/ssh-agent/applied", bytes.NewReader(sshPayload(t, "/ssh-agent/applied", topic, binding, key.ID)))
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		response *http.Response
		err      error
	}
	answered := make(chan answer, 1)
	go func() {
		response, err := server.Client().Do(request)
		answered <- answer{response: response, err: err}
	}()
	select {
	case <-guarded:
	case <-time.After(timeout):
		t.Fatal("applied endpoint did not enter a connection-guarded transaction")
	}
	if h.fleet.mu.TryLock() {
		h.fleet.mu.Unlock()
		t.Fatal("applied endpoint released the replacement lock before SQLite could commit")
	}
	replacing, replaced := make(chan struct{}), make(chan struct{})
	current.InstanceID = "new-instance"
	go func() {
		close(replacing)
		h.fleet.put(nodeID, current)
		close(replaced)
	}()
	<-replacing
	if err := transaction.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-answered:
		if result.err != nil {
			t.Fatal(result.err)
		}
		defer func() { _ = result.response.Body.Close() }()
		var application sshkeys.Application
		if err := json.NewDecoder(result.response.Body).Decode(&application); err != nil {
			t.Fatal(err)
		}
		if result.response.StatusCode != http.StatusOK || application.Binding != binding {
			t.Fatalf("committed acknowledgment was reported as rejected: %d %+v", result.response.StatusCode, application)
		}
	case <-time.After(timeout):
		t.Fatal("guarded acknowledgment did not finish")
	}
	select {
	case <-replaced:
	case <-time.After(timeout):
		t.Fatal("replacement stayed blocked after the transaction")
	}
	applied, err := h.store.TopicSSHState(t.Context(), topic)
	if err != nil || applied.Pending != nil || applied.Applied == nil || applied.Applied.Binding != binding {
		t.Fatalf("application did not commit before replacement: %+v %v", applied, err)
	}
	sshPost(t, server, "/ssh-agent/applied", sshPayload(t, "/ssh-agent/applied", topic, binding, key.ID), http.StatusForbidden)
	after, err := h.store.TopicSSHState(t.Context(), topic)
	if err != nil || !reflect.DeepEqual(applied, after) {
		t.Fatal("rejected stale acknowledgment changed SSH state")
	}
}

func TestSSHSettingsRevisionSelectionsAndRedactedErrors(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	private, _, _ := newSigningKey(t)
	importBody := map[string]any{"revision": 0, "label": "my key", "privateKey": private, "passphrase": "discarded-passphrase-sentinel"}
	h.call(http.MethodPost, "/api/settings/ssh/keys", importBody, http.StatusNoContent, nil)
	var status api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &status)
	if status.SSH.Revision != 1 || len(status.SSH.Keys) != 1 || status.SSH.SigningKeyID != "" || status.SSH.AuthenticationKeyID != "" {
		t.Fatalf("import selected a key: %+v", status.SSH)
	}
	key := status.SSH.Keys[0]
	h.call(http.MethodPost, "/api/settings/ssh/keys", importBody, http.StatusConflict, nil)
	importBody["revision"] = 1
	h.call(http.MethodPost, "/api/settings/ssh/keys", importBody, http.StatusConflict, nil)
	settings := sshkeys.Settings{SigningKeyID: key.ID, AuthenticationKeyID: key.ID, CommitterName: "Explicit User", CommitterEmail: "user@example.com"}
	h.call(http.MethodPut, "/api/settings/ssh", map[string]any{"revision": 1, "settings": settings}, http.StatusNoContent, nil)
	h.call(http.MethodDelete, "/api/settings/ssh/keys/"+key.ID, map[string]uint64{"revision": 2}, http.StatusConflict, nil)
	settings.SigningKeyID, settings.AuthenticationKeyID = "", ""
	h.call(http.MethodPut, "/api/settings/ssh", map[string]any{"revision": 2, "settings": settings}, http.StatusNoContent, nil)
	h.call(http.MethodDelete, "/api/settings/ssh/keys/"+key.ID, map[string]uint64{"revision": 3}, http.StatusNoContent, nil)
	for _, body := range []map[string]any{{"label": "test", "privateKey": private}, {"revision": 4, "label": "test", "privateKey": "secret-error-sentinel"}, {"revision": 4, "label": "test", "privateKey": private, "passphrase": 123}} {
		var problem map[string]string
		h.call(http.MethodPost, "/api/settings/ssh/keys", body, http.StatusBadRequest, &problem)
		if strings.Contains(problem["error"], "secret-error-sentinel") || strings.Contains(problem["error"], private) {
			t.Fatal("secret echoed in import error")
		}
	}
	if strings.Contains(h.said.String(), "secret-error-sentinel") || strings.Contains(h.said.String(), "discarded-passphrase-sentinel") {
		t.Fatal("import secrets reached logs")
	}
	without := newHubWithoutDEK(t)
	without.call(http.MethodPost, "/api/settings/ssh/keys", map[string]any{"revision": 0, "label": "test", "privateKey": private}, http.StatusServiceUnavailable, nil)
	without.call(http.MethodGet, "/api/settings", nil, http.StatusOK, nil)
}

func TestSSHRegistrationPaginatesAndSeparatesAuthenticationAndSigning(t *testing.T) {
	t.Parallel()
	private, public, _ := newSigningKey(t)
	_, other, _ := newSigningKey(t)
	var mu sync.Mutex
	pages := []string{}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("public-account key lookup sent a token")
		}
		mu.Lock()
		pages = append(pages, r.URL.RequestURI())
		mu.Unlock()
		switch r.URL.Path {
		case "/users/operator/keys":
			if r.URL.Query().Get("page") == "1" {
				keys := make([]map[string]string, 100)
				for i := range keys {
					keys[i] = map[string]string{"key": other}
				}
				write(t, w, keys)
			} else {
				write(t, w, []map[string]string{{"key": public + " a different comment"}})
			}
		case "/users/operator/ssh_signing_keys":
			write(t, w, []map[string]string{{"key": other}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	h := newHub(t, github.URL)
	if _, err := h.store.SaveGithub(t.Context(), 0, store.GithubPAT, "token-must-not-cross-public-lookup", "operator", ""); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodPost, "/api/settings/ssh/keys", map[string]any{"revision": 0, "label": "test", "privateKey": private}, http.StatusNoContent, nil)
	var status api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &status)
	if len(status.SSH.Keys) != 1 {
		t.Fatal("missing key")
	}
	registration := status.SSH.Registration[status.SSH.Keys[0].ID]
	if registration.Authentication != "registered" || registration.Signing != "not-registered" {
		t.Fatalf("registration: %+v", registration)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(pages) != 3 {
		t.Fatalf("pages: %v", pages)
	}
}

func TestSSHRegistrationFailureIsUnknownAndDoesNotBlockImport(t *testing.T) {
	t.Parallel()
	private, _, _ := newSigningKey(t)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/keys") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		write(t, w, []map[string]string{})
	}))
	t.Cleanup(github.Close)
	h := newHub(t, github.URL)
	if _, err := h.store.SaveGithub(t.Context(), 0, store.GithubPAT, "kept-token", "operator", ""); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodPost, "/api/settings/ssh/keys", map[string]any{"revision": 0, "label": "test", "privateKey": private}, http.StatusNoContent, nil)
	var status api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &status)
	registration := status.SSH.Registration[status.SSH.Keys[0].ID]
	if registration.Authentication != "unknown" || registration.Signing != "not-registered" {
		t.Fatalf("registration: %+v", registration)
	}
}

func TestSSHRegistrationCombinesDistinctConnectedAccounts(t *testing.T) {
	t.Parallel()
	private, public, _ := newSigningKey(t)
	var mu sync.Mutex
	requests := map[string]int{}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("public lookup sent a credential")
		}
		mu.Lock()
		requests[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/users/first/keys", "/users/first/ssh_signing_keys":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/users/second/keys":
			write(t, w, []map[string]string{{"key": public}})
		case "/users/second/ssh_signing_keys":
			write(t, w, []map[string]string{})
		default:
			t.Errorf("unexpected lookup: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	h := newHub(t, github.URL)
	for i, login := range []string{"first", "second", "second"} {
		if _, err := h.store.SaveGithub(t.Context(), 0, store.GithubPAT, fmt.Sprintf("token-%d", i), login, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.store.ImportSSHKey(t.Context(), 0, "test", []byte(private), nil); err != nil {
		t.Fatal(err)
	}
	var status api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &status)
	if len(status.SSH.Keys) != 1 || len(status.Github.Logins) != 2 {
		t.Fatalf("status: %+v", status)
	}
	registration := status.SSH.Registration[status.SSH.Keys[0].ID]
	if registration.Authentication != "registered" || registration.Signing != "unknown" {
		t.Fatalf("registration: %+v", registration)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 4 {
		t.Fatalf("requests: %v", requests)
	}
	for path, count := range requests {
		if count != 1 {
			t.Fatalf("lookup %s repeated %d times", path, count)
		}
	}
}

func TestSSHDriftUsesAppliedRevisionAndNeverGuessesBeforeApplication(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	nodeID, topic, binding, _ := sshTopic(t, h)
	var drift api.TopicConfigDriftResponse
	h.call(http.MethodGet, "/api/topics/"+topic+"/config-drift", nil, http.StatusOK, &drift)
	if !drift.Recorded || drift.Changed || drift.AppliedSSHRevision == nil || *drift.AppliedSSHRevision != binding.Revision {
		t.Fatalf("initial drift: %+v", drift)
	}
	if _, err := h.store.UpdateSSHSettings(t.Context(), binding.Revision, sshkeys.Settings{}); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodGet, "/api/topics/"+topic+"/config-drift", nil, http.StatusOK, &drift)
	if !drift.Changed || drift.SSHRevision == nil || *drift.SSHRevision != binding.Revision+1 {
		t.Fatalf("revision drift: %+v", drift)
	}
	if _, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "pending-topic", NodeID: nodeID, Name: "pending", ProjectID: h.projectID(t, "owner/repo"), Repo: "owner/repo", Dir: "/work"}, "pending-op", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	drift = api.TopicConfigDriftResponse{}
	h.call(http.MethodGet, "/api/topics/pending-topic/config-drift", nil, http.StatusOK, &drift)
	if drift.Recorded || drift.Changed || drift.AppliedSSHRevision != nil || drift.SSHRevision != nil {
		t.Fatalf("guessed pending drift: %+v", drift)
	}
}

func TestSSHPayloadLimitsAndOperatorAuthentication(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	nodeID, topic, binding, key := sshTopic(t, h)
	server := h.reports(nodeID)
	oversized, err := json.Marshal(sshkeys.SignRequest{TopicID: topic, Binding: binding, KeyID: key.ID, Data: make([]byte, sshkeys.MaxSignDataBytes+1)})
	if err != nil {
		t.Fatal(err)
	}
	sshPost(t, server, "/ssh-agent/sign", oversized, http.StatusRequestEntityTooLarge)
	for _, mutation := range []struct{ method, path string }{{http.MethodPost, "/api/settings/ssh/keys"}, {http.MethodPut, "/api/settings/ssh"}, {http.MethodDelete, "/api/settings/ssh/keys/" + key.ID}} {
		request, err := http.NewRequestWithContext(t.Context(), mutation.method, h.url+mutation.path, strings.NewReader(`{"revision":0}`))
		if err != nil {
			t.Fatal(err)
		}
		response, err := h.client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthed %s = %d", mutation.path, response.StatusCode)
		}
	}
	// The replacement removes the old private-key delivery surface completely.
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/signing-credential?topic="+topic, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("old private-key route still served: %d", response.StatusCode)
	}
}
