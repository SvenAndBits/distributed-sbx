package hublink

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

func (c *Control) ReportDockerCache(ctx context.Context, report protocol.DockerCacheReport) error {
	return c.do(ctx, http.MethodPost, "/project-docker-cache-reports", report, http.StatusNoContent, nil)
}

type DockerCacheReporter struct {
	*outbox[protocol.DockerCacheReport]
}

func NewDockerCacheReporter(ctx context.Context, control *Control, uplink *tunnel.Uplink, logger *slog.Logger) *DockerCacheReporter {
	return &DockerCacheReporter{newOutbox(ctx, uplink, logger, "Docker cache report", func(r protocol.DockerCacheReport) string { return strconv.FormatInt(r.Project, 10) }, control.ReportDockerCache)}
}
