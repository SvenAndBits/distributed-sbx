package oplog

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func start(t *testing.T) (*Store, *Writer) {
	t.Helper()
	store := &Store{Dir: filepath.Join(t.TempDir(), "output")}
	w, err := store.Start("tpc_1", "opn_1")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return store, w
}

func kinds(events []protocol.OperationOutputEvent) string {
	var parts []string
	for _, e := range events {
		parts = append(parts, string(e.Kind)+":"+e.Line)
	}
	return strings.Join(parts, " | ")
}

// The design's own example: `10%\r20%\r30%\n` is replace 10, replace 20,
// then one committed line 30 — no duplicate row, and the sequence advanced
// three times.
func TestCarriageReturnsReplaceAndNewlineCommits(t *testing.T) {
	t.Parallel()
	store, w := start(t)
	sub := w.subscribe()

	w.Write([]byte("10%\r20%\r30%\n"))

	var live []protocol.OperationOutputEvent
	for range 3 {
		live = append(live, <-sub.C)
	}
	if got := kinds(live); got != "replace:10% | replace:20% | line:30%" {
		t.Fatalf("live events = %s", got)
	}
	if live[0].Seq != 1 || live[1].Seq != 2 || live[2].Seq != 3 {
		t.Fatalf("sequences = %d %d %d, want 1 2 3", live[0].Seq, live[1].Seq, live[2].Seq)
	}

	view, err := store.Read("tpc_1", "opn_1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got := kinds(view.Events); got != "line:30%" {
		t.Fatalf("replay = %s, want only the committed line", got)
	}
	if view.HighWater != 3 || view.Earliest != 3 {
		t.Fatalf("bearings = earliest %d, high-water %d; want 3, 3", view.Earliest, view.HighWater)
	}
	// The overwritten replacements are not resumable; the committed line is.
	if view.Represented(1) || view.Represented(2) || !view.Represented(3) {
		t.Fatal("represented sequences are wrong: 1 and 2 were overwritten, 3 stands")
	}
}

// A transient line still showing when a bare newline arrives is what the
// newline commits, and a \r\n pair — even split across two chunks — is one
// newline, never a replace and then a newline.
func TestTheTransientLineIsCommittedByABareNewline(t *testing.T) {
	t.Parallel()
	_, w := start(t)
	sub := w.subscribe()

	// "40%" redrawn, then a bare newline: the redraw is what gets committed.
	w.Write([]byte("40%\r\r"))
	w.Write([]byte("\n"))
	// A \r\n split across chunks is still one newline.
	w.Write([]byte("done\r"))
	w.Write([]byte("\n"))

	var got []protocol.OperationOutputEvent
	for range 3 {
		got = append(got, <-sub.C)
	}
	if s := kinds(got); s != "replace:40% | line:40% | line:done" {
		t.Fatalf("events = %s", s)
	}
}

// Chunks split anywhere: a line, and a carriage return followed by its
// update, assemble across writes exactly as they would in one.
func TestChunksAssembleAcrossWrites(t *testing.T) {
	t.Parallel()
	_, w := start(t)
	sub := w.subscribe()

	for _, chunk := range []string{"Clon", "ing into 'wid", "gets'...\n5", "%\r", "9%\n"} {
		w.Write([]byte(chunk))
	}
	var got []protocol.OperationOutputEvent
	for range 3 {
		got = append(got, <-sub.C)
	}
	if s := kinds(got); s != "line:Cloning into 'widgets'... | replace:5% | line:9%" {
		t.Fatalf("events = %s", s)
	}
}

// Finishing commits the final partial line, marks the file finished, and
// closes the follower.
func TestFinishFlushesTheFinalPartialLine(t *testing.T) {
	t.Parallel()
	store, w := start(t)
	sub := w.subscribe()

	w.Write([]byte("first\nno newline after this"))
	if err := w.Finish(); err != nil {
		t.Fatalf("finish: %v", err)
	}

	var got []protocol.OperationOutputEvent
	for e := range sub.C {
		got = append(got, e)
	}
	if s := kinds(got); s != "line:first | line:no newline after this" {
		t.Fatalf("events = %s", s)
	}
	view, err := store.Read("tpc_1", "opn_1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !view.Finished || view.HighWater != 2 {
		t.Fatalf("view after finish = finished %v, high-water %d", view.Finished, view.HighWater)
	}
	if store.Follow("tpc_1", "opn_1") != nil {
		t.Fatal("a finished operation still has a live producer to follow")
	}
	// Nothing written after the end lands.
	w.Write([]byte("late\n"))
	view, _ = store.Read("tpc_1", "opn_1")
	if view.HighWater != 2 {
		t.Fatalf("a write after finish advanced the sequence to %d", view.HighWater)
	}
}

