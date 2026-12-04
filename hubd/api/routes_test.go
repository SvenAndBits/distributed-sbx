package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
)

func TestOperatorRoutesBuildMux(t *testing.T) {
	a := &api.API{}
	mux := http.NewServeMux()
	seen := make(map[string]bool)
	for _, route := range a.OperatorRoutes() {
		if seen[route.Pattern] {
			t.Fatalf("duplicate route %q", route.Pattern)
		}
		seen[route.Pattern] = true
		if route.Handler == nil {
			t.Fatalf("nil handler for %q", route.Pattern)
		}
		mux.HandleFunc(route.Pattern, route.Handler)
	}
	for _, pattern := range []string{
		"GET /api/docker-cache/{projectId}",
		"POST /api/docker-cache-rebuild",
		"POST /api/docker-cache-delete",
		"POST /api/topics/{topicId}/delete-docker-data",
		"POST /api/topics/{topicId}/force-stop",
		"POST /api/topics/{topicId}/suspend",
		"/api/nodes/{id}/{path...}",
	} {
		if !seen[pattern] {
			t.Errorf("missing route %q", pattern)
		}
	}
	for _, route := range a.OperatorRoutes() {
		method, path, restricted := strings.Cut(route.Pattern, " ")
		if !restricted {
			method, path = http.MethodGet, method
		}
		for strings.Contains(path, "{") {
			start := strings.Index(path, "{")
			end := strings.Index(path[start:], "}") + start
			path = path[:start] + "route-value" + path[end+1:]
		}
		_, matched := mux.Handler(httptest.NewRequestWithContext(t.Context(), method, path, nil))
		if matched != route.Pattern {
			t.Errorf("%s %s matched %q, want %q", method, path, matched, route.Pattern)
		}
	}
}

func TestOperatorHandlerDispatch(t *testing.T) {
	h := newHub(t, "")
	for _, route := range h.api.OperatorRoutes() {
		for _, action := range []string{"delete-docker-data", "force-stop", "suspend"} {
			if route.Pattern != "POST /api/topics/{topicId}/"+action {
				continue
			}
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/topics/missing/"+action, nil)
			request.SetPathValue("topicId", "missing")
			response := httptest.NewRecorder()
			route.Handler(response, request)
			if response.Code != http.StatusNotFound {
				t.Fatalf("%s status = %d, want 404", action, response.Code)
			}
			if got := request.PathValue("storageAction"); got != action {
				t.Errorf("%s storageAction = %q", action, got)
			}
		}
	}
	server := httptest.NewServer(h.api.OperatorHandler())
	t.Cleanup(server.Close)
	for _, test := range []struct {
		method string
		path   string
		status int
	}{
		{http.MethodGet, "/api/hub", http.StatusOK},
		{http.MethodGet, "/api/unknown", http.StatusNotFound},
		{http.MethodPost, "/api/topics/missing/delete-docker-data", http.StatusNotFound},
		{http.MethodPost, "/api/topics/missing/force-stop", http.StatusNotFound},
		{http.MethodPost, "/api/topics/missing/suspend", http.StatusNotFound},
		{http.MethodGet, "/api/nodes/missing/health", http.StatusBadGateway},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), test.method, server.URL+test.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			if response.StatusCode != test.status {
				t.Fatalf("status = %d, want %d", response.StatusCode, test.status)
			}
		})
	}
}
