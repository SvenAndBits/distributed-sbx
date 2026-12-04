package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

var errNodeAway = errors.New("that node is not connected to this hub")

type nodeResponseError struct {
	status int
	body   string
}

func (e nodeResponseError) Error() string {
	if e.body == "" {
		return fmt.Sprintf("node returned HTTP %d", e.status)
	}
	return fmt.Sprintf("node returned HTTP %d: %s", e.status, e.body)
}

func (a *API) sendJSON(
	ctx context.Context, node nodes.Connected, method, path string, body, into any,
) error {
	var encoded io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode the node command: %w", err)
		}
		// Bound serialized delivery, including hydrated fields, before transport.
		bounded := path == "/sandbox-probes" || path == "/topic-lifecycle" || path == "/topic-lifecycle-inventory"
		commandContext := path
		if command, ok := body.(protocol.LifecycleCommand); ok {
			commandContext = fmt.Sprintf("topic %s operation %s (%s)", command.TopicID, command.OperationID, path)
		}
		if bounded && len(data) > protocol.MaxSandboxCommandBytes {
			return fmt.Errorf("%w: node command %s exceeds %d bytes (%d bytes)", errSandboxConfiguration, commandContext, protocol.MaxSandboxCommandBytes, len(data))
		}
		encoded = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, node.BaseURL+path, encoded)
	if err != nil {
		return err //nolint:wrapcheck // Callers name the operation; preserve the raw error (IDL 0082).
	}
	request.Header.Set("Authorization", "Bearer "+node.Token)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	answer, err := nodes.HTTPClient(a.Client).Do(request)
	if err != nil {
		return err //nolint:wrapcheck // Callers name the operation; preserve the raw error (IDL 0082).
	}
	defer func() { _ = answer.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(answer.Body, upstreamMaxBytes))
	if err != nil {
		return fmt.Errorf("read node response: %w", err)
	}
	if answer.StatusCode >= http.StatusBadRequest {
		return nodeResponseError{status: answer.StatusCode, body: string(data)}
	}
	if into != nil {
		if err := json.Unmarshal(data, into); err != nil {
			return fmt.Errorf("decode node response: %w", err)
		}
	}
	return nil
}
