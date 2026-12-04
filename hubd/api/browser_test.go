package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// postBrowser posts one browser report over the node's tunnel and returns the status.
func postBrowser(t *testing.T, server *httptest.Server, report protocol.BrowserReport) int {
	t.Helper()
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal browser report: %v", err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/browser-requests", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("build browser report request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("post browser report: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	return response.StatusCode
}

func TestBrowserRequestsAreRecordedForATopic(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("browser", &machine{}).record.ID
	h.namedTopicOn(node, "topic", "browser", store.NameUser, at(0))
	server := h.reports(node)
	browser := protocol.BrowserRequest{ID: "0123456789abcdef0123456789abcdef", URL: "https://example.com/login"}
	req := protocol.BrowserReport{TopicID: "topic", Request: browser}
	if got := postBrowser(t, server, req); got != http.StatusNoContent {
		t.Fatalf("browser status %d", got)
	}
	view := h.overview()
	if len(view.BrowserRequests) != 1 || view.BrowserRequests[0].TopicID != "topic" || view.BrowserRequests[0].URL != browser.URL {
		t.Fatalf("overview browser requests %+v", view.BrowserRequests)
	}
	var wire []map[string]any
	h.call(http.MethodGet, "/api/browser-requests", nil, http.StatusOK, &wire)
	if len(wire) != 1 || wire[0]["topicId"] != "topic" {
		t.Fatalf("operator pending %+v", wire)
	}
	if _, carries := wire[0]["sessionId"]; carries {
		t.Fatalf("browser request carries a session id: %+v", wire[0])
	}
	if got := postBrowser(t, h.reports("another-node"), req); got != http.StatusNotFound {
		t.Fatalf("foreign replay status %d", got)
	}
	if got := postBrowser(t, server, protocol.BrowserReport{TopicID: "absent", Request: protocol.BrowserRequest{ID: "fedcba9876543210fedcba9876543210", URL: browser.URL}}); got != http.StatusNotFound {
		t.Fatalf("unknown topic status %d", got)
	}
	if got := postBrowser(t, server, protocol.BrowserReport{Request: browser}); got != http.StatusBadRequest {
		t.Fatalf("missing topic status %d", got)
	}
	bad := req
	bad.Request.URL = "file:///tmp/test"
	if got := postBrowser(t, server, bad); got != http.StatusBadRequest {
		t.Fatalf("invalid URL status %d", got)
	}
	bad.Request.URL = "https://example.com:99999/?secret=private"
	if got := postBrowser(t, server, bad); got != http.StatusBadRequest {
		t.Fatalf("invalid port status %d", got)
	}
	bad.Request.URL = "https://example.com/different"
	if got := postBrowser(t, server, bad); got != http.StatusConflict {
		t.Fatalf("conflict status %d", got)
	}
	for range 2 {
		h.call(http.MethodPost, "/api/browser-requests/"+browser.ID+"/handled", nil, http.StatusNoContent, nil)
	}
	if got := postBrowser(t, server, req); got != http.StatusNoContent {
		t.Fatalf("handled replay status %d", got)
	}
	if pending := h.overview().BrowserRequests; pending == nil || len(pending) != 0 {
		t.Fatalf("handled overview %+v", pending)
	}
}

func TestBrowserRequestsSurviveHubRestart(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("browser restart", &machine{}).record.ID
	h.topicOn(node, "topic", "browser")
	r := protocol.BrowserReport{TopicID: "topic", Request: protocol.BrowserRequest{ID: "0123456789abcdef0123456789abcdef", URL: "https://example.com"}}
	if got := postBrowser(t, h.reports(node), r); got != http.StatusNoContent {
		t.Fatalf("browser report %d", got)
	}
	h = h.reopen()
	var pending []store.BrowserRequest
	h.call(http.MethodGet, "/api/browser-requests", nil, http.StatusOK, &pending)
	if len(pending) != 1 || pending[0].URL != r.Request.URL || pending[0].TopicID != "topic" {
		t.Fatalf("restart pending %+v", pending)
	}
	h.call(http.MethodPost, "/api/browser-requests/"+r.Request.ID+"/handled", nil, http.StatusNoContent, nil)
	h = h.reopen()
	if got := postBrowser(t, h.reports(node), r); got != http.StatusNoContent {
		t.Fatalf("restart handled replay %d", got)
	}
	h.call(http.MethodGet, "/api/browser-requests", nil, http.StatusOK, &pending)
	if pending == nil || len(pending) != 0 {
		t.Fatalf("restart handled pending %+v", pending)
	}
}

func TestBrowserOperatorEndpointsRequireAuthentication(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	h.token = ""
	h.call(http.MethodGet, "/api/browser-requests", nil, http.StatusUnauthorized, nil)
	h.call(http.MethodPost, "/api/browser-requests/0123456789abcdef/handled", nil, http.StatusUnauthorized, nil)
}
