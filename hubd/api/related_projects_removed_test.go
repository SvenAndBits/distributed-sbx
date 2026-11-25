package api_test

import (
	"net/http"
	"testing"
)

// The hub serves no related project snapshot routes.
func TestRelatedProjectRoutesAreNotServed(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.enroll("worker")
	h.topicOn(node.ID, "tpc_work", "work")
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/topics/tpc_work/project-snapshots"},
		{http.MethodPost, "/api/topics/tpc_work/project-snapshots"},
		{http.MethodPut, "/api/topics/tpc_work/project-snapshots/mnt_any"},
		{http.MethodDelete, "/api/topics/tpc_work/project-snapshots/mnt_any"},
		{http.MethodPost, "/api/topics/tpc_work/project-snapshots/mnt_any/retry"},
	} {
		h.call(route.method, route.path, nil, http.StatusNotFound, nil)
	}
}
