package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func postNotice(t *testing.T, server *httptest.Server, notice protocol.Notice) int {
	t.Helper()

	body, err := json.Marshal(notice)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	post, err := http.NewRequestWithContext(
		ctx, http.MethodPost, server.URL+"/notices", bytes.NewReader(body),
	)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	post.Header.Set("Content-Type", "application/json")
	answer, err := server.Client().Do(post)
	if err != nil {
		t.Fatalf("post a notice: %v", err)
	}
	defer func() { _ = answer.Body.Close() }()

	return answer.StatusCode
}

func TestNodeAdvisoryUsesOrdinaryNoticeLifecycle(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	machine := h.online("host", nothing())
	nodeID := machine.record.ID
	said := h.reports(nodeID)
	event := protocol.Notice{Source: "oauth", Key: "anthropic", Title: "the Anthropic login cannot be served to sandboxes"}
	raise := func() {
		t.Helper()
		if status := postNotice(t, said, event); status != http.StatusNoContent {
			t.Fatalf("advisory report: HTTP %d", status)
		}
	}
	read := func() []api.NoticeView {
		t.Helper()
		var response api.NoticesResponse
		h.call(http.MethodGet, "/api/nodes/"+nodeID+"/notices", nil, http.StatusOK, &response)
		return response.Notices
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("node without an advisory has notices: %+v", got)
	}
	raise()
	raise()
	got := read()
	if len(got) != 1 || got[0].Count != 2 || got[0].TopicID != "" {
		t.Fatalf("repeated advisory did not coalesce at node scope: %+v", got)
	}
	id := got[0].ID
	h.call(http.MethodPost, "/api/notices/"+id+"/dismiss", nil, http.StatusNoContent, nil)
	if got := read(); len(got) != 0 {
		t.Fatalf("dismissed advisory remains open: %+v", got)
	}
	raise()
	if got := read(); len(got) != 1 || got[0].ID != id || got[0].Count != 3 {
		t.Fatalf("new advisory did not reopen the ordinary notice: %+v", got)
	}
	select {
	case <-h.api.NodeConnected(machine.connected(), alreadyRegistered()):
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("reconnect retained advisory history: %+v", got)
	}
	raise()
	if got := read(); len(got) != 1 || got[0].ID == id || got[0].Count != 1 {
		t.Fatalf("advisory after reconnect did not start an ordinary notice: %+v", got)
	}
}

// A notice lands in the scope the node pinned it to, the operator reads it
// where they look — the topic's page shows the node's too, the node's page
// only its own — the overview marks both, and a dismissal takes it off every
// one of them.
func TestANoticeIsShownWhereTheOperatorLooksAndDismissedOnce(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", nothing()).record.ID
	h.namedTopicOn(node, "top_1", "payments-api", "default")
	said := h.reports(node)

	for _, notice := range []protocol.Notice{
		{Source: "oauth", Key: "grant-unavailable:anthropic", Title: "no anthropic login to broker", At: at(1)},
		{TopicID: "top_1", Source: "ssh-agent", Key: "unavailable", Title: "Sandbox SSH agent unavailable", Detail: "the agent socket is gone", At: at(2)},
	} {
		if status := postNotice(t, said, notice); status != http.StatusNoContent {
			t.Fatalf("%s: status %d, want 204", notice.Key, status)
		}
	}

	var onTopic api.NoticesResponse
	h.call(http.MethodGet, "/api/topics/top_1/notices", nil, http.StatusOK, &onTopic)
	if len(onTopic.Notices) != 2 || onTopic.Notices[0].Key != "unavailable" ||
		onTopic.Notices[0].TopicID != "top_1" || onTopic.Notices[1].TopicID != "" {
		t.Fatalf("the topic shows %+v; want its own and the node's, freshest first", onTopic.Notices)
	}
	var onNode api.NoticesResponse
	h.call(http.MethodGet, "/api/nodes/"+node+"/notices", nil, http.StatusOK, &onNode)
	if len(onNode.Notices) != 1 || onNode.Notices[0].Source != "oauth" {
		t.Fatalf("the node shows %+v; want the node-level one alone", onNode.Notices)
	}
	if view := h.overview(); view.Topics[0].Notices != 1 || view.NodeNotices[node] != 1 {
		t.Fatalf("overview marks topics=%d nodes=%v; want 1 and 1", view.Topics[0].Notices, view.NodeNotices)
	}

	h.call(http.MethodPost, "/api/notices/"+onNode.Notices[0].ID+"/dismiss", nil, http.StatusNoContent, nil)
	h.call(http.MethodPost, "/api/notices/"+onNode.Notices[0].ID+"/dismiss", nil, http.StatusNotFound, nil)
	h.call(http.MethodGet, "/api/topics/top_1/notices", nil, http.StatusOK, &onTopic)
	if len(onTopic.Notices) != 1 || onTopic.Notices[0].Source != "ssh-agent" || h.overview().NodeNotices[node] != 0 {
		t.Fatalf("after the dismissal the topic shows %+v", onTopic.Notices)
	}

	// The node says the condition cleared: nothing is left.
	if status := postNotice(t, said, protocol.Notice{
		TopicID: "top_1", Source: "ssh-agent", Key: "unavailable", Cleared: true,
	}); status != http.StatusNoContent {
		t.Fatalf("clear: status %d", status)
	}
	h.call(http.MethodGet, "/api/topics/top_1/notices", nil, http.StatusOK, &onTopic)
	if len(onTopic.Notices) != 0 {
		t.Fatalf("after the clear the topic shows %+v", onTopic.Notices)
	}
}

// A notice is refused when it must be, and a refused one stores nothing: no
// source or key, no title, a topic another node runs.
func TestANoticeReportRefusesWhatItMust(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("the owner", nothing()).record.ID
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "top_owned", NodeID: node, Name: "owned", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w",
	}); err != nil {
		t.Fatalf("record the topic: %v", err)
	}
	whole := protocol.Notice{TopicID: "top_owned", Source: "ssh-agent", Key: "k", Title: "t"}

	for name, tc := range map[string]struct {
		node   string
		notice protocol.Notice
		want   int
	}{
		"no key":          {node, protocol.Notice{TopicID: "top_owned", Source: "ssh-agent", Title: "t"}, http.StatusBadRequest},
		"no title":        {node, protocol.Notice{TopicID: "top_owned", Source: "ssh-agent", Key: "k"}, http.StatusBadRequest},
		"another's topic": {"some-other-node", whole, http.StatusNotFound},
	} {
		if status := postNotice(t, h.reports(tc.node), tc.notice); status != tc.want {
			t.Errorf("%s answered %d, want %d", name, status, tc.want)
		}
	}
	if stored, err := h.store.TopicNotices(t.Context(), node, "top_owned"); err != nil || len(stored) != 0 {
		t.Fatalf("a refused notice reached the store: %+v, %v", stored, err)
	}
}
