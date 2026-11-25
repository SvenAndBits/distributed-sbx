package api

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/coder/websocket"
)

// The warn line in relay names the node, so it may only fire when the node is
// the end that failed: an operator chasing a dropping terminal follows it to
// one side of the wire.
func TestOnlyTheNodeFailingIsBlamedOnTheNode(t *testing.T) {
	t.Parallel()

	blamed := func(err error) bool {
		status, _ := passOn(err)
		return blamesTheNode(err, status)
	}

	if !blamed(websocket.CloseError{Code: websocket.StatusInternalError, Reason: "stream failed"}) {
		t.Error("the node closing uncleanly was not blamed on the node")
	}
	if !blamed(errors.New("read: connection reset")) {
		t.Error("the node vanishing was not blamed on the node")
	}

	if blamed(websocket.CloseError{Code: websocket.StatusNormalClosure}) {
		t.Error("a normal closure was blamed on the node")
	}
	if blamed(fmt.Errorf("%w: %w", errDeliver, errors.New("write: broken pipe"))) {
		t.Error("a failed delivery to the browser was blamed on the node")
	}
	if blamed(context.Canceled) {
		t.Error("the relay's own cancellation was blamed on the node")
	}
}
