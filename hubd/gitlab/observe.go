package gitlab

import (
	"fmt"
	"net/http"
	"sync"
	"time"
)

// WithRateLimitObserver returns an operation-scoped client that reports exhausted
// budgets, including successful last-budget responses. Subsequent requests on
// this client stop without another network request. The owner records the pause
// under its connection revision and creates a new client for a later operation.
func (c *Client) WithRateLimitObserver(observe func(*APIError)) *Client {
	// Caller opt-in: nil retains the ordinary client's request behavior.
	if observe == nil {
		return c
	}
	client := http.Client{}
	if c.HTTPClient != nil {
		client = *c.HTTPClient
	}
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = &rateLimitTransport{next: transport, observe: observe}
	clone := *c
	clone.HTTPClient = &client
	return &clone
}

type rateLimitTransport struct {
	next      http.RoundTripper
	observe   func(*APIError)
	mu        sync.Mutex
	exhausted *APIError
}

func (t *rateLimitTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.next.RoundTrip(request)
	if err != nil {
		return response, fmt.Errorf("send observed GitLab request: %w", err)
	}
	state := responseError(response.StatusCode, response.Header, time.Now())
	if state.RateLimited() {
		t.mu.Lock()
		t.exhausted = state
		t.mu.Unlock()
		t.observe(state)
	}
	return response, nil
}

func (c *Client) observedRateLimit() *APIError {
	if c.HTTPClient == nil {
		return nil
	}
	transport, ok := c.HTTPClient.Transport.(*rateLimitTransport)
	if !ok {
		return nil
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	return transport.exhausted
}
