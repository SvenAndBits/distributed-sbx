//go:build sandboxvm

package vm

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestReaderPolicyRejectionsReachTopicCallback(t *testing.T) {
	var notices []protocol.Notice
	m := newManagerOn(nil)
	m.SetNoticeHandler(func(n protocol.Notice) { notices = append(notices, n) })
	r := denyReader{topic: "topic-a", agg: NewDenyAggregator(nil), onNotice: m.onNotice}
	var partial []byte
	mid := len(canonicalRejection) / 2
	if r.ingest([]byte(canonicalRejection[:mid]), &partial) || len(notices) != 0 {
		t.Fatal("partial event delivered")
	}
	if r.ingest(append(partial, []byte(canonicalRejection[mid:]+"\n"+canonicalRejection+"\n")...), &partial) {
		t.Fatal("rejection changed packet denial aggregate")
	}
	if len(notices) != 2 || notices[0].TopicID != "topic-a" || notices[1].Key != notices[0].Key || len(partial) != 0 || len(r.agg.Snapshot()) != 0 {
		t.Fatalf("reader notices: %+v, partial %q", notices, partial)
	}
	r.topic = "topic-b"
	r.ingest([]byte(canonicalRejection+"\n"), &partial)
	if notices[2].TopicID != "topic-b" || notices[2].Key != notices[0].Key {
		t.Fatalf("topic attribution: %+v", notices[2])
	}
	r.ingest([]byte("WARN operational error PermissionDenied\n"), &partial)
	if len(notices) != 3 {
		t.Fatal("operational error produced notice")
	}
}
