package hublink

import (
	"context"
	"log/slog"
	"slices"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// DenialReporter retains the latest complete denial report per topic until the
// Hub acknowledges it — the shared outbox, on the denials route.
type DenialReporter struct {
	*outbox[protocol.TopicDenials]
}

// NewDenialReporter starts a reporter over the current and future tunnel
// connections held by uplink.
func NewDenialReporter(
	ctx context.Context, control *Control, uplink *tunnel.Uplink, logger *slog.Logger,
) *DenialReporter {
	return &DenialReporter{newOutbox(
		ctx, uplink, logger, "a denial report",
		func(report protocol.TopicDenials) string { return report.TopicID },
		control.ReportDenials,
	)}
}

// Report retains report as the latest complete picture for its topic. The
// slices are cloned because the caller goes on mutating its running totals.
func (r *DenialReporter) Report(report protocol.TopicDenials) {
	report.Hosts = slices.Clone(report.Hosts)
	if report.Saturation != nil {
		saturation := *report.Saturation
		report.Saturation = &saturation
	}
	r.outbox.Report(report)
}
