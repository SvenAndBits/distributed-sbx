package sshproof

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestLifecycleDiagnosticsExposeHubLocalFailureWithoutCommandContents(t *testing.T) {
	t.Parallel()
	for _, pinned := range []bool{false, true} {
		t.Run(fmt.Sprintf("pinned-%t", pinned), func(t *testing.T) {
			db := storetest.Open(t)
			hub := &Hub{Store: db}
			project, err := db.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://github.com", Namespace: "acme/api"})
			if err != nil {
				t.Fatal(err)
			}
			state, err := db.CreateTopicLifecycle(t.Context(), store.Topic{ID: "topic", NodeID: "node", ProjectID: project.ProjectID, Name: "diagnostic topic", Dir: "/work/api"}, "prepare-topic", store.ExecutionProfile{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.CreateTopicLifecycle(t.Context(), store.Topic{ID: "other-topic", NodeID: "other-node", ProjectID: project.ProjectID, Name: "unrelated topic", Dir: "/work/other"}, "other-operation", store.ExecutionProfile{}); err != nil {
				t.Fatal(err)
			}
			const commandSecret = "COMMAND_CONTENT_MUST_NOT_APPEAR"
			if pinned {
				if _, err := db.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{TopicID: state.TopicID, OperationID: state.Op.ID, Kind: protocol.OperationPrepare, Generation: state.Generation, Repo: "acme/api", Dir: "/work/api", EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: []byte("env:\n  vars:\n    SECRET: " + commandSecret + "\n")}}, nil); err != nil {
					t.Fatal(err)
				}
			}
			// The delivery fixture must really contain both pending operations;
			// the diagnostic must report only the target topic's metadata.
			pending, err := db.PendingLifecycleDeliveries(t.Context())
			if err != nil || len(pending) != 2 {
				t.Fatalf("pending fixture: %+v %v", pending, err)
			}
			before := hub.lifecycleDiagnostics(t.Context(), state.TopicID, state.Op.ID, nil)
			for _, want := range []string{"state=preparing", "status=accepted", fmt.Sprintf("command_pinned=%t", pinned), "pending_deliveries=1", `pending delivery: operation="prepare-topic" kind=prepare generation=1 node="node"`} {
				if !strings.Contains(before, want) {
					t.Errorf("pending diagnostic omitted %q:\n%s", want, before)
				}
			}
			const token = "fixture-token-must-be-redacted"
			if _, err := db.AbandonLifecycleOperation(t.Context(), state.TopicID, state.Op.ID, lifecycle.Failure{Category: lifecycle.FailureConfiguration, Code: "repository_source_unavailable", Message: "provider metadata denied for " + token, Phase: "repository metadata"}); err != nil {
				t.Fatal(err)
			}
			// Failure collection must work after the proof's operation context has
			// expired, using the helper's separate finite diagnostic budget.
			expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
			defer cancel()
			if expired.Err() != context.DeadlineExceeded {
				t.Fatal("fixture operation context must have expired")
			}
			after := hub.lifecycleDiagnostics(expired, state.TopicID, state.Op.ID, []string{token})
			for _, want := range []string{"state=failed generation=1 resource_generation=1", `operation="prepare-topic" kind=prepare status=failed phase="" generation=1`, `code="repository_source_unavailable"`, `message="provider metadata denied for [redacted]"`, `phase="repository metadata"`, fmt.Sprintf("command_pinned=%t", pinned), "pending_deliveries=0"} {
				if !strings.Contains(after, want) {
					t.Errorf("failed diagnostic omitted %q:\n%s", want, after)
				}
			}
			for _, forbidden := range []string{commandSecret, "SECRET", "other-topic", "other-node", "other-operation", token} {
				if strings.Contains(before+after, forbidden) {
					t.Errorf("diagnostic disclosed %q", forbidden)
				}
			}
			if strings.Contains(after, "read failed") {
				t.Fatalf("expired operation context prevented durable diagnostics:\n%s", after)
			}
		})
	}
}

func TestLifecycleDiagnosticsReportStoreReadFailures(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	text := (&Hub{Store: db}).lifecycleDiagnostics(t.Context(), "topic", "operation", nil)
	for _, want := range []string{"lifecycle read failed:", "pinned-command read failed:", "pending-delivery read failed:"} {
		if !strings.Contains(text, want) {
			t.Errorf("diagnostic hid %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "command_pinned=false") || strings.Contains(text, "pending_deliveries=0") {
		t.Fatalf("read failure was reported as absent work:\n%s", text)
	}
}
