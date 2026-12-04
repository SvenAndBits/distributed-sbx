package hublink

import (
	"context"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// One condition is one pending report however often it recurs while the Hub
// is away, two scopes with the same key are two, and a clear replaces the
// report it follows rather than queuing behind it.
func TestNoticeReporterKeepsTheLastWordPerScopeAndKey(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	uplink := &tunnel.Uplink{}
	reporter := NewNoticeReporter(ctx, NewControl(uplink), uplink, nil)
	t.Cleanup(reporter.Close)

	for _, detail := range []string{"first", "second", "third"} {
		reporter.Report(protocol.Notice{
			TopicID: "top_1", Source: "ssh-agent", Key: "unavailable", Title: "t", Detail: detail,
		})
	}
	reporter.Report(protocol.Notice{
		TopicID: "top_2", Source: "ssh-agent", Key: "unavailable", Title: "t", Detail: "elsewhere",
	})
	reporter.Report(protocol.Notice{Source: "oauth", Key: "grant-unavailable:anthropic", Title: "t"})
	reporter.Report(protocol.Notice{Source: "oauth", Key: "grant-unavailable:anthropic", Cleared: true})

	reporter.mu.Lock()
	defer reporter.mu.Unlock()
	if len(reporter.pending) != 3 {
		t.Fatalf("pending = %d reports, want one per scope and key", len(reporter.pending))
	}
	if got := reporter.pending["top_1\x00unavailable"].report.Detail; got != "third" {
		t.Fatalf("top_1's pending report says %q, want the latest", got)
	}
	if !reporter.pending["\x00grant-unavailable:anthropic"].report.Cleared {
		t.Fatal("the clear did not replace the report it followed")
	}
}

func TestNoticeReporterSameContextDeduplicatesPending(t *testing.T) {
	uplink := &tunnel.Uplink{}
	reporter := NewNoticeReporter(t.Context(), NewControl(uplink), uplink, nil)
	t.Cleanup(reporter.Close)
	notice := protocol.Notice{Source: "oauth", Key: "grant-write-failed:claude", Title: "write failed"}
	reporter.Report(notice)
	original := reporter.all()
	if len(original) != 1 {
		t.Fatalf("pending = %d, want one", len(original))
	}
	reporter.Report(notice)
	reporter.discard(original[0])
	if pending := reporter.all(); len(pending) != 0 {
		t.Fatal("same-context report queued a duplicate behind the in-flight original")
	}
	// A distinct observation must still replace the in-flight one.
	reporter.Report(notice)
	original = reporter.all()
	notice.Cleared = true
	reporter.Report(notice)
	reporter.discard(original[0])
	if pending := reporter.all(); len(pending) != 1 || !pending[0].report.Cleared {
		t.Fatal("an old acknowledgment discarded a newer recovery")
	}
}
