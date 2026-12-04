package api

import (
	"context"
	"net/http"
	"net/url"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
)

func (a *API) sendCheckoutReadRelease(ctx context.Context, node nodes.Connected, operation string) {
	callCtx, cancel := context.WithTimeout(ctx, nodeTimeout)
	defer cancel()
	if err := a.sendJSON(callCtx, node, http.MethodDelete, "/checkout-reads/"+url.PathEscape(operation), nil, nil); err != nil {
		a.log().Warn("could not release checkout configuration read", "operation", operation, "error", err)
		return // Transport uncertainty retains the durable release obligation.
	}
	if err := a.Store.ReleaseCheckoutRead(context.WithoutCancel(ctx), operation); err != nil {
		a.log().Warn("could not settle checkout configuration read", "operation", operation, "error", err)
	}
}

func (a *API) releaseAbandonedCheckoutReads(ctx context.Context, halt <-chan struct{}) {
	pending, err := a.Store.PendingCheckoutReadReleases(ctx)
	if err != nil {
		a.log().Warn("could not read checkout release queue", "error", err)
		return
	}
	for _, release := range pending {
		select {
		case <-ctx.Done():
			return
		case <-halt:
			return
		default:
		}
		if node, connected := a.Nodes.Get(release.NodeID); connected {
			a.sendCheckoutReadRelease(ctx, node, release.OperationID)
		}
	}
}
