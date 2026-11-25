package hublink

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Hello is what a hub says about itself to a caller on its own machine. It
// mirrors hubd/api.Hello.
type Hello struct {
	Product   string `json:"product"`
	Version   string `json:"version"`
	EnrollURL string `json:"enrollUrl"`
}

// HubProduct is what a hub calls itself. It mirrors hubd/api.Product, and is
// checked rather than assumed: something else answering on the hub's port is not
// a hub, and anything built on its answer would fail later and less clearly.
const HubProduct = "distributed-hubd"

// DefaultHubPort is the port of hubd/api.DefaultAddr, where a hub on this
// machine answers when nothing moved it. The node does not import the hub, so
// it is a mirror, held to the original by a test.
const DefaultHubPort = "29300"

// helloLimit is how much of a hello is read. The document is a few hundred
// bytes; anything answering with more is not a hub.
const helloLimit = 64 << 10

// AskHello asks one address whether it is a hub, and what it is.
//
// A hub answers this on loopback only, so base is a hub on this machine:
// `distributed-node enroll` looking for one, and the doctor asking which
// version the running hub is. The caller bounds the wait through ctx.
func AskHello(ctx context.Context, base string) (Hello, error) {
	address := strings.TrimSuffix(base, "/") + "/api/hub/hello"

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return Hello{}, fmt.Errorf("ask %s: %w", address, err)
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return Hello{}, fmt.Errorf("ask %s: %w", address, err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return Hello{}, fmt.Errorf("%s answered %s", address, response.Status)
	}

	var said Hello
	if err := json.NewDecoder(io.LimitReader(response.Body, helloLimit)).Decode(&said); err != nil {
		return Hello{}, fmt.Errorf("read the answer from %s: %w", address, err)
	}
	if said.Product != HubProduct {
		return Hello{}, fmt.Errorf("%s is not a hub: it calls itself %q", base, said.Product)
	}

	return said, nil
}