// The file keeps the latest 4 KiB: oldest committed lines go first, and the
// bearings tell a reader which sequences it can still resume from.
func TestOldestLinesAreEvictedAtTheBound(t *testing.T) {
	t.Parallel()
	store, w := start(t)

	line := strings.Repeat("x", 1000) + "\n"
	for range 6 {
		w.Write([]byte(line))
	}

	view, err := store.Read("tpc_1", "opn_1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(view.Events) != 4 || view.Earliest != 3 || view.HighWater != 6 {
		t.Fatalf("view holds %d lines, earliest %d, high-water %d; want 4, 3, 6",
			len(view.Events), view.Earliest, view.HighWater)
	}
	if view.Represented(2) || !view.Represented(3) {
		t.Fatal("an evicted line is still represented, or a retained one is not")
	}
	if got := kinds(view.After(4)); got != "line:"+strings.Repeat("x", 1000)+" | line:"+strings.Repeat("x", 1000) {
		t.Fatalf("After(4) = %d events, want the two after it", len(view.After(4)))
	}
}

// A line longer than the whole bound keeps its final valid UTF-8 suffix and
// is marked truncated; a multi-byte character straddling the cut is dropped
// whole rather than torn.
func TestAnOverlongLineKeepsItsValidSuffix(t *testing.T) {
	t.Parallel()
	store, w := start(t)

	// 2000 three-byte characters: 6000 bytes, no byte-aligned cut at 4096.
	w.Write([]byte(strings.Repeat("€", 2000) + "\n"))

	view, err := store.Read("tpc_1", "opn_1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(view.Events) != 1 || !view.Events[0].Truncated {
		t.Fatalf("view = %+v, want one truncated line", view.Events)
	}
	text := view.Events[0].Line
	if len(text) > RetainedBytes || len(text)%3 != 0 || !strings.HasPrefix(text, "€") {
		t.Fatalf("suffix is %d bytes and starts %q; want whole characters within the bound", len(text), text[:3])
	}
}

// The file is the operation's: 0600, replaced whole when a new operation
// starts, answering 410 for the old one; removed with the topic.
func TestTheFileIsPrivateReplacedAndRemoved(t *testing.T) {
	t.Parallel()
	store, w := start(t)
	w.Write([]byte("from the first operation\n"))

	info, err := os.Stat(store.path("tpc_1"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v, err %v; want 0600", info, err)
	}
	var rec record
	raw, _ := os.ReadFile(store.path("tpc_1"))
	if err := json.Unmarshal(raw, &rec); err != nil || rec.Version != fileVersion {
		t.Fatalf("file = %s, err %v", raw, err)
	}

	sub := w.subscribe()
	second, err := store.Start("tpc_1", "opn_2")
	if err != nil {
		t.Fatalf("start the second operation: %v", err)
	}
	if _, open := <-sub.C; open {
		t.Fatal("the first operation's follower was not closed when the file was replaced")
	}
	if _, err := store.Read("tpc_1", "opn_1"); !errors.Is(err, ErrReplaced) {
		t.Fatalf("reading the replaced operation: %v, want ErrReplaced", err)
	}
	view, err := store.Read("tpc_1", "opn_2")
	if err != nil || view.HighWater != 0 || len(view.Events) != 0 {
		t.Fatalf("the new operation's view = %+v, err %v; want empty at sequence 0", view, err)
	}
	w.Write([]byte("a late write from the replaced producer\n"))
	view, _ = store.Read("tpc_1", "opn_2")
	if view.HighWater != 0 {
		t.Fatal("the replaced producer wrote into the new operation's file")
	}
	second.Write([]byte("second\n"))

	if err := store.Remove("tpc_1"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := store.Read("tpc_1", "opn_2"); !errors.Is(err, ErrNoOutput) {
		t.Fatalf("reading a removed topic: %v, want ErrNoOutput", err)
	}
	if err := store.Remove("tpc_1"); err != nil {
		t.Fatalf("removing twice: %v", err)
	}
}

// A follower that stops draining is cut off and told so, rather than
// stalling the producer; the producer's sequence is unaffected.
func TestASlowFollowerIsCutOffNotWaitedFor(t *testing.T) {
	t.Parallel()
	store, w := start(t)
	sub := w.subscribe()

	// Overflow the event buffer in one chunk: each newline still publishes an
	// event, without replacing the on-disk snapshot for every line.
	w.Write([]byte(strings.Repeat("y\n", subscriberBuffer+1)))
	// A later write must still work after the follower was cut off. A single
	// batch alone cannot catch a closed follower left in the publisher's map.
	w.Write([]byte("still producing\n"))
	view, err := store.Read("tpc_1", "opn_1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if view.HighWater != subscriberBuffer+2 {
		t.Fatalf("the producer stalled at %d", view.HighWater)
	}
	if last := view.Events[len(view.Events)-1]; last.Line != "still producing" {
		t.Fatalf("last persisted event = %+v, want the write after cutoff", last)
	}
	for i := range subscriberBuffer {
		event, open := <-sub.C
		if !open || event.Seq != uint64(i+1) || event.Kind != protocol.OutputLine || event.Line != "y" {
			t.Fatalf("buffered event %d = %+v, open %v", i+1, event, open)
		}
	}
	if _, open := <-sub.C; open || !sub.Lagged() {
		t.Fatal("the overrun follower was not closed and marked lagged")
	}
}
