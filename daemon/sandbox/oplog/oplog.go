// Package oplog is the node's operation-output file: one per topic, mode
// 0600, holding the rolling last 4 KiB of the current operation's
// preparation and build diagnostics as line-sequenced events, and nothing a
// terminal ever wrote. Starting an operation replaces the file;
// deleting the topic removes it. The hub relays what this serves and keeps
// none of it — setup output may carry credentials, and a bound is not
// sanitization.
//
// The line discipline is the design's: a newline commits a logical line, a
// carriage return upserts the one transient current line (a progress bar
// redrawing itself) under a new sequence, and a newline after such updates
// commits the transient rather than adding a row — `10%\r20%\r30%\n` is
// replace 10, replace 20, line 30. A producer that ends mid-line has that
// line committed for it.
package oplog

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// RetainedBytes bounds the payload the file keeps: the latest 4 KiB of
// line text, committed and transient together.
const RetainedBytes = 4096

const fileVersion = 1

// ErrNoOutput is a topic with no operation-output file.
var ErrNoOutput = errors.New("no operation output for this topic")

// ErrReplaced is a request for an operation a later one has replaced: its
// output is gone with it, and 410 is the answer the design names.
var ErrReplaced = errors.New("that operation's output was replaced by a later operation's")

// Store keeps one file per topic under Dir and the live writer, when an
// operation is running, for readers to follow.
type Store struct {
	Dir string

	mu   sync.Mutex
	live map[string]*Writer
}

