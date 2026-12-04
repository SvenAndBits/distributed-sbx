//go:build sandboxvm

package vm

import (
	"bytes"
	"context"
	"log/slog"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// denyReader tails one running sandbox's system log, parses the fork's deny
// events off it, sums them per destination, and hands the running total to the
// manager's deny handler. One reader belongs to one sandbox: the manager starts
// it when a VM becomes attached and stops it when the VM goes, so a topic's
// denials are the topic's by construction (one VM per topic — attribution is
// free).
//
// It reports the whole aggregate each time it changes, not a delta: the hub
// keeps the latest per topic, and a fresh full picture is what replaces the last
// cleanly across a reset or a reconnect.
type denyReader struct {
	topic     string
	sb        attachedSandbox
	agg       *DenyAggregator
	onDenials func(topic string, hosts []protocol.DeniedHost, saturation *protocol.DenialSaturation)
	onNotice  func(protocol.Notice)
	log       *slog.Logger

	cancel context.CancelFunc
	done   chan struct{}
}

// startDenyReader launches a reader against a live sandbox and returns a handle
// whose stop() waits for the goroutine to finish.
func startDenyReader(
	topic string,
	sb attachedSandbox,
	onDenials func(string, []protocol.DeniedHost, *protocol.DenialSaturation),
	onNotice func(protocol.Notice),
	logger *slog.Logger,
) *denyReader {
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &denyReader{
		topic:     topic,
		sb:        sb,
		agg:       NewDenyAggregator(nil),
		onDenials: onDenials,
		onNotice:  onNotice,
		log:       logger,
		cancel:    cancel,
		done:      make(chan struct{}),
	}
	go r.run(ctx)
	return r
}

// stop cancels the reader and waits for it to release the log stream.
func (r *denyReader) stop() {
	r.cancel()
	<-r.done
}

// run consumes the sandbox's system log until the context is cancelled. It
// resumes from the last cursor if the stream ends — the SDK closes a stream at
// EOF even under Follow when the underlying file is rotated — so a rotation
// does not restart the tally from the top and does not double-count.
//
// Rotation is handled by the cursor rather than verified: this code has not
// been run against a runtime that actually rotates the system log, so the
// resume path is the honest best effort, not a proven one.
func (r *denyReader) run(ctx context.Context) {
	defer close(r.done)

	var cursor string
	var partial []byte
	for ctx.Err() == nil {
		opts := microsandbox.LogStreamOptions{
			Sources: []microsandbox.LogSource{microsandbox.LogSourceSystem},
			Follow:  true,
		}
		if cursor != "" {
			opts.FromCursor = cursor
		}

		stream, err := r.sb.LogStream(ctx, opts)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			r.log.Warn("deny reader: opening the log stream", "topic", r.topic, "err", err)
			return
		}

		ended, progressed := r.consume(ctx, stream, &cursor, &partial)
		if closeErr := stream.Close(); closeErr != nil {
			r.log.Warn("deny reader: closing the log stream", "topic", r.topic, "err", closeErr)
		}
		if !ended || !progressed {
			// Context cancelled or a fatal already logged; or an immediate EOF
			// that read nothing. Reopening on a no-progress EOF would be a tight
			// loop against a stream that has nothing to give, so it stops
			// instead — a following stream that had entries is the only case
			// worth resuming from the cursor.
			return
		}
	}
}

// consume reads entries until the stream ends or the context is cancelled. It
// returns whether the stream ended on its own (as opposed to a cancel or a
// receive error) and whether it read at least one entry this round. It advances
// *cursor and carries a *partial line between entries, since a log entry is not
// guaranteed to be a whole line.
func (r *denyReader) consume(
	ctx context.Context,
	stream *microsandbox.LogStreamHandle,
	cursor *string,
	partial *[]byte,
) (ended, progressed bool) {
	for {
		entry, err := stream.Recv(ctx)
		if err != nil {
			if ctx.Err() == nil {
				r.log.Warn("deny reader: reading the log stream", "topic", r.topic, "err", err)
			}
			return false, progressed
		}
		if entry == nil {
			// nil is EOF; a resume is worth it only if we are still wanted and
			// this round actually made progress.
			return ctx.Err() == nil, progressed
		}
		progressed = true
		*cursor = entry.Cursor
		if r.ingest(append(*partial, entry.Data...), partial) && r.onDenials != nil { // Only a configured denial consumer receives aggregates.
			r.onDenials(r.topic, r.agg.Snapshot(), r.agg.Saturation())
		}
	}
}

// ingest splits accumulated bytes on newlines, folds each complete line into the
// aggregator, keeps the trailing incomplete line in *partial, and reports
// whether any deny event was observed.
func (r *denyReader) ingest(buf []byte, partial *[]byte) bool {
	changed := false
	for {
		nl := bytes.IndexByte(buf, '\n')
		if nl < 0 {
			break
		}
		if e := ParseDenyLine(string(buf[:nl])); e != nil {
			r.agg.Observe(e)
			changed = true
		}
		// A manager without a notice consumer still aggregates packet denials.
		if r.onNotice != nil {
			if e := ParsePolicyRejectionLine(string(buf[:nl])); e != nil {
				r.onNotice(e.Notice(r.topic))
			}
		}
		buf = buf[nl+1:]
	}
	*partial = append((*partial)[:0], buf...)
	return changed
}
