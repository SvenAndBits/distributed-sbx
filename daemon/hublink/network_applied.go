package hublink

import (
	"context"
	"log/slog"
	"slices"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// NetworkAppliedReporter retains the latest applied policy per topic until the
// Hub acknowledges it. A successful preparation is already durable on the
// node; the shared outbox makes the Hub's copy survive a tunnel interruption.
type NetworkAppliedReporter struct {
	*outbox[protocol.TopicNetworkApplied]
}

func NewNetworkAppliedReporter(
	ctx context.Context, control *Control, uplink *tunnel.Uplink, logger *slog.Logger,
) *NetworkAppliedReporter {
	return &NetworkAppliedReporter{newOutbox(
		ctx, uplink, logger, "an applied network report",
		func(report protocol.TopicNetworkApplied) string { return report.TopicID },
		control.ReportNetworkApplied,
	)}
}

// Report retains report as the latest for its topic, its rules cloned because
// the caller goes on composing its own copy.
func (r *NetworkAppliedReporter) Report(report protocol.TopicNetworkApplied) {
	report.Allow = slices.Clone(report.Allow)
	r.outbox.Report(report)
}