// entry is one represented line: a committed row, or the transient one.
type entry struct {
	Seq       uint64 `json:"seq"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

// record is the file's shape: the framing a replay needs beside the lines.
type record struct {
	Version     int     `json:"version"`
	TopicID     string  `json:"topicId"`
	OperationID string  `json:"operationId"`
	HighWater   uint64  `json:"highWater"`
	Lines       []entry `json:"lines"`
	Transient   *entry  `json:"transient,omitempty"`
	Finished    bool    `json:"finished,omitempty"`
}

// View is the replayable content of one operation's file: what a reader
// draws, in order, plus the bearings a reset reports.
type View struct {
	OperationID string
	Events      []protocol.OperationOutputEvent
	Earliest    uint64
	HighWater   uint64
	Finished    bool
}

func (s *Store) path(topicID string) string {
	return filepath.Join(s.Dir, topicID+".json")
}

// Start opens a fresh file for the operation, atomically replacing whatever
// the topic had, with the sequence at zero. The writer it returns is the
// topic's live producer until Finish.
func (s *Store) Start(topicID, operationID string) (*Writer, error) {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the operation-output directory: %w", err)
	}
	w := &Writer{
		store: s,
		rec:   record{Version: fileVersion, TopicID: topicID, OperationID: operationID},
	}
	// Under the store's lock from the cut-off to the first persist, so a
	// previous producer cannot rewrite the file with its own record in
	// between and hand the new operation a replaced answer.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live == nil {
		s.live = map[string]*Writer{}
	}
	if prior := s.live[topicID]; prior != nil {
		// The previous operation's producer, if it is somehow still open,
		// is cut off: the file is the new operation's now.
		prior.detach()
		delete(s.live, topicID)
	}
	if err := w.persist(); err != nil {
		return nil, err
	}
	s.live[topicID] = w
	return w, nil
}

// Remove deletes the topic's file — topic deletion — and cuts off any live
// producer.
func (s *Store) Remove(topicID string) error {
	s.mu.Lock()
	if w := s.live[topicID]; w != nil {
		w.detach()
		delete(s.live, topicID)
	}
	s.mu.Unlock()
	if err := os.Remove(s.path(topicID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the operation output of %s: %w", topicID, err)
	}
	return nil
}

// Present reports whether this exact topic has retained operation output.
func (s *Store) Present(topicID string) (bool, error) {
	_, err := os.Stat(s.path(topicID))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect the operation output of %s: %w", topicID, err)
	}
	return true, nil
}

// Read is the replayable view of the operation's output. ErrNoOutput for a
// topic with no file; ErrReplaced when the file belongs to another
// operation.
func (s *Store) Read(topicID, operationID string) (View, error) {
	raw, err := os.ReadFile(s.path(topicID))
	if errors.Is(err, os.ErrNotExist) {
		return View{}, ErrNoOutput
	}
	if err != nil {
		return View{}, fmt.Errorf("read the operation output of %s: %w", topicID, err)
	}
	var rec record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return View{}, fmt.Errorf("decode the operation output of %s: %w", topicID, err)
	}
	if rec.OperationID != operationID {
		return View{}, ErrReplaced
	}
	return rec.view(), nil
}

// Follow subscribes to the live events of the topic's running operation.
// nil when no producer is live for that operation — the operation ended, and
// the file is all there is.
func (s *Store) Follow(topicID, operationID string) *Subscription {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.live[topicID]
	if w == nil || w.rec.OperationID != operationID {
		return nil
	}
	return w.subscribe()
}

func (r *record) view() View {
	v := View{OperationID: r.OperationID, HighWater: r.HighWater, Finished: r.Finished}
	for _, line := range r.Lines {
		v.Events = append(v.Events, protocol.OperationOutputEvent{
			OperationID: r.OperationID, Seq: line.Seq, Kind: protocol.OutputLine,
			Line: line.Text, Truncated: line.Truncated,
		})
	}
	if r.Transient != nil {
		v.Events = append(v.Events, protocol.OperationOutputEvent{
			OperationID: r.OperationID, Seq: r.Transient.Seq, Kind: protocol.OutputReplace,
			Line: r.Transient.Text, Truncated: r.Transient.Truncated,
		})
	}
	if len(v.Events) > 0 {
		v.Earliest = v.Events[0].Seq
	}
	return v
}

// Represented says whether a reader that last saw seq can resume from it:
// the sequence is still in the view. An overwritten transient, an evicted
// line or a sequence from the future is not.
func (v View) Represented(seq uint64) bool {
	for _, e := range v.Events {
		if e.Seq == seq {
			return true
		}
	}
	return false
}

// After is the view's events with a sequence above seq.
func (v View) After(seq uint64) []protocol.OperationOutputEvent {
	var out []protocol.OperationOutputEvent
	for _, e := range v.Events {
		if e.Seq > seq {
			out = append(out, e)
		}
	}
	return out
}

// Writer is one operation's producer: it takes the raw bytes preparation and
// the build emit, applies the line discipline, persists every event, and
// hands each to whoever follows.
type Writer struct {
	store *Store

	mu        sync.Mutex
	rec       record
	pendingCR bool
	// partial is the line under assembly. In memory only: an uncommitted
	// line is not part of any replay, and a file that carried it would carry
	// bytes no reader is ever served.
	partial []byte
	// partialTruncated remembers that the partial line lost its head to the
	// bound, so the line it becomes is marked.
	partialTruncated bool
	detached         bool
	subs             map[*Subscription]struct{}
	// failure is the first persistence error, reported by Finish: a file
	// that cannot be written is a node-state problem to log, not a reason
	// to stop a preparation.
	failure error
}

// Write takes a chunk of diagnostic output. Chunks are whatever the guest or
// the builder happened to emit; lines are assembled here.
func (w *Writer) Write(chunk []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.detached || w.rec.Finished {
		return
	}
	var events []protocol.OperationOutputEvent
	for _, b := range chunk {
		// A carriage return is held one byte: followed by a newline it is
		// part of that newline, and a \r\n split across two chunks must not
		// become a replace and then a line. Followed by anything else — a
		// redraw's first byte, or another carriage return — it lands.
		if w.pendingCR && b != '\n' {
			w.pendingCR = false
			events = append(events, w.replaceLine())
		}
		switch b {
		case '\n':
			w.pendingCR = false
			events = append(events, w.commitLine())
		case '\r':
			w.pendingCR = true
		default:
			w.consume(b)
		}
	}
	if len(events) > 0 {
		w.persistAndPublish(events)
	}
}

// consume adds one byte to the partial line. The bound is applied when the
// line lands (takeLine) and, so a line that never ends cannot grow without
// limit, whenever the buffer reaches twice the bound — amortised, so a
// multi-megabyte single-line build log costs one copy per bound's worth of
// bytes rather than one per byte.
func (w *Writer) consume(b byte) {
	w.partial = append(w.partial, b)
	if len(w.partial) >= 2*RetainedBytes {
		w.trimPartial()
	}
}

// trimPartial cuts the partial line to its final valid UTF-8 suffix within
// the bound and remembers that it did.
func (w *Writer) trimPartial() {
	if len(w.partial) <= RetainedBytes {
		return
	}
	w.partial = []byte(utf8Suffix(string(w.partial), RetainedBytes))
	w.partialTruncated = true
}

// takeLine hands over the partial line, bounded and marked, and starts the
// next one empty.
func (w *Writer) takeLine() (string, bool) {
	w.trimPartial()
	text, truncated := string(w.partial), w.partialTruncated
	w.partial, w.partialTruncated = w.partial[:0], false
	return text, truncated
}

// Finish commits a final partial line, marks the operation ended, and
// closes every follower: the file is complete from here. It answers with
// the first persistence failure the operation hit, if any.
func (w *Writer) Finish() error {
	w.mu.Lock()
	if w.detached || w.rec.Finished {
		err := w.failure
		w.mu.Unlock()
		return err
	}
	var events []protocol.OperationOutputEvent
	if w.pendingCR {
		w.pendingCR = false
		events = append(events, w.replaceLine())
	}
	if len(w.partial) > 0 || w.rec.Transient != nil {
		events = append(events, w.commitLine())
	}
	w.rec.Finished = true
	w.persistAndPublish(events)
	w.closeSubscribers()
	err := w.failure
	w.mu.Unlock()

	// The store's lock is taken with the writer's released: Follow holds
	// the store's while it takes a writer's, and the reverse order here
	// would be a deadlock waiting for a reader.
	w.store.mu.Lock()
	if w.store.live[w.rec.TopicID] == w {
		delete(w.store.live, w.rec.TopicID)
	}
	w.store.mu.Unlock()
	return err
}

// detach cuts a producer off from a file that is no longer its own — the
// topic was deleted or a newer operation started. Nothing it writes from
// here lands anywhere.
func (w *Writer) detach() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.detached = true
	w.closeSubscribers()
}
