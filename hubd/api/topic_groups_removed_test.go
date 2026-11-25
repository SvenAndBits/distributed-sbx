package api_test

import (
	"net/http"
	"testing"
)

func TestTopicGroupRoutesAreGone(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/topic-groups"},
		{http.MethodPost, "/api/topic-groups"},
		{http.MethodPut, "/api/topic-group-order"},
		{http.MethodPut, "/api/topic-placements/tpc_1"},
	} {
		h.call(route.method, route.path, nil, http.StatusNotFound, nil)
	}
}
