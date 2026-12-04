package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// terminalNode is a fake node's terminal routes: it keeps the terminals it
// opened and records the open commands it was sent.
type terminalNode struct {
	mu        sync.Mutex
	terminals []protocol.Terminal
	opened    []protocol.TerminalOpenCommand
}

func (f *terminalNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/topics/tpc_shell/terminals":
		var command protocol.TerminalOpenCommand
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.opened = append(f.opened, command)
		opened := protocol.Terminal{ID: "trm_one", TopicID: command.TopicID, CreatedAt: time.Now().UTC()}
		f.terminals = append(f.terminals, opened)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(protocol.TerminalCreationResult{
			ID: opened.ID, TopicID: opened.TopicID, CreatedAt: opened.CreatedAt,
			Launch: protocol.TerminalLaunch{Shell: protocol.ShellCommand{Executable: "/bin/sh", Args: []string{"-l"}}},
		})
	case r.Method == http.MethodGet && (r.URL.Path == "/topics/tpc_shell/terminals" || r.URL.Path == "/terminals"):
		_ = json.NewEncoder(w).Encode(f.terminals)
	case r.Method == http.MethodDelete && r.URL.Path == "/terminals/trm_one":
		if r.URL.Query().Get("force") != "true" {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(protocol.TerminalTrouble{
				Error: "1 process(es) are running in this terminal", Kind: protocol.TerminalBusy,
				Processes: []protocol.TerminalProcess{{PID: 42, PPID: 41, Command: "vim"}},
			})
			return
		}
		f.terminals = nil
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Path == "/topic-lifecycle-inventory":
		// The hub reconciles lifecycles on connect; this node holds none.
		_ = json.NewEncoder(w).Encode(protocol.LifecycleInventory{})
	default:
		_, _ = w.Write([]byte("[]"))
	}
}

