package api_test

import (
	"net/http"
	"testing"
)

func TestIdeaRoutesAreGone(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/ideas?projectId=1"},
		{http.MethodPost, "/api/ideas"},
		{http.MethodPost, "/api/idea-assets"},
		{http.MethodPost, "/api/idea-categories"},
		{http.MethodPut, "/api/idea-links"},
	} {
		h.call(route.method, route.path, nil, http.StatusNotFound, nil)
	}
}
