package node

import (
	"context"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// ErrBrowserUnwired is a node without a hub to show a browser request on.
var ErrBrowserUnwired = errors.New("browser requests require an enrolled node")

// BrowserReporter hands one topic-attributed browser request to hubd and
// returns once hubd has durably accepted it.
type BrowserReporter func(context.Context, protocol.BrowserReport) error

// UseBrowser wires hubd's browser request intake before serving. Only an
// enrolled node has one.
func (n *Node) UseBrowser(report BrowserReporter) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.browserReport = report
}

// RequestBrowser forwards one guest browser request as the topic whose Vault
// bearer made it. The topic comes from the bearer alone; the guest never names
// it. A nil error is hubd's durable acceptance, not local queueing.
func (n *Node) RequestBrowser(ctx context.Context, bearer string, request protocol.BrowserRequest) error {
	if err := protocol.ValidateBrowserURL(request.URL); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := protocol.ValidateBrowserRequestID(request.ID); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	caller, err := n.captureVaultCaller(bearer)
	if err != nil {
		return err
	}
	n.mu.Lock()
	report := n.browserReport
	n.mu.Unlock()
	if report == nil { // An unenrolled node has no hub to show the request on.
		return ErrBrowserUnwired
	}
	if err := report(ctx, protocol.BrowserReport{TopicID: caller.topic, Request: request}); err != nil {
		return fmt.Errorf("report browser request to Hub: %w", err)
	}
	return nil
}
