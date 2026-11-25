package api_test

import (
	"net/http"
	"testing"
)

// The hub serves no routes for mounts or stored items: listing, uploading,
// versioning and attaching them are not served.
func TestMountRoutesAreNotServed(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/mount-items"},
		{http.MethodPost, "/api/mount-items"},
		{http.MethodGet, "/api/mount-items/mnt_0011223344556677"},
		{http.MethodGet, "/api/mount-items/mnt_0011223344556677/versions"},
		{http.MethodGet, "/api/mount-items/mnt_0011223344556677/content"},
		{http.MethodPost, "/api/mount-uploads"},
		{http.MethodPost, "/api/mount-manifests"},
		{http.MethodGet, "/api/topics/tpc_0011223344556677/mounts"},
		{http.MethodPost, "/api/topics/tpc_0011223344556677/mounts"},
		{http.MethodDelete, "/api/topics/tpc_0011223344556677/mounts/mnt_0011223344556677"},
	} {
		h.call(route.method, route.path, nil, http.StatusNotFound, nil)
	}
}
