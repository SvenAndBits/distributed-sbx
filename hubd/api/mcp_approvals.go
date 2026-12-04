package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
)

const (
	mcpApprovalLifetime     = 5 * time.Minute
	maxMCPApprovalsPerTopic = 16
)

var (
	errMCPApprovalExpired = errors.New("MCP approval expired after 5 minutes")
	errMCPApprovalDenied  = errors.New("MCP call denied by the operator")
)

type mcpApprovalTarget struct {
	TopicID string `json:"topicId,omitempty"`
	NodeID  string `json:"nodeId,omitempty"`
}

type mcpApproval struct {
	ID        string             `json:"id"`
	TopicID   string             `json:"topicId"`
	TopicName string             `json:"topicName,omitempty"`
	Tool      string             `json:"tool"`
	Arguments json.RawMessage    `json:"arguments"`
	Target    *mcpApprovalTarget `json:"target,omitempty"`
	ExpiresAt time.Time          `json:"expiresAt"`
}

type mcpApprovalWait struct {
	approval mcpApproval
	done     <-chan struct{}
	decision chan error
}

func (w *mcpApprovalWait) active() bool {
	select {
	case <-w.done:
		return false
	default:
		return true
	}
}

func (a *API) awaitMCPApproval(ctx context.Context, approval mcpApproval) error {
	// Caller validation: a cancelled call cannot create a pending approval.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("start MCP approval: %w", err)
	}
	if approval.ID == "" {
		approval.ID = rand.Text()
	}
	topic, found, err := a.Store.FindTopic(ctx, approval.TopicID)
	if err != nil {
		return fmt.Errorf("read MCP approval caller: %w", err)
	}
	if !found {
		return errors.New("MCP calling topic not found")
	}
	approval.TopicName = topic.Name
	approval.ExpiresAt = a.now().Add(mcpApprovalLifetime)
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	wait := &mcpApprovalWait{approval: approval, done: waitCtx.Done(), decision: make(chan error, 1)}
	a.mcpMu.Lock()
	count := 0
	for _, pending := range a.mcpPending {
		if pending.approval.TopicID == approval.TopicID && pending.active() && a.now().Before(pending.approval.ExpiresAt) {
			count++
		}
	}
	// Caller validation: one topic cannot fill the operator's pending queue.
	if count >= maxMCPApprovalsPerTopic {
		a.mcpMu.Unlock()
		return fmt.Errorf("MCP pending approval limit is %d per topic", maxMCPApprovalsPerTopic)
	}
	// Caller validation: an ID must identify exactly one held call.
	if _, exists := a.mcpPending[approval.ID]; exists {
		a.mcpMu.Unlock()
		return errors.New("MCP approval ID already pending")
	}
	if a.mcpPending == nil {
		a.mcpPending = make(map[string]*mcpApprovalWait)
	}
	a.mcpPending[approval.ID] = wait
	a.mcpMu.Unlock()
	defer func() {
		a.mcpMu.Lock()
		// Caller validation: cleanup cannot remove a newer call reusing an ID.
		if a.mcpPending[approval.ID] == wait {
			delete(a.mcpPending, approval.ID)
		}
		a.mcpMu.Unlock()
	}()
	var ticks <-chan time.Time
	var stop func()
	if a.mcpApprovalTimer != nil {
		ticks, stop = a.mcpApprovalTimer(mcpApprovalLifetime)
	} else {
		timer := time.NewTimer(mcpApprovalLifetime)
		ticks, stop = timer.C, func() { timer.Stop() }
	}
	defer stop()
	select {
	case <-ctx.Done():
		cancel()
		return fmt.Errorf("wait for MCP approval: %w", ctx.Err())
	case <-ticks:
		cancel()
		return errMCPApprovalExpired
	case result := <-wait.decision:
		// Caller validation: cancellation wins even if an approval arrived concurrently.
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("complete MCP approval: %w", err)
		}
		return result
	}
}

func (a *API) listMCPApprovals(w http.ResponseWriter, r *http.Request) {
	approvals := []mcpApproval{}
	a.mcpMu.Lock()
	for _, wait := range a.mcpPending {
		if wait.active() && a.now().Before(wait.approval.ExpiresAt) {
			approvals = append(approvals, wait.approval)
		}
	}
	a.mcpMu.Unlock()
	sort.Slice(approvals, func(i, j int) bool {
		if approvals[i].ExpiresAt.Equal(approvals[j].ExpiresAt) {
			return approvals[i].ID < approvals[j].ID
		}
		return approvals[i].ExpiresAt.Before(approvals[j].ExpiresAt)
	})
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, struct {
		Approvals []mcpApproval `json:"approvals"`
	}{approvals})
}

func (a *API) decideMCPApproval(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		Decision string `json:"decision"`
	}
	if !readMCP(w, r, &asked) {
		return
	}
	// Caller validation: only the operator's three supported decisions are accepted.
	if asked.Decision != "once" && asked.Decision != "always" && asked.Decision != "deny" {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "MCP decision must be once, always or deny"})
		return
	}
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	id := r.PathValue("id")
	wait := a.mcpPending[id]
	// Caller validation: expired, cancelled and already-decided calls cannot run.
	if wait == nil || !wait.active() || !a.now().Before(wait.approval.ExpiresAt) {
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "MCP approval is no longer pending"})
		return
	}
	if asked.Decision == "always" {
		// Persist before releasing the held call. Cancellation of either request
		// cancels a busy SQLite write rather than reviving an abandoned call.
		ctx, cancel := context.WithCancel(r.Context())
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			select {
			case <-wait.done:
				cancel()
			case <-ctx.Done():
			}
		}()
		level, err := a.mcpTopicLevelOverride(ctx, wait.approval.Tool, "allow")
		if err == nil {
			err = a.Store.SetMCPTopicOverride(ctx, wait.approval.TopicID, wait.approval.Tool, level)
		}
		cancel()
		<-watched
		if err != nil {
			a.mcpSettingsFailure(w, err)
			return
		}
	}
	// Caller validation: persistence may have overlapped cancellation or expiry.
	if !wait.active() || !a.now().Before(wait.approval.ExpiresAt) {
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "MCP approval is no longer pending"})
		return
	}
	delete(a.mcpPending, id)
	var result error
	if asked.Decision == "deny" {
		result = errMCPApprovalDenied
	}
	wait.decision <- result
	w.WriteHeader(http.StatusNoContent)
}
