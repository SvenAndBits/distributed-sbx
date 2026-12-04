package node

import (
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type noticeSandbox struct {
	SandboxManager
	notify func(protocol.Notice)
}

func (m *noticeSandbox) SetNoticeHandler(notify func(protocol.Notice)) {
	m.notify = notify
}

func TestSandboxNoticesUseNodeNotify(t *testing.T) {
	var received []protocol.Notice
	n := &Node{cfg: Config{AnnounceNotice: func(notice protocol.Notice) { received = append(received, notice) }}}
	m := &noticeSandbox{}
	n.UseSandbox(m, nil, nil, nil)
	if m.notify == nil {
		t.Fatal("sandbox notice callback not wired")
	}
	before := time.Now().UTC()
	input := protocol.Notice{TopicID: "topic-a", Source: "sandbox-policy", Key: "rejection-key", Title: "Sandbox request blocked: secret not permitted"}
	m.notify(input)
	if len(received) != 1 || received[0].At.Before(before) {
		t.Fatalf("notice not stamped and announced: %+v", received)
	}
	stamped := received[0]
	stamped.At = time.Time{}
	if stamped != input {
		t.Fatalf("notice modified: %+v", stamped)
	}
	input.At = before
	m.notify(input)
	if received[1] != input {
		t.Fatalf("producer timestamp changed: %+v", received[1])
	}
	n.cfg.AnnounceNotice = nil
	m.notify(input)
	if len(received) != 2 {
		t.Fatal("unlinked node announced a notice")
	}
}

// A preparation's notice reaches the hub for its topic and records no phase.
func TestPreparationNoticeIsAnnouncedForItsTopic(t *testing.T) {
	var received []protocol.Notice
	n := &Node{cfg: Config{AnnounceNotice: func(notice protocol.Notice) { received = append(received, notice) }}}
	notice := protocol.Notice{Source: "guest-seed", Key: "malformed:~/.claude/settings.json", Title: "Malformed ~/.claude/settings.json moved aside"}

	if !n.topicNotice("topic-a", vm.Progress{Notice: &notice}) {
		t.Fatal("a notice was not taken as one")
	}
	if n.topicNotice("topic-a", vm.Progress{Phase: vm.PhaseTools}) {
		t.Fatal("a phase report was taken as a notice")
	}
	if len(received) != 1 || received[0].TopicID != "topic-a" || received[0].Key != notice.Key || received[0].At.IsZero() {
		t.Fatalf("announced %+v", received)
	}
}
