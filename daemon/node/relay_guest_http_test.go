package node_test

import (
	"net/http"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/daemon/node"
)

func TestRelayGuestHTTPFollowsRestartedRun(t *testing.T) {
	node.RelayGuestHTTPRegression(t, func(n *node.Node) http.Handler { return (&httpapi.Server{Node: n, Token: "relay-test"}).Handler() })
}
