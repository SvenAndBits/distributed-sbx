package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestDispatcherRequiresSandboxProjectIDAfterSourceRefresh(t *testing.T) {
	for _, tc := range []struct {
		name        string
		credentials bool
		kind        lifecycle.Kind
		pinned      bool
	}{
		{"sandbox prepare resolves ID", true, lifecycle.KindPrepare, false},
		{"sandbox restart resolves ID", true, lifecycle.KindRestart, false},
		{"sandbox recreate resolves ID", true, lifecycle.KindRecreate, false},
		{"sandbox prepare without credentials", false, lifecycle.KindPrepare, false},
		{"sandbox restart without credentials", false, lifecycle.KindRestart, false},
		{"sandbox recreate without credentials", false, lifecycle.KindRecreate, false},
		{"sandbox stop without credentials", false, lifecycle.KindForceStop, false},
		{"pinned sandbox prepare without ID", false, lifecycle.KindPrepare, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var lookups, files atomic.Int32
			commands := make(chan protocol.LifecycleCommand, 1)
			a, _, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lookups.Add(1)
				if !tc.credentials || r.Method != http.MethodGet || r.URL.Path != "/repos/acme/api" || r.Header.Get("Authorization") != "Bearer metadata-token" {
					t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusForbidden)
					return
				}
				sourceResponse(t, w, "acme/api", 71)
			}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/topics/topic/sandbox-file":
					files.Add(1)
					if !tc.credentials || r.URL.Query().Get("upstreamId") != "71" {
						t.Errorf("configuration read without verified project ID: %s", r.URL.RawQuery)
					}
					if err := json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("network: {}\n")}); err != nil {
						t.Error(err)
					}
				case r.Method == http.MethodPost && r.URL.Path == "/topic-lifecycle":
					var command protocol.LifecycleCommand
					if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					commands <- command
					w.WriteHeader(http.StatusAccepted)
					if err := json.NewEncoder(w).Encode(protocol.LifecycleCommandAccepted{TopicID: command.TopicID, OperationID: command.OperationID}); err != nil {
						t.Error(err)
					}
				default:
					t.Errorf("unexpected node request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			project := sourceProjectFixture(t, a, "acme/api")
			if project.UpstreamID != nil {
				t.Fatal("fixture requires a carried-over project without an upstream ID")
			}
			if tc.credentials {
				saveSourceCredential(t, a, "metadata-token")
			}
			state, err := a.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "topic", NodeID: node.Record.ID, ProjectID: project.ProjectID, Dir: "/work/api"}, "prepare", store.ExecutionProfile{})
			if err != nil {
				t.Fatal(err)
			}
			source := protocol.RepositorySource{SSHCloneURL: "git@enterprise.example:acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}
			if tc.kind != lifecycle.KindPrepare {
				state, err = a.Store.ApplyLifecycleProgress(t.Context(), "topic", lifecycle.Progress{OperationID: state.Op.ID, Generation: state.Generation, Daemon: node.InstanceID, Seq: 1, Status: lifecycle.StatusSucceeded}, node.InstanceID)
				if err != nil {
					t.Fatal(err)
				}
				state, err = a.Store.IntendLifecycle(t.Context(), "topic", tc.kind, "next", state.Revision)
				if err != nil {
					t.Fatal(err)
				}
			}
			var pinned protocol.LifecycleCommand
			if tc.pinned {
				// Replay retains the complete command accepted before the ID
				// requirement; node-side validation owns its eventual refusal.
				pinned, err = a.Store.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{Project: project.Descriptor, Source: &source, TopicID: "topic", OperationID: state.Op.ID, Generation: state.Generation, Kind: protocol.OperationPrepare, Dir: "/work/api", Repo: project.Namespace}, nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			pending, err := a.Store.PendingLifecycleDeliveries(t.Context())
			if err != nil || len(pending) != 1 || pending[0].Kind != tc.kind {
				t.Fatalf("expected one durable pending operation: %+v %v", pending, err)
			}
			outcome := a.deliverOneLifecycle(t.Context(), pending[0])
			rejected := !tc.credentials && tc.kind != lifecycle.KindForceStop && !tc.pinned
			if rejected {
				if outcome != lifecycleDeliveryConfigFailure {
					t.Fatalf("preparation without project ID was not rejected: %v", outcome)
				}
				failed, found, err := a.Store.Lifecycle(t.Context(), "topic")
				wantState := lifecycle.StateFailed
				if tc.kind == lifecycle.KindRestart {
					wantState = lifecycle.StateReady
				}
				if err != nil || !found || failed.State != wantState || failed.Op == nil || failed.Op.Status != lifecycle.StatusFailed || failed.Op.Failure == nil || failed.Op.Failure.Code != "repository_source_unavailable" {
					t.Fatalf("missing-ID operation was not abandoned as source failure: %+v %v", failed, err)
				}
				for _, text := range []string{"acme/api", "upstream project ID", "linked-account", "project-credential", "retry"} {
					if !strings.Contains(failed.Op.Failure.Message, text) {
						t.Errorf("failure message missing %q: %s", text, failed.Op.Failure.Message)
					}
				}
				if len(commands) != 0 || files.Load() != 0 {
					t.Fatal("rejected operation reached node configuration or dispatch")
				}
				if command, err := a.Store.LifecycleCommand(t.Context(), "topic", state.Op.ID); err != nil || command != nil {
					t.Fatalf("rejected operation pinned a command: %+v %v", command, err)
				}
			} else {
				if outcome != lifecycleDeliveryAccepted || len(commands) != 1 {
					t.Fatalf("operation did not dispatch: outcome %v, commands %d", outcome, len(commands))
				}
				command := <-commands
				if command.TopicID != "topic" || command.OperationID != state.Op.ID || command.Kind != protocol.OperationKind(tc.kind) || command.Project.Namespace != project.Namespace {
					t.Fatalf("dispatch changed operation authority: %+v", command)
				}
				if tc.credentials {
					if command.Project.UpstreamID == nil || *command.Project.UpstreamID != 71 || command.Source == nil || *command.Source != source || command.EffectiveSandboxConfig == nil || files.Load() != 1 {
						t.Fatalf("resolved identity or sandbox preparation lost: %+v, file reads %d", command, files.Load())
					}
				} else if command.Project.UpstreamID != nil {
					t.Fatalf("credential-free dispatch invented project ID: %+v", command.Project)
				}
				if !tc.credentials && !tc.pinned && (command.Source != nil || command.EffectiveSandboxConfig != nil || files.Load() != 0) {
					t.Fatalf("Stop operation acquired sandbox preparation inputs: %+v", command)
				}
				if tc.pinned && !reflect.DeepEqual(command, pinned) {
					t.Fatalf("pinned replay changed: got %+v, want %+v", command, pinned)
				}
			}
			stored, err := a.Store.Project(t.Context(), project.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			var wantLookups int32
			if tc.credentials {
				wantLookups = 1
				if stored.UpstreamID == nil || *stored.UpstreamID != 71 {
					t.Fatalf("provider ID was not recorded: %+v", stored)
				}
			} else if stored.UpstreamID != nil {
				t.Fatal("credential-free operation changed retained project identity")
			}
			if lookups.Load() != wantLookups {
				t.Fatalf("provider lookups: %d, want %d", lookups.Load(), wantLookups)
			}
			remaining, err := a.Store.PendingLifecycleDeliveries(t.Context())
			if err != nil || len(remaining) != 0 {
				t.Fatalf("settled operation remains pending: %+v %v", remaining, err)
			}
		})
	}
}
