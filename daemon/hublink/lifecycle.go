package hublink

import (
	"context"
	"log/slog"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// LifecycleReporter retains the latest lifecycle progress report per topic
// until the Hub acknowledges it. Progress is a durable-facts snapshot, not a
// log: a phase the Hub never saw because a newer one replaced it in the
// outbox was already history, the sequence numbers say so, and the terminal
// report is always the last one written for its operation, so nothing ever
// replaces it.
type LifecycleReporter struct {
	*outbox[protocol.LifecycleProgressReport]
}

// LifecycleIdleStopReporter retains the latest autonomous state report per
// topic until the Hub acknowledges it.
type LifecycleIdleStopReporter struct {
	*outbox[protocol.LifecycleIdleStopReport]
}

type SandboxStorageReporter struct {
	*outbox[protocol.SandboxStorageReport]
}

func NewSandboxStorageReporter(ctx context.Context, control *Control, uplink *tunnel.Uplink, logger *slog.Logger) *SandboxStorageReporter {
	return &SandboxStorageReporter{newOutbox(
		ctx, uplink, logger, "sandbox storage observation",
		func(report protocol.SandboxStorageReport) string { return report.TopicID },
		control.ReportSandboxStorage,
	)}
}

// NewLifecycleReporter starts a reporter over the current and future tunnel
// connections held by uplink.
func NewLifecycleReporter(
	ctx context.Context, control *Control, uplink *tunnel.Uplink, logger *slog.Logger,
) *LifecycleReporter {
	return &LifecycleReporter{newOutbox(
		ctx, uplink, logger, "a lifecycle report",
		func(report protocol.LifecycleProgressReport) string { return report.TopicID },
		control.ReportLifecycle,
	)}
}

// NewLifecycleIdleStopReporter starts the idle-stop reporter over the current
// and future tunnel connections held by uplink.
func NewLifecycleIdleStopReporter(
	ctx context.Context, control *Control, uplink *tunnel.Uplink, logger *slog.Logger,
) *LifecycleIdleStopReporter {
	return &LifecycleIdleStopReporter{newOutbox(
		ctx, uplink, logger, "a lifecycle idle-stop report",
		func(report protocol.LifecycleIdleStopReport) string { return report.TopicID },
		control.ReportLifecycleIdleStop,
	)}
}