// A terminal opens, lists and closes on a sandboxed topic
// row, through a node reached over a real loopback tunnel.
func TestTerminalsOpenListAndCloseOnASandboxedTopic(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	registry := nodes.NewRegistry()
	h.api.Nodes = registry
	t.Cleanup(registry.CloseAll)
	hubServer := httptest.NewServer(&nodes.Enroller{
		Store: h.store, Registry: registry, Logger: h.api.Logger, Reports: h.api.ReportsForConnection,
		OnConnect: h.api.NodeConnected, OnDisconnect: h.api.CancelFleetConnection,
	})
	t.Cleanup(hubServer.Close)
	ctx := t.Context()
	key, err := h.store.CreateEnrollmentToken(ctx, store.TokenGrant{})
	if err != nil {
		t.Fatal(err)
	}
	description := protocol.EnrollRequest{Name: "sandbox host", Platform: "linux", Version: "test"}
	enrolled, err := h.store.Enroll(ctx, key.Token, description)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := createTestTopic(ctx, h.store, store.Topic{
		ID: "tpc_shell", NodeID: enrolled.Node.ID, Name: "shell",
		NameSource: store.NameUser, CreatedAt: store.Stamp(at(0)),
	}); err != nil {
		t.Fatal(err)
	}

	fake := &terminalNode{}
	const nodeToken = "ndt_terminals"
	nodeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+nodeToken {
			http.Error(w, "unknown credential", http.StatusUnauthorized)
			return
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(nodeServer.Close)
	credentialPath := filepath.Join(t.TempDir(), "credentials.json")
	hubURL := "ws" + strings.TrimPrefix(hubServer.URL, "http")
	if err := hublink.SaveCredentials(credentialPath, hublink.Credentials{
		Version: hublink.CredentialsVersion, Hub: hubURL, NodeID: enrolled.Node.ID, Credential: enrolled.Credential,
	}); err != nil {
		t.Fatal(err)
	}
	description.InstanceID, description.Token = "ins_terminals", nodeToken
	linkCtx, cancel := context.WithCancel(ctx)
	up := &tunnel.Uplink{}
	finished := make(chan error, 1)
	go func() {
		finished <- (&hublink.Link{
			Hub: hubURL, Target: nodeServer.Listener.Addr().String(), CredentialPath: credentialPath,
			Describe: description, Uplink: up, Logger: h.api.Logger,
		}).Run(linkCtx)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-finished; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	readyCtx, done := context.WithTimeout(ctx, 10*time.Second)
	defer done()
	if err := up.WaitConnected(readyCtx); err != nil {
		t.Fatalf("node link did not connect: %v", err)
	}
	waitFor(t, "the node to register", func() bool {
		_, connected := registry.Get(enrolled.Node.ID)
		return connected
	})

	shells := protocol.DefaultShellList()
	shells.Entries[0] = protocol.ShellEntry{Kind: protocol.ShellFish, Enabled: false}
	if err := h.store.SetShellList(ctx, shells); err != nil {
		t.Fatal(err)
	}
	var opened protocol.TerminalCreationResult
	h.call(http.MethodPost, "/api/topics/tpc_shell/terminals", nil, http.StatusCreated, &opened)
	if opened.ID != "trm_one" || opened.TopicID != "tpc_shell" {
		t.Fatalf("opened = %+v", opened)
	}
	fake.mu.Lock()
	commands := append([]protocol.TerminalOpenCommand(nil), fake.opened...)
	fake.mu.Unlock()
	if len(commands) != 1 || commands[0].TopicID != "tpc_shell" || !reflect.DeepEqual(commands[0].Shells, shells) {
		t.Fatalf("the node was sent %+v, want the topic and the hub's shell list", commands)
	}

	var listed []protocol.Terminal
	h.call(http.MethodGet, "/api/topics/tpc_shell/terminals", nil, http.StatusOK, &listed)
	if len(listed) != 1 || listed[0].ID != "trm_one" {
		t.Fatalf("listed = %+v", listed)
	}
	overview := h.overview()
	if len(overview.Topics) != 1 || len(overview.Topics[0].Terminals) != 1 || overview.Topics[0].Terminals[0].ID != "trm_one" {
		t.Fatalf("overview topics = %+v, want the topic carrying its terminal", overview.Topics)
	}

	// Unforced, the node's busy answer passes through with its processes.
	var trouble protocol.TerminalTrouble
	h.call(http.MethodDelete, "/api/topics/tpc_shell/terminals/trm_one", nil, http.StatusConflict, &trouble)
	if trouble.Kind != protocol.TerminalBusy || len(trouble.Processes) != 1 || trouble.Processes[0].Command != "vim" {
		t.Fatalf("busy close = %+v", trouble)
	}
	h.call(http.MethodDelete, "/api/topics/tpc_shell/terminals/trm_unknown?force=true", nil, http.StatusNotFound, nil)
	h.call(http.MethodDelete, "/api/topics/tpc_shell/terminals/trm_one?force=true", nil, http.StatusNoContent, nil)
	h.call(http.MethodGet, "/api/topics/tpc_shell/terminals", nil, http.StatusOK, &listed)
	if len(listed) != 0 {
		t.Fatalf("listed after close = %+v", listed)
	}
}

// The generic node proxy does not reach the node's terminal routes.
func TestTerminalRoutesRefuseUnknownTopicsAndTheProxy(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("worker", &terminalNode{})
	h.call(http.MethodPost, "/api/topics/tpc_missing/terminals", nil, http.StatusNotFound, nil)
	for _, path := range []string{
		"/api/nodes/" + node.record.ID + "/terminals/trm_one",
		"/api/nodes/" + node.record.ID + "/topics/tpc_shell/terminals",
	} {
		h.call(http.MethodDelete, path, nil, http.StatusNotFound, nil)
		h.call(http.MethodGet, path, nil, http.StatusNotFound, nil)
	}
}
