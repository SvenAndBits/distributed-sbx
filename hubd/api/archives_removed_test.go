package api_test

import (
	"net/http"
	"testing"
)

// The operator API serves no archive routes.
func TestArchiveRoutesAreGone(t *testing.T) {
	t.Parallel()
	const api = "/api/"
	h := newHub(t, "")
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, api + "archives"},
		{http.MethodPost, api + "archives"},
		{http.MethodGet, api + "archives/search?q=x"},
		{http.MethodPost, api + "archives/reindex"},
		{http.MethodGet, api + "archives/arc_1"},
		{http.MethodDelete, api + "archives/arc_1"},
		{http.MethodGet, api + "archives/arc_1/records"},
		{http.MethodGet, api + "archives/arc_1/bundle"},
		{http.MethodGet, api + "archives/arc_1/transcript"},
		{http.MethodPost, api + "archives/uploads"},
		{http.MethodPost, api + "archive-continuations/arc_1"},
		{http.MethodPost, api + "archive-restores/arc_1"},
		{http.MethodPut, api + "settings/archive-grace-minutes"},
		{http.MethodGet, api + "topics/tpc_1/archive"},
		{http.MethodPost, api + "topics/tpc_1/archive"},
		{http.MethodPost, api + "sessions/ses_1/export"},
	} {
		h.call(route.method, route.path, nil, http.StatusNotFound, nil)
	}
}
