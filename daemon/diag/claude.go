package diag

import (
	"context"
	"sync"
	"time"
)

// ClaudeAccess contains facts about a read, never credentials or write claims.
type ClaudeAccess struct {
	Context    string `json:"context"`
	Profile    string `json:"profile,omitempty"`
	Outcome    string `json:"outcome"`
	ReadAccess bool   `json:"readAccess"`
}

// ClaudeObservation bounds responses, not native calls (IDL 0041). At most one
// read remains outstanding. A completed older read is discarded before starting
// the next observation; it cannot masquerade as a new measurement.
type ClaudeObservation struct {
	mu      sync.Mutex
	pending chan ClaudeAccess
}

const ClaudeObservationTimeout = time.Second

func (o *ClaudeObservation) Observe(ctx context.Context, profile string, read func() ClaudeAccess) ClaudeAccess {
	o.mu.Lock()
	defer o.mu.Unlock()
	unknown := ClaudeAccess{Context: "daemon", Profile: profile, Outcome: "unknown"}
	if o.pending != nil {
		select {
		case <-o.pending:
			o.pending = nil
		default:
			return unknown
		}
	}
	o.pending = make(chan ClaudeAccess, 1)
	result := o.pending
	go func() { result <- read() }()
	ctx, cancel := context.WithTimeout(ctx, ClaudeObservationTimeout)
	defer cancel()
	select {
	case r := <-result:
		o.pending = nil
		r.Context = "daemon"
		return r
	case <-ctx.Done():
		return unknown
	}
}
