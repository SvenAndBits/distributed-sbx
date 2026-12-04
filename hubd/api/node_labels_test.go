package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// What an operator calls a machine: kept, shown everywhere the hub names it,
// and cleared back to the machine's own name.
func TestANodeNameIsKeptAndShown(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.enroll("build-box-07.eu-west-1.internal")
	h.namedTopicOn(node.ID, "tpc_named", "the work", store.NameUser)

	h.call(http.MethodPatch, "/api/nodes/"+node.ID,
		map[string]string{"displayName": "  bench  "}, http.StatusNoContent, nil)

	// The record keeps both names, so the machine is still identifiable.
	var listed []api.NodeView
	h.call(http.MethodGet, "/api/nodes", nil, http.StatusOK, &listed)
	found := false
	for _, view := range listed {
		if view.ID != node.ID {
			continue
		}
		found = true
		if view.Name != "build-box-07.eu-west-1.internal" {
			t.Fatalf("machine name = %q, want the hostname", view.Name)
		}
		if view.DisplayName != "bench" {
			t.Fatalf("display name = %q, want %q", view.DisplayName, "bench")
		}
	}
	if !found {
		t.Fatal("the enrolled node is not on the list")
	}

	// Everywhere the hub names a machine, which for a topic means its row.
	var page api.Overview
	h.call(http.MethodGet, "/api/overview", nil, http.StatusOK, &page)
	if len(page.Topics) != 1 {
		t.Fatalf("overview topics = %+v", page.Topics)
	}
	if page.Topics[0].NodeName != "bench" {
		t.Fatalf("row names the machine %q, want the operator's name", page.Topics[0].NodeName)
	}

	// An empty name is the operator taking theirs back.
	h.call(http.MethodPatch, "/api/nodes/"+node.ID,
		map[string]string{"displayName": "   "}, http.StatusNoContent, nil)
	h.call(http.MethodGet, "/api/nodes", nil, http.StatusOK, &listed)
	for _, view := range listed {
		if view.ID == node.ID && view.DisplayName != "" {
			t.Fatalf("display name = %q after clearing", view.DisplayName)
		}
	}

	h.call(http.MethodGet, "/api/overview", nil, http.StatusOK, &page)
	if page.Topics[0].NodeName != "build-box-07.eu-west-1.internal" {
		t.Fatalf("row names the machine %q after clearing", page.Topics[0].NodeName)
	}
}

// A name is a label on a row, so it has a bound, and a machine the hub does not
// have has nothing to put it on.
func TestANameIsRefusedWhereItCannotBeKept(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.enroll("laptop")

	h.call(http.MethodPatch, "/api/nodes/"+node.ID,
		map[string]string{"displayName": strings.Repeat("a", 65)}, http.StatusBadRequest, nil)
	h.call(http.MethodPatch, "/api/nodes/node_missing",
		map[string]string{"displayName": "bench"}, http.StatusNotFound, nil)
}

// The picture, round-tripped: an svg is kept, listed and unset.
func TestANodeIconIsKeptAndThenUnset(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.enroll("laptop")
	const square = "data:image/svg+xml;base64,PHN2Zy8+"

	var stored store.NodeIcon
	h.call(http.MethodPut, "/api/node-icons/"+node.ID,
		map[string]string{"icon": square}, http.StatusOK, &stored)
	if stored.NodeID != node.ID || stored.Icon != square {
		t.Fatalf("stored = %+v", stored)
	}

	var listed []store.NodeIcon
	h.call(http.MethodGet, "/api/node-icons", nil, http.StatusOK, &listed)
	if len(listed) != 1 || listed[0].NodeID != node.ID || listed[0].Icon != square {
		t.Fatalf("listed = %+v", listed)
	}

	h.call(http.MethodDelete, "/api/node-icons/"+node.ID, nil, http.StatusNoContent, nil)

	h.call(http.MethodGet, "/api/node-icons", nil, http.StatusOK, &listed)
	if len(listed) != 0 {
		t.Fatalf("listed = %+v, want none", listed)
	}
}

// A machine's picture is a glyph on a row, so it is an svg — and it belongs to
// a machine the hub has.
func TestANodeIconIsAnSVGForAMachineThatExists(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.enroll("laptop")

	for _, icon := range []string{
		"",
		"data:image/png;base64,iVBORw0KGgo=",
		"data:image/jpeg;base64,/9j/4A==",
		"<svg onload=alert(1)/>",
		// No scheme. Every screen draws the stored string as an <img>
		// source, so this one would be a relative URL against the hub.
		"image/svg+xml;base64,PHN2Zy8+",
	} {
		h.call(http.MethodPut, "/api/node-icons/"+node.ID,
			map[string]string{"icon": icon}, http.StatusBadRequest, nil)
	}

	h.call(http.MethodPut, "/api/node-icons/node_missing",
		map[string]string{"icon": "data:image/svg+xml;base64,PHN2Zy8+"}, http.StatusNotFound, nil)
}

// An icon of the size the hub documents is kept, JSON envelope and all: the
// read bound guards the body, and the body is the icon plus {"icon":""}.
func TestANodeIconAtTheDocumentedSizeIsKept(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.enroll("laptop")

	// 512 KiB is the limit readableIcon holds the data URI to; this is as
	// close under it as base64 lands.
	icon := "data:image/svg+xml;base64," + strings.Repeat("A", 512<<10-32)

	var stored store.NodeIcon
	h.call(http.MethodPut, "/api/node-icons/"+node.ID,
		map[string]string{"icon": icon}, http.StatusOK, &stored)
	if stored.Icon != icon {
		t.Fatalf("stored icon is %d bytes, want %d", len(stored.Icon), len(icon))
	}
}
