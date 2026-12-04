package hublink

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// ResponseError is a Hub refusal received over a working control connection.
// Callers that retain work across disconnects use the status to distinguish a
// permanent request rejection from a transport failure worth keeping.
type ResponseError struct {
	StatusCode int
	Status     string
	Problem    string
}

func (e *ResponseError) Error() string {
	if e.Problem != "" {
		return fmt.Sprintf("hub answered %s: %s", e.Status, e.Problem)
	}
	return "hub answered " + e.Status
}

const (
	controlTimeout   = 15 * time.Second
	controlBodyLimit = 1 << 20
)

// Control is the node's narrow, acknowledged API to its Hub. Each call uses
// the current tunnel connection published by Uplink; reconnection belongs to
// the link and calls are never retried here.
type Control struct {
	client *http.Client
	// transfer carries what has no fixed size or time — a streamed answer
	// of any length — bounded only by the caller's context.
	transfer *http.Client
	baseURL  string
}

// NewControl returns a control client carried over up.
func NewControl(up *tunnel.Uplink) *Control {
	transport := &http.Transport{DialContext: up.DialContext}

	return &Control{
		client:   &http.Client{Transport: transport, Timeout: controlTimeout},
		transfer: &http.Client{Transport: transport},
		baseURL:  "http://hub",
	}
}

// BrowserRequest submits one topic-attributed browser request and waits for
// the Hub to record it.
func (c *Control) BrowserRequest(ctx context.Context, report protocol.BrowserReport) error {
	return c.do(ctx, http.MethodPost, "/browser-requests", report, http.StatusNoContent, nil)
}

// ReportDenials submits a sandboxed topic's aggregated network denials.
func (c *Control) ReportDenials(ctx context.Context, denials protocol.TopicDenials) error {
	return c.do(ctx, http.MethodPost, "/topic-denials", denials, http.StatusNoContent, nil)
}

// ReportNotice submits one notice: a condition that failed no operation of
// its own, or the word that it cleared.
func (c *Control) ReportNotice(ctx context.Context, notice protocol.Notice) error {
	return c.do(ctx, http.MethodPost, "/notices", notice, http.StatusNoContent, nil)
}

// ReportLifecycle submits one lifecycle progress report — durable phase and
// status facts about the topic's active operation, never output bytes.
func (c *Control) ReportLifecycle(ctx context.Context, report protocol.LifecycleProgressReport) error {
	return c.do(ctx, http.MethodPost, "/topic-lifecycle-reports", report, http.StatusNoContent, nil)
}

// ReportLifecycleIdleStop submits autonomous evidence that an idle sweep
// successfully archived a topic's running VM.
func (c *Control) ReportLifecycleIdleStop(ctx context.Context, report protocol.LifecycleIdleStopReport) error {
	return c.do(ctx, http.MethodPost, "/topic-lifecycle-idle-stops", report, http.StatusNoContent, nil)
}

func (c *Control) ReportSandboxStorage(ctx context.Context, report protocol.SandboxStorageReport) error {
	return c.do(ctx, http.MethodPost, "/reports/sandbox-storage", report, http.StatusNoContent, nil)
}

// ReportProvenance submits the config provenance a successful sandbox build
// read its config under, for the hub to store on the topic — the durable half
// of SBX-18's `config changed` badge.
func (c *Control) ReportProvenance(ctx context.Context, provenance protocol.TopicProvenance) error {
	return c.do(ctx, http.MethodPost, "/topic-provenance", provenance, http.StatusNoContent, nil)
}

// ReportNetworkApplied submits the hub allow set a successful Sandbox build
// applied, for the hub's durable denied-destination classifications.
func (c *Control) ReportNetworkApplied(ctx context.Context, applied protocol.TopicNetworkApplied) error {
	return c.do(ctx, http.MethodPost, "/topic-network-applied", applied, http.StatusNoContent, nil)
}

func (c *Control) do(
	ctx context.Context, method, path string, body any, status int, answer any,
) error {
	var encoded []byte
	contentType := ""
	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode Hub control request: %w", err)
		}
		contentType = "application/json"
	}

	return c.send(ctx, c.client, method, path, contentType, bytes.NewReader(encoded), status, answer)
}

// send is one acknowledged request over the tunnel. The body is whatever the
// caller hands it — a marshalled fact, or the raw bytes of a page.
func (c *Control) send(
	ctx context.Context, client *http.Client, method, path, contentType string,
	body io.Reader, status int, answer any,
) error {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return fmt.Errorf("make Hub control request: %w", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	response, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s through Hub tunnel: %w", method, path, err)
	}
	defer response.Body.Close() //nolint:errcheck // the body is consumed below

	limit := controlBodyLimit
	limited := io.LimitReader(response.Body, int64(limit)+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return fmt.Errorf("read Hub control response: %w", err)
	}
	if len(raw) > limit {
		return fmt.Errorf("hub control response exceeded %d bytes", limit)
	}
	if response.StatusCode != status {
		return hubRefusal(response, raw)
	}
	if answer != nil {
		if err := json.Unmarshal(raw, answer); err != nil {
			return fmt.Errorf("decode Hub control response: %w", err)
		}
	}

	return nil
}

// hubRefusal is the hub's own sentence about a request it would not take.
func hubRefusal(response *http.Response, raw []byte) error {
	answer := &ResponseError{StatusCode: response.StatusCode, Status: response.Status}
	var problem struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &problem) == nil {
		answer.Problem = problem.Error
	}

	return answer
}
