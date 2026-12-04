package hublink

import (
	"context"
	"log/slog"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// NoticeReporter retains the latest report per notice — its scope and key —
// until the Hub acknowledges it. A condition that recurs while the tunnel is
// down is one pending report, and a clear that follows a report replaces it,
// so what reaches the Hub is the last word on each condition.
type NoticeReporter struct {
	*outbox[protocol.Notice]
	// connection is protected by the outbox mutex. Only Ready installs it.
	connection context.Context
}

func NewNoticeReporter(
	ctx context.Context, control *Control, uplink *tunnel.Uplink, logger *slog.Logger,
) *NoticeReporter {
	r := &NoticeReporter{}
	r.outbox = newPreparedOutbox(
		ctx, uplink, logger, "a notice",
		func(notice protocol.Notice) string {
			return notice.TopicID + "\x00" + notice.Key
		},
		control.ReportNotice,
		func(o *outbox[protocol.Notice], pending pendingOutbox[protocol.Notice]) (context.Context, bool) {
			o.mu.Lock()
			defer o.mu.Unlock()
			current, held := o.pending[o.key(pending.report)]
			// A stale snapshot must not start delivery after Ready replaced it.
			// Before readiness or after disconnect, keep work queued instead of
			// accidentally sending an old-context observation on a new tunnel.
			if !held || current.version != pending.version || r.connection == nil || r.connection.Err() != nil {
				return nil, false
			}
			return r.connection, true
		},
	)
	return r
}

// Ready installs the new tunnel's publication context and replays its active
// conditions. Fresh versions fence acknowledgments still returning from a prior
// connection, even when the condition payload is identical. Call once from the
// link's readiness callback. No notice can be sent on this connection before it.
func (r *NoticeReporter) Ready(connection context.Context, active []protocol.Notice) {
	r.mu.Lock()
	r.connection = connection
	for _, notice := range active {
		r.next++
		r.pending[r.key(notice)] = pendingOutbox[protocol.Notice]{version: r.next, report: notice}
	}
	r.mu.Unlock()
	r.signal()
}

// Report retains notice as the latest for its scope and key.
func (r *NoticeReporter) Report(notice protocol.Notice) {
	r.mu.Lock()
	key := r.key(notice)
	// Repeated reports within one publication context do not queue a duplicate
	// behind the same in-flight event. Ready assigns fresh versions for replay.
	if previous, ok := r.pending[key]; ok && previous.report == notice {
		r.mu.Unlock()
		return
	}
	r.next++
	r.pending[key] = pendingOutbox[protocol.Notice]{version: r.next, report: notice}
	r.mu.Unlock()
	r.signal()
}
