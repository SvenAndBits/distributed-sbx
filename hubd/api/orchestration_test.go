package api_test

import "testing"

// SBX-16.6: an away node's topic keeps everything the hub owns and shows no
// terminals. A terminal is a live process on a machine this hub cannot reach,
// so the topic is listed without any.
func TestOrchestrationDisconnectedOverviewKeepsTheTopicWithoutTerminals(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.enroll("away")
	h.topicOn(node.ID, "tpc_work", "work")
	view := h.overview().Topics
	if len(view) != 1 || view[0].Topic.ID != "tpc_work" || !view[0].NodeAway || len(view[0].Terminals) != 0 {
		t.Fatalf("overview = %+v", view)
	}
}
