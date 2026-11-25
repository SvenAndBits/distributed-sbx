package api_test

import (
	"net/http"
	"testing"
)

func TestTopicLinkRoutesAreGone(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	first := h.online("first", &machine{})
	h.topicOn(first.record.ID, "a", "Alpha")
	h.topicOn(first.record.ID, "b", "Beta")
	h.call(http.MethodGet, "/api/topics/a/links", nil, http.StatusNotFound, nil)
	h.call(http.MethodPut, "/api/topics/a/links/b", nil, http.StatusNotFound, nil)
	h.call(http.MethodDelete, "/api/topics/a/links/b", nil, http.StatusNotFound, nil)
}
