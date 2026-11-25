package api_test

import (
	"net/http"
	"testing"
)

// The hub serves no published page routes: listing, opening, exporting and
// deleting them are not served.
func TestArtifactOperatorRoutesAreNotServed(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	h.call(http.MethodGet, "/api/artifacts", nil, http.StatusNotFound, nil)
	h.call(http.MethodPost, "/api/artifacts/art_0011223344556677/open", nil, http.StatusNotFound, nil)
	h.call(http.MethodDelete, "/api/artifacts/art_0011223344556677", nil, http.StatusNotFound, nil)
}
