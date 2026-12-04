package store

import (
	"errors"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// One condition is one row however often it recurs, a dismissal is undone by
// the next occurrence, and a cleared report closes it outright.
func TestNoticesCoalesceReopenAndClear(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)
	node := enrol(t, store, "laptop").Node.ID
	if _, err := createTestTopic(ctx, store, Topic{ID: "top_1", NodeID: node, Name: "work"}); err != nil {
		t.Fatalf("create topic: %v", err)
	}

	report := protocol.Notice{
		TopicID: "top_1", Source: "ssh-agent", Key: "unavailable",
		Title: "Sandbox SSH agent unavailable", Detail: "the agent socket is gone",
		At: epoch.Add(time.Minute),
	}
	if err := store.RecordNotice(ctx, node, report); err != nil {
		t.Fatalf("record: %v", err)
	}
	report.At = epoch.Add(2 * time.Minute)
	report.Detail = "devbox could not be found, still."
	if err := store.RecordNotice(ctx, node, report); err != nil {
		t.Fatalf("record again: %v", err)
	}

	open, err := store.TopicNotices(ctx, node, "top_1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(open) != 1 || open[0].Count != 2 || open[0].Detail != report.Detail ||
		!open[0].FirstAt.Equal(epoch.Add(time.Minute)) || !open[0].LastAt.Equal(report.At) {
		t.Fatalf("one coalesced notice wanted, got %+v", open)
	}

	if err := store.DismissNotice(ctx, open[0].ID); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	if again, err := store.TopicNotices(ctx, node, "top_1"); err != nil || len(again) != 0 {
		t.Fatalf("dismissed notice still open: %v, %v", again, err)
	}
	if err := store.DismissNotice(ctx, open[0].ID); !errors.Is(err, ErrUnknownNotice) {
		t.Fatalf("dismissing twice = %v, want ErrUnknownNotice", err)
	}

	// The condition recurs: the operator dismissed the last occurrence, not
	// the condition, so it is open again with its count carried on.
	report.At = epoch.Add(3 * time.Minute)
	if err := store.RecordNotice(ctx, node, report); err != nil {
		t.Fatalf("record after dismissal: %v", err)
	}
	reopened, err := store.TopicNotices(ctx, node, "top_1")
	if err != nil || len(reopened) != 1 || reopened[0].ID != open[0].ID || reopened[0].Count != 3 {
		t.Fatalf("reopened notice wanted, got %+v, %v", reopened, err)
	}

	report.Cleared = true
	if err := store.RecordNotice(ctx, node, report); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if cleared, err := store.TopicNotices(ctx, node, "top_1"); err != nil || len(cleared) != 0 {
		t.Fatalf("cleared notice still there: %v, %v", cleared, err)
	}
}

// A topic's view carries its node's node-level notices too, the counts tell
// topics and nodes apart, and each clearing signal takes exactly its own rows.
func TestNoticesScopeAndClearingSignals(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)
	node := enrol(t, store, "laptop").Node.ID
	other := enrol(t, store, "desktop").Node.ID
	for _, id := range []string{"top_1", "top_2"} {
		if _, err := store.CreateTopicLifecycle(ctx, Topic{ID: id, NodeID: node, Name: id}, "prepare-"+id, ExecutionProfile{}); err != nil {
			t.Fatalf("create topic: %v", err)
		}
		makeReady(t, store, id, "prepare-"+id)
	}
	at := epoch.Add(time.Minute)
	for _, n := range []protocol.Notice{
		{Source: "oauth", Key: "grant-unavailable:anthropic", Title: "no anthropic login to broker", At: at},
		{TopicID: "top_1", Source: "ssh-agent", Key: "unavailable", Title: "Sandbox SSH agent unavailable", At: at},
		{TopicID: "top_2", Source: "ssh-agent", Key: "unavailable", Title: "Sandbox SSH agent unavailable", At: at},
	} {
		if err := store.RecordNotice(ctx, node, n); err != nil {
			t.Fatalf("record %s: %v", n.Key, err)
		}
	}
	if err := store.RecordNotice(ctx, other, protocol.Notice{
		Source: "oauth", Key: "grant-unavailable:anthropic", Title: "no anthropic login to broker", At: at,
	}); err != nil {
		t.Fatalf("record on the other node: %v", err)
	}

	keys := func(notices []Notice) []string {
		out := []string{}
		for _, n := range notices {
			out = append(out, n.TopicID+"/"+n.Key)
		}
		return out
	}
	topic, err := store.TopicNotices(ctx, node, "top_1")
	if err != nil || len(topic) != 2 {
		t.Fatalf("top_1 sees %v, %v; want its own and the node's", keys(topic), err)
	}
	nodeOnly, err := store.NodeNotices(ctx, node)
	if err != nil || len(nodeOnly) != 1 || nodeOnly[0].TopicID != "" {
		t.Fatalf("node sees %v, %v; want the node-level one", keys(nodeOnly), err)
	}
	topics, nodes, err := store.NoticeCounts(ctx)
	if err != nil || topics["top_1"] != 1 || topics["top_2"] != 1 || nodes[node] != 1 || nodes[other] != 1 {
		t.Fatalf("counts topics=%v nodes=%v err=%v", topics, nodes, err)
	}

	if err := store.ClearTopicNotices(ctx, "top_1"); err != nil {
		t.Fatalf("clear topic: %v", err)
	}
	if topic, _ = store.TopicNotices(ctx, node, "top_1"); len(topic) != 1 || topic[0].TopicID != "" {
		t.Fatalf("after the restart top_1 sees %v; want the node-level one only", keys(topic))
	}
	if err := store.ClearNodeNotices(ctx, node); err != nil {
		t.Fatalf("clear node: %v", err)
	}
	topics, nodes, _ = store.NoticeCounts(ctx)
	if topics["top_2"] != 1 || nodes[node] != 0 || nodes[other] != 1 {
		t.Fatalf("after the node reconnected topics=%v nodes=%v", topics, nodes)
	}

	// The topic going takes its notices; the other node's stay.
	if _, err := store.ForgetTopic(ctx, "top_2", node); err != nil {
		t.Fatalf("forget topic: %v", err)
	}
	topics, nodes, _ = store.NoticeCounts(ctx)
	if len(topics) != 0 || nodes[other] != 1 {
		t.Fatalf("after forgetting top_2 topics=%v nodes=%v", topics, nodes)
	}
}
