package hublink

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestControlUsesOnlyTheNarrowNodeFacingRoutes(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/notices":
			var notice protocol.Notice
			if err := json.NewDecoder(r.Body).Decode(&notice); err != nil {
				t.Error(err)
			}
			if notice.TopicID != "tpc_work" || notice.Source != "ssh-agent" || notice.Key != "unavailable" {
				t.Errorf("notice = %+v", notice)
			}
			w.WriteHeader(http.StatusNoContent)
		case "/browser-requests":
			var report protocol.BrowserReport
			if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
				t.Error(err)
			}
			if report.TopicID != "tpc_work" || report.Request.URL != "https://example.com/" {
				t.Errorf("browser report = %+v", report)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	control := &Control{client: server.Client(), baseURL: server.URL}
	if err := control.ReportNotice(t.Context(), protocol.Notice{
		TopicID: "tpc_work", Source: "ssh-agent", Key: "unavailable", Title: "Sandbox SSH agent unavailable",
	}); err != nil {
		t.Fatal(err)
	}
	if err := control.BrowserRequest(t.Context(), protocol.BrowserReport{
		TopicID: "tpc_work", Request: protocol.BrowserRequest{URL: "https://example.com/"},
	}); err != nil {
		t.Fatal(err)
	}

	want := []string{"POST /notices", "POST /browser-requests"}
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %v, want %v", calls, want)
	}
}

func TestControlReturnsTheHubsRefusal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"caller belongs to another node"}`))
	}))
	t.Cleanup(server.Close)

	control := &Control{client: server.Client(), baseURL: server.URL}
	if err := control.ReportNotice(t.Context(), protocol.Notice{TopicID: "tpc_other"}); err == nil || err.Error() != "hub answered 409 Conflict: caller belongs to another node" {
		t.Fatalf("ReportNotice error = %v", err)
	}
}
