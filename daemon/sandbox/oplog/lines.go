package oplog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// commitLine is a newline: the partial line becomes a committed row under a
// new sequence, taking the place of the transient line when one is showing
// — a progress bar's last redraw followed by its newline is one row, not
// two. A newline with nothing partial commits the transient's own text.
func (w *Writer) commitLine() protocol.OperationOutputEvent {
	w.rec.HighWater++
	text, truncated := w.takeLine()
	if text == "" && w.rec.Transient != nil {
		text, truncated = w.rec.Transient.Text, w.rec.Transient.Truncated
	}
	w.rec.Transient = nil
	line := entry{Seq: w.rec.HighWater, Text: text, Truncated: truncated}
	w.rec.Lines = append(w.rec.Lines, line)
	w.evict()
	return w.event(protocol.OutputLine, line)
}

// replaceLine is a carriage return: the partial line becomes the one
// transient current line under a new sequence, whatever was showing there
// before. The overwritten text is gone — replay keeps only the latest.
func (w *Writer) replaceLine() protocol.OperationOutputEvent {
	w.rec.HighWater++
	text, truncated := w.takeLine()
	transient := entry{Seq: w.rec.HighWater, Text: text, Truncated: truncated}
	w.rec.Transient = &transient
	w.evict()
	return w.event(protocol.OutputReplace, transient)
}

func (w *Writer) event(kind protocol.OutputEventKind, e entry) protocol.OperationOutputEvent {
	return protocol.OperationOutputEvent{
		OperationID: w.rec.OperationID, Seq: e.Seq, Kind: kind, Line: e.Text, Truncated: e.Truncated,
	}
}

// evict holds the retained payload to the bound, oldest committed lines
// first. A single line is never wider than the bound (takeLine), so the
// transient line and the newest committed one always fit once the older
// rows are gone.
func (w *Writer) evict() {
	for w.payload() > RetainedBytes && len(w.rec.Lines) > 0 {
		w.rec.Lines = w.rec.Lines[1:]
	}
}

func (w *Writer) payload() int {
	n := 0
	for _, line := range w.rec.Lines {
		n += len(line.Text)
	}
	if w.rec.Transient != nil {
		n += len(w.rec.Transient.Text)
	}
	return n
}

// utf8Suffix is the final n bytes of s, moved forward to the next rune
// boundary so the cut never leaves a torn character.
func utf8Suffix(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for i := len(s) - n; i < len(s); i++ {
		if utf8.RuneStart(s[i]) {
			return s[i:]
		}
	}
	return ""
}

// persist writes the file whole, 0600, into place by rename: a reader never
// sees a half-written record, and the mode is set before a byte of output
// is in it.
func (w *Writer) persist() error {
	raw, err := json.Marshal(w.rec)
	if err != nil {
		return fmt.Errorf("encode the operation output: %w", err)
	}
	target := w.store.path(w.rec.TopicID)
	tmp, err := os.CreateTemp(w.store.Dir, filepath.Base(target)+".*")
	if err != nil {
		return fmt.Errorf("stage the operation output: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("protect the operation output: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write the operation output: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("close the operation output: %w", err)
	}
	if err := os.Rename(tmp.Name(), target); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("place the operation output: %w", err)
	}
	return nil
}

// persistAndPublish writes the record and hands the new events to every
// follower. Called with w.mu held.
func (w *Writer) persistAndPublish(events []protocol.OperationOutputEvent) {
	if err := w.persist(); err != nil && w.failure == nil {
		w.failure = err
	}
	for sub := range w.subs {
		for _, e := range events {
			select {
			case sub.ch <- e:
			default:
				// A follower that cannot keep up is cut off rather than
				// allowed to stall the producer; it notices, re-reads the
				// file, and resumes from a reset.
				sub.lagged = true
				close(sub.ch)
				delete(w.subs, sub)
				goto next
			}
		}
	next:
	}
}

// Subscription is one follower of a live operation.
type Subscription struct {
	// C carries every event from the moment of subscription; it closes when
	// the operation finishes, the topic goes, or the follower fell behind.
	C <-chan protocol.OperationOutputEvent

	ch     chan protocol.OperationOutputEvent
	w      *Writer
	lagged bool
}

// Lagged says the channel closed because the follower fell behind, so the
// stream it was drawing is no longer continuous.
func (s *Subscription) Lagged() bool {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	return s.lagged
}

// Close stops following.
func (s *Subscription) Close() {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	if _, open := s.w.subs[s]; open {
		delete(s.w.subs, s)
		close(s.ch)
	}
}

// subscriberBuffer is how far a follower may fall behind before it is cut
// off: a whole file's worth of one-byte lines, more than any relay needs.
const subscriberBuffer = 4096

func (w *Writer) subscribe() *Subscription {
	w.mu.Lock()
	defer w.mu.Unlock()
	ch := make(chan protocol.OperationOutputEvent, subscriberBuffer)
	sub := &Subscription{C: ch, ch: ch, w: w}
	if w.detached || w.rec.Finished {
		close(ch)
		return sub
	}
	if w.subs == nil {
		w.subs = map[*Subscription]struct{}{}
	}
	w.subs[sub] = struct{}{}
	return sub
}

// closeSubscribers ends every follower. Called with w.mu held.
func (w *Writer) closeSubscribers() {
	for sub := range w.subs {
		close(sub.ch)
		delete(w.subs, sub)
	}
}
