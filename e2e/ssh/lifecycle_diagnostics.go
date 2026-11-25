package sshproof

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// A failed proof gets a fresh, finite read budget even after its operation
// context expired. Diagnostics must not extend cleanup indefinitely.
const lifecycleDiagnosticTimeout = 5 * time.Second

// lifecycleDiagnostics prints durable authority, not command contents or SSH
// material. A hub-local failure need not have produced any node progress report.
func (h *Hub) lifecycleDiagnostics(parent context.Context, topicID, operationID string, redactions []string) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), lifecycleDiagnosticTimeout)
	defer cancel()
	var text strings.Builder
	fmt.Fprintf(&text, "--- hub lifecycle ---\ntopic=%q requested_operation=%q\n", topicID, operationID)
	state, found, err := h.Store.Lifecycle(ctx, topicID)
	switch {
	case err != nil:
		fmt.Fprintf(&text, "lifecycle read failed: %v\n", err)
	case !found:
		text.WriteString("lifecycle absent\n")
	default:
		fmt.Fprintf(&text, "state=%s generation=%d resource_generation=%d revision=%d\n", state.State, state.Generation, state.ResourceGeneration, state.Revision)
		// An operation-free reconciliation failure is independent of the retained
		// operation's failure; include both when the store records them.
		if failure := state.Failure; failure != nil {
			fmt.Fprintf(&text, "lifecycle failure: category=%q code=%q message=%q phase=%q generation=%d\n", failure.Category, failure.Code, failure.Message, failure.Phase, failure.Generation)
		}
		if operation := state.Op; operation != nil {
			fmt.Fprintf(&text, "operation=%q kind=%s status=%s phase=%q generation=%d\n", operation.ID, operation.Kind, operation.Status, operation.Phase, operation.Generation)
			if failure := operation.Failure; failure != nil {
				fmt.Fprintf(&text, "operation failure: category=%q code=%q message=%q phase=%q generation=%d\n", failure.Category, failure.Code, failure.Message, failure.Phase, failure.Generation)
			}
		} else {
			text.WriteString("operation absent\n")
		}
	}
	command, err := h.Store.LifecycleCommand(ctx, topicID, operationID)
	if err != nil {
		fmt.Fprintf(&text, "pinned-command read failed: %v\n", err)
	} else {
		fmt.Fprintf(&text, "command_pinned=%t\n", command != nil)
	}
	pending, err := h.Store.PendingLifecycleDeliveries(ctx)
	if err != nil {
		fmt.Fprintf(&text, "pending-delivery read failed: %v\n", err)
	} else {
		count := 0
		for _, delivery := range pending {
			// Fixture privacy: other topics' operations are not this failure's evidence.
			if delivery.TopicID == topicID {
				count++
				fmt.Fprintf(&text, "pending delivery: operation=%q kind=%s generation=%d node=%q\n", delivery.OperationID, delivery.Kind, delivery.Generation, delivery.NodeID)
			}
		}
		fmt.Fprintf(&text, "pending_deliveries=%d\n", count)
	}
	result := text.String()
	for _, secret := range redactions {
		result = strings.ReplaceAll(result, secret, "[redacted]")
	}
	return result
}
