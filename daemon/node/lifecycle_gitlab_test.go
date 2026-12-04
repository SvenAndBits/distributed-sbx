package node_test

import (
	"errors"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestGitLabLifecycleMaintenanceAcceptsHubCommandWithoutSource(t *testing.T) {
	// dispatch.go sends source and effective config only for prepare, restart
	// and recreate. Maintenance uses storage or relay authority pinned earlier.
	for _, kind := range []protocol.OperationKind{
		protocol.OperationSuspend, protocol.OperationActivate,
		protocol.OperationDeleteDockerData, protocol.OperationForceStop,
		protocol.OperationRearmRelay,
	} {
		t.Run(string(kind), func(t *testing.T) {
			n, custody, sink, dir := boundNode(t)
			project := protocol.ProjectDescriptor{Provider: "gitlab", Instance: "https://gitlab.example/apps/gitlab", Namespace: "group/sub/api"}
			id := int64(17)
			project.UpstreamID = &id
			command := protocol.LifecycleCommand{
				Project: project, TopicID: "gitlab-maintenance", OperationID: "maintenance-op",
				Kind: kind, Revision: 2, Generation: 1,
				Repo: project.Namespace, Dir: dir,
			}
			if kind == protocol.OperationRearmRelay {
				if err := custody.Accept(command.TopicID, node.Acceptance{OperationID: "previous-boot", Kind: string(protocol.OperationPrepare), Generation: 1, Revision: 1}); err != nil {
					t.Fatal(err)
				}
				if err := custody.Complete(command.TopicID, node.LastApplied{OperationID: "previous-boot", Generation: 1, Revision: 1, Outcome: "succeeded"}); err != nil {
					t.Fatal(err)
				}
				command.Relay = &protocol.RelayAuthority{Authority: "relay.example", Scheme: "https"}
				command.RelayLeases = []protocol.RelayLeaseBoot{{Key: "app", Port: 3000, Subdomain: "app"}}
			} else {
				hub, ready := hubWithSandboxTopic(t, command.TopicID)
				storage, err := hub.SandboxStorageCommand(t.Context(), command.TopicID, ready.Op.ID)
				if err != nil || storage == nil {
					t.Fatalf("hub storage command = %+v, %v", storage, err)
				}
				command.SandboxStorage = storage
				n.UseSandbox(&managedDisks{recordingSandbox: newRecordingSandbox(), working: true, volumes: true, live: true, command: *storage}, catalog(t), tokenFor("unused"), registryFor("unused"))
			}
			if command.Source != nil || command.EffectiveSandboxConfig != nil {
				t.Fatal("maintenance command unexpectedly requires repository input")
			}
			if err := n.AcceptLifecycleCommand(command); err != nil {
				t.Fatalf("accept hub maintenance command without source: %v", err)
			}
			report := awaitTerminalLifecycleReport(t, sink)
			if kind == protocol.OperationRearmRelay {
				// No running boot was seeded: acceptance must reach the actual
				// relay-state check, not reject missing repository metadata.
				if report.Status != protocol.OperationFailed || report.RelayProxy == nil || report.RelayProxy.Error != "relay_proxy_unavailable: sandbox is not ready" {
					t.Fatalf("relay maintenance did not reach pinned-state check: %+v", report)
				}
			} else if report.Status != protocol.OperationSucceeded {
				t.Fatalf("GitLab maintenance failed: %+v", report)
			}
			record, held, err := custody.Read(command.TopicID)
			if err != nil || !held || record.LastApplied == nil || record.LastApplied.OperationID != command.OperationID {
				t.Fatalf("maintenance custody not settled: %+v, %v, %v", record, held, err)
			}
		})
	}
}

func TestGitLabLifecycleRepositoryAccessStillRequiresSource(t *testing.T) {
	for _, kind := range []protocol.OperationKind{protocol.OperationPrepare, protocol.OperationRestart, protocol.OperationRecreate} {
		n, _, _, dir := boundNode(t)
		err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
			Project: protocol.ProjectDescriptor{Provider: "gitlab", Instance: "https://gitlab.example", Namespace: "group/api"},
			TopicID: "gitlab-boot", OperationID: "boot-op", Kind: kind,
			Generation: 1, Revision: 1, Dir: dir,
		})
		if !errors.Is(err, node.ErrInvalid) {
			t.Fatalf("%s accepted missing repository source: %v", kind, err)
		}
	}
}

func TestLifecycleRejectsMissingRequiredOrMalformedProject(t *testing.T) {
	n, _, _, dir := boundNode(t)
	for _, tc := range []struct {
		name    string
		command protocol.LifecycleCommand
	}{
		{"repository missing descriptor", protocol.LifecycleCommand{Kind: protocol.OperationSuspend, Repo: "group/api"}},
		{"sandbox boot missing descriptor", protocol.LifecycleCommand{Kind: protocol.OperationPrepare}},
		{"partial supplied descriptor", protocol.LifecycleCommand{Kind: protocol.OperationSuspend, Project: protocol.ProjectDescriptor{Namespace: "group/api"}}},
		{"source without descriptor", protocol.LifecycleCommand{Kind: protocol.OperationSuspend, Source: &protocol.RepositorySource{HTTPSCloneURL: "https://github.com/group/api.git"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := tc.command
			command.TopicID, command.OperationID, command.Dir = "invalid-topic", "invalid-operation", dir
			command.Generation, command.Revision = 1, 1
			if err := n.AcceptLifecycleCommand(command); !errors.Is(err, node.ErrInvalid) {
				t.Fatalf("invalid repository authority was accepted: %v", err)
			}
		})
	}
}
