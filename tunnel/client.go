package tunnel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// readChunk is how much is taken off a local connection at a time. It is a
// buffer size, not a protocol limit: a frame is emitted per read, so this only
// decides how finely the traffic is chopped.
const readChunk = 32 * 1024

// What one stream may have waiting for its local connection, and when having
// too much means the stream is finished.
//
// A bound is needed because a peer that sends faster than the local connection
// reads would otherwise fill this process's memory. Dropping the stream rather
// than waiting on it is what keeps the cost local: the socket carries every
// session on this node, and one connection that has stopped reading must not be
// able to hold up the terminals of all the others.
//
// What the bound cannot be is the whole test. Being behind and being stuck look
// identical at any one instant, and they are not the same thing: a machine under
// load deschedules the goroutine draining a stream for a few milliseconds, and a
// transfer that is going perfectly well piles up a megabyte in that time. Judged
// on depth alone, every large transfer on a busy machine is indistinguishable
// from a wedged client — which is what used to happen, and what it cost was the
// body of a response, truncated mid-flight with nothing to say why.
//
// So depth starts a clock rather than ending a stream. A stream over `backlog`
// is behind, which is allowed and ordinary; a stream that is over it and whose
// drain has taken nothing at all for `stall` is stuck, which is not. `ceiling`
// is the memory backstop underneath both: a drain making progress far slower
// than the socket delivers is still a drain this process cannot buy time for
// forever.
const (
	backlog = 1 << 20
	ceiling = 8 << 20
	stall   = 5 * time.Second
)

// perPayload is what a queued payload costs beyond its own bytes: the slice
// header holding it, the allocation's own rounding, and the entry in the list.
//
// Charged because the bound is memory and a payload's length is not all of what
// it takes. A peer is free to send frames carrying nothing at all — the format
// allows a zero-length data frame and there is no reason to refuse one — and a
// bound that counted only payload bytes would let an unlimited number of them
// queue up at no cost, which is the shape of a peer that fills this process's
// memory with frames that contain nothing. It also covers the honest version of
// the same thing: a local service that writes a byte at a time.
const perPayload = 64

// Client is the node side of the tunnel: it dials the hub and answers whatever
// the hub asks for by connecting to this node's own API.
type Client struct {
	// Hub is the WebSocket URL of the hub's tunnel endpoint.
	Hub string

	// Target is the address every stream is dialled against — this node's own
	// loopback API. Every stream goes to the same place: the hub is asking to
	// reach the node, and the node has exactly one thing to offer.
	Target string

	// Header is sent with the dial. It is how the node presents its credential
	// once enrollment issues one.
	Header http.Header

	// Uplink, if set, is where this connection is published so the node can
	// make its own requests of the hub over it.
	Uplink *Uplink

	Logger *slog.Logger
}

// Run dials the hub and serves streams until the context ends or the socket
// does. A dropped tunnel is a returned error, not a retry: reconnection policy
// belongs to whatever supervises the daemon, which can see the whole picture.
func (c *Client) Run(ctx context.Context) error {
	// A successful upgrade hijacks the connection and leaves the response body
	// nil, so there is nothing to close.
	ws, _, err := websocket.Dial(ctx, c.Hub, //nolint:bodyclose // see above
		&websocket.DialOptions{HTTPHeader: c.Header})
	if err != nil {
		return fmt.Errorf("dial hub %s: %w", c.Hub, err)
	}
	defer ws.CloseNow() //nolint:errcheck // best-effort teardown; Serve reports what went wrong

	return Serve(ctx, ws, c.Target, c.Logger, c.Uplink)
}

// Serve runs the node side of the tunnel over an already-connected socket.
//
// It is separate from Run so that whatever established the socket — a dial, an
// enrollment handshake, a test — is not this package's business.
//
// up is where this tunnel is published for as long as it lasts, so that the
// node can make requests of its hub on it. Nil is a node that only answers, and
// is what the tests driving the other direction pass.
func Serve(
	ctx context.Context,
	ws *websocket.Conn,
	target string,
	logger *slog.Logger,
	up *Uplink,
) error {
	return ServeWithReady(ctx, ws, target, logger, up, nil)
}

// ServeWithReady serves a tunnel and calls ready once, synchronously, after its
// uplink has been published. A nil ready disables notification. The callback must
// return promptly: enqueue work rather than waiting for a control response, since
// the read loop starts after it returns. Its context belongs to this connection
// and is canceled when the connection ends, independently of later reconnects.
func ServeWithReady(
	ctx context.Context,
	ws *websocket.Conn,
	target string,
	logger *slog.Logger,
	up *Uplink,
	ready func(context.Context),
) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if logger == nil {
		logger = slog.Default()
	}

	// A length prefix on the wire decides how much this process allocates, so
	// the transport is told the same limit the parser enforces.
	ws.SetReadLimit(HeaderSize + MaxPayload)

	m := &mux{
		ws:      ws,
		target:  target,
		log:     logger,
		cancel:  cancel,
		send:    make(chan Frame, 64),
		streams: make(map[uint32]*stream),
		next:    nodeOrigin,
		gone:    make(chan struct{}),
	}

	// Published for as long as this tunnel can carry anything, and withdrawn
	// the moment it cannot — before teardown rather than after it. A dial that
	// landed during teardown used to be handed a stream on a mux whose read
	// loop had already returned: nothing would ever close its queue, so the
	// goroutine carrying it blocked forever, `streaming.Wait` below never
	// returned, and Serve never returned — which is a node that stops
	// reconnecting after its first dropped socket.
	release := func() {}
	if up != nil {
		release = up.hold(m)
	}

	var writer sync.WaitGroup
	writer.Add(1)

	go func() {
		defer writer.Done()
		m.write(ctx)
	}()

	// Whatever happens below, this tunnel stops accepting and everything
	// waiting on it is woken. Deferred rather than written once after the read
	// loop, so a later edit cannot leave a path that skips it.
	defer m.stop()

	// The caller may omit notifications; no shared Uplink event is consumed here.
	if ready != nil {
		ready(ctx)
	}

	err := m.read(ctx)

	// Refuse new streams first, then stop handing this mux out, then tear down.
	// In that order there is no window in which a dial can start something that
	// teardown has already finished cleaning up.
	m.stop()
	release()

	// Order matters: stop the streams before the writer, so a stream that is
	// mid-copy finds a closed connection rather than a channel nobody reads.
	m.shutdown()
	cancel()
	writer.Wait()
	m.streaming.Wait()

	return err
}

// mux is one tunnel: a socket, the streams on it, and the frames going out.
type mux struct {
	ws     *websocket.Conn
	target string
	log    *slog.Logger
	cancel context.CancelFunc

	send chan Frame

	// streaming tracks the per-stream goroutines so Serve does not return
	// while one is still writing to the socket.
	streaming sync.WaitGroup

	// mu guards the table below. It used to need no lock, because the hub was
	// the only side that opened streams and so the read loop was the only place
	// one could begin or end. Dial changed that: it runs on whatever goroutine
	// wanted to reach the hub.
	mu sync.Mutex
	// streams holds both directions. One table rather than two because a frame
	// names a stream and nothing else — the reader would otherwise have to
	// consult the id's origin bit to know which table to look in, and get the
	// same answer either way.
	streams map[uint32]*stream
	// next is where the search for a free id starts. It walks the node's half
	// of the space, which is the half with the origin bit set.
	next uint32
	// mine is how many of the streams above this side opened, which is what the
	// guard against running out has to count: the table holds the hub's too.
	mine uint32
	// closed says this tunnel is finished and will carry nothing else. It is
	// what makes a dial racing teardown fail rather than hang.
	closed bool

	// gone is closed alongside it, and is what every emit waits on besides its
	// own context.
	//
	// A stream this side opened borrows the context of whoever dialled, and an
	// http.Transport detaches that from the request it was dialled for — so it
	// is never cancelled while the connection is pooled. Without this, an emit
	// meeting a full queue and a writer that has already stopped has nothing to
	// wake it: the goroutine holding this tunnel's last outstanding count never
	// finishes, and Serve waits on it forever. Which is the hang this file
	// already carries one fix for, reached by the other road.
	gone chan struct{}
}

// stop refuses any further streams from this side.
//
// Separate from shutdown, and before it: shutdown closes the queues that exist,
// and this is what stops another appearing behind it.
func (m *mux) stop() {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return
	}

	m.closed = true
	close(m.gone)
}

// stream is one connection the peer has opened, and the bytes waiting to be
// written to it in the order they arrived.
//
// A queue of its own rather than a buffered channel, because what has to be
// bounded is bytes and a channel counts messages — and because the decision this
// makes needs two facts a channel does not carry: how much is waiting, and when
// the drain last took any of it.
type stream struct {
	mu sync.Mutex
	// waiting is the payloads, oldest first. queued is their total size, kept
	// beside them so the bound is not a walk of the list on every frame.
	waiting [][]byte
	queued  int64
	// took is when the drain last took a payload, which is what says a stream is
	// alive. It starts at the stream's own beginning: a connection that has
	// never been given anything has not failed to take it.
	took time.Time
	// done is set when the peer is finished with this stream, which is what
	// stops the drain once it has emptied the queue.
	done bool
	// ready wakes the drain. It has room for one because it is a nudge rather
	// than a payload: the drain reads the queue itself, and one pending nudge
	// is enough to make it look again.
	ready chan struct{}
	// dropped is closed when the stream is dropped. Whoever writes the queue
	// to a local connection closes that connection then: its drain may be
	// blocked in a write the connection never takes, and would otherwise
	// never reach the end of the queue.
	dropped chan struct{}
}

// newStream returns a stream ready to be offered payloads.
func newStream() *stream {
	return &stream{took: time.Now(), ready: make(chan struct{}, 1), dropped: make(chan struct{})}
}

// drop ends a stream that fell behind: what is queued is discarded rather than
// delivered, and dropped is closed. Idempotent.
func (s *stream) drop() {
	s.mu.Lock()
	defer s.mu.Unlock()

	select {
	case <-s.dropped:
		return
	default:
	}
	s.waiting = nil
	s.queued = 0
	s.done = true
	close(s.dropped)
	s.wake()
}

// offer queues a payload without waiting, and reports false when this stream is
// to be dropped: it is stuck, or it is past what this process will hold for it.
//
// Never blocks. The caller is the read loop, and every other stream on the
// socket is waiting behind it.
func (s *stream) offer(payload []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	size := s.queued + cost(payload)
	if size > ceiling {
		return false
	}
	// Over the bound and nothing taken since before `stall`: not slow, stopped.
	// A drain that took so much as one payload in that time is making progress,
	// and progress is the whole difference.
	if size > backlog && time.Since(s.took) > stall {
		return false
	}

	s.waiting = append(s.waiting, payload)
	s.queued = size
	s.wake()

	return true
}

// cost is what one payload takes to hold, which is its bytes and its keep.
func cost(payload []byte) int64 {
	return int64(len(payload)) + perPayload
}

// wake nudges the drain. Called with mu held.
func (s *stream) wake() {
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// next takes the oldest payload, waiting for one if the queue is empty. It
// reports false when the queue is empty and the peer is done, and not before:
// bytes queued before the peer finished are still delivered. A dropped stream
// is the exception: drop discards the queue, so next reports false at once.
func (s *stream) next() ([]byte, bool) {
	for {
		s.mu.Lock()
		if len(s.waiting) > 0 {
			payload := s.waiting[0]
			s.waiting = s.waiting[1:]
			if len(s.waiting) == 0 {
				// Dropped rather than sliced, so an emptied queue does not hold
				// its whole backing array — and the megabyte that was in it —
				// alive behind a zero-length slice header.
				s.waiting = nil
			}
			s.queued -= cost(payload)
			s.took = time.Now()
			s.mu.Unlock()

			return payload, true
		}
		if s.done {
			s.mu.Unlock()

			return nil, false
		}
		s.mu.Unlock()

		<-s.ready
	}
}

// finish says the peer is done with this stream. It is idempotent, because both
// a close frame and the end of the socket say the same thing.
func (s *stream) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.done {
		return
	}
	s.done = true
	s.wake()
}

// depth is how much is waiting, for the log line that reports a drop.
func (s *stream) depth() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.queued
}

// write is the only goroutine that touches the socket's write side.
func (m *mux) write(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case f := <-m.send:
			if err := m.ws.Write(ctx, websocket.MessageBinary, Append(nil, f)); err != nil {
				// The socket is gone. Stopping the read loop is what turns
				// that into a returned error rather than a silent half-tunnel.
				m.log.Debug("tunnel write failed", "stream", f.Stream, "err", err)
				m.cancel()
				return
			}
		}
	}
}

// emit queues a frame, giving up if the tunnel is going down.
//
// Both a context and this tunnel's own end, because for a stream the node
// opened the context is the dialler's and an http.Transport keeps a pooled
// connection alive long after the request it was dialled for has gone. That
// leaves the context as no escape at all, and a queue nobody is draining as a
// wait with no end.
func (m *mux) emit(ctx context.Context, f Frame) {
	select {
	case m.send <- f:
	case <-ctx.Done():
	case <-m.gone:
	}
}

func (m *mux) read(ctx context.Context) error {
	var decoder Decoder

	for {
		kind, data, err := m.ws.Read(ctx)
		if err != nil {
			return closedNormally(ctx, err)
		}
		if kind != websocket.MessageBinary {
			return errors.New("tunnel: hub sent a text message; frames are binary")
		}

		frames, err := decoder.Push(data)
		if err != nil {
			return err
		}

		for _, f := range frames {
			if err := m.handle(ctx, f); err != nil {
				return err
			}
		}
	}
}

func (m *mux) handle(ctx context.Context, f Frame) error {
	switch f.Kind {
	case KindOpen:
		if openedByNode(f.Stream) {
			// An id out of this side's half, opened by the other. Whoever sent
			// it is allocating from a space that is not theirs, and the next
			// collision is a stream carrying two connections' bytes.
			return fmt.Errorf("tunnel: hub opened stream %d, which is the node's to open",
				f.Stream)
		}

		return m.open(ctx, f.Stream)

	case KindData:
		s, ok := m.stream(f.Stream)
		if !ok {
			// The local side ended first and the hub has not heard yet.
			m.log.Debug("data for an unknown stream", "stream", f.Stream)
			return nil
		}

		if !s.offer(f.Payload) {
			m.log.Warn("stream fell behind and was dropped",
				"stream", f.Stream, "queued", s.depth())
			// Nothing is sent to the hub here. Dropping the queue closes the
			// local connection, and the goroutine copying it back reports the
			// close — which keeps the read loop out of the write path, the
			// whole point of dropping this stream in the first place.
			s.drop()
			m.discard(f.Stream)
		}

	case KindClose:
		m.discard(f.Stream)
	}

	return nil
}

// stream looks one up.
func (m *mux) stream(id uint32) (*stream, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	s, ok := m.streams[id]

	return s, ok
}

// discard forgets a stream and ends it.
//
// Removal happens here and nowhere else, in both directions: a stream whose
// local side ended reports a close and waits to be told the same back, so the
// read loop is always the thing that takes it out of the table. That is what
// makes closing the queue exactly once safe without a second guard.
func (m *mux) discard(id uint32) {
	m.mu.Lock()
	s, ok := m.streams[id]
	delete(m.streams, id)
	if ok && openedByNode(id) {
		m.mine--
	}
	m.mu.Unlock()

	if !ok {
		return
	}

	s.finish()
}

func (m *mux) open(ctx context.Context, id uint32) error {
	m.mu.Lock()
	if _, exists := m.streams[id]; exists {
		m.mu.Unlock()

		// Two live connections on one id would interleave their bytes. There
		// is no recovering from a hub that does that.
		return fmt.Errorf("tunnel: hub reopened stream %d while it was still open", id)
	}
	s := newStream()
	m.streams[id] = s
	m.mu.Unlock()

	m.streaming.Add(1)
	go func() {
		defer m.streaming.Done()
		m.serve(ctx, id, s)
	}()

	return nil
}

// reserve takes a free id out of this side's half of the space for a stream
// this node is opening.
func (m *mux) reserve() (uint32, *stream, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed || m.mine >= maxStream {
		return 0, nil, false
	}

	// Every id in this side's half is either taken or free and that half is not
	// full, so this ends.
	for m.streams[m.next] != nil {
		m.next = nextNodeID(m.next)
	}

	id := m.next
	m.next = nextNodeID(id)
	s := newStream()
	m.streams[id] = s
	m.mine++

	// Counted here, under the same lock that refuses a closed tunnel, so that
	// no goroutine can be added after Serve has started waiting for them all —
	// which is a WaitGroup used the one way it is not allowed to be.
	m.streaming.Add(1)

	return id, s, true
}

// nextNodeID walks the node's half of the id space. Every id in it is nonzero,
// because the half begins at the origin bit.
func nextNodeID(id uint32) uint32 {
	if id == math.MaxUint32 {
		return nodeOrigin
	}

	return id + 1
}

// shutdown ends every stream still open. It runs after the read loop has
// returned, so nothing else can be adding to the table — but Dial may still be
// in flight, so the lock is taken anyway.
func (m *mux) shutdown() {
	m.mu.Lock()
	streams := m.streams
	m.streams = make(map[uint32]*stream)
	m.mine = 0
	m.mu.Unlock()

	for _, s := range streams {
		s.finish()
	}
}

// dial opens a stream to the hub and hands back the connection to write the
// request on.
//
// A pipe rather than a socket: there is nothing on this machine to connect to —
// the far end is the hub, down the tunnel — and the half returned here is an
// ordinary net.Conn, deadlines and all, which is what lets an http.Transport
// use it without knowing any of this is here.
func (m *mux) dial(ctx context.Context) (net.Conn, error) {
	id, s, ok := m.reserve()
	if !ok {
		// A tunnel that is going down, or the id space full. Both are the same
		// answer to a caller — there is no stream to be had — and saying so is
		// the difference between a request that fails now and one that waits
		// for its own deadline on a pipe nothing is reading.
		return nil, ErrNoTunnel
	}

	ours, theirs := net.Pipe()

	m.emit(ctx, Frame{Stream: id, Kind: KindOpen})

	go func() {
		defer m.streaming.Done()
		m.carry(ctx, id, s, ours)
	}()

	return theirs, nil
}

// serve terminates one stream the hub opened against the node's own API.
func (m *mux) serve(ctx context.Context, id uint32, s *stream) {
	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "tcp", m.target)
	if err != nil {
		m.log.Warn("stream could not reach the node API",
			"stream", id, "target", m.target, "err", err)
		m.emit(ctx, Frame{Stream: id, Kind: KindClose})

		// Drained rather than abandoned: the hub has not heard about the failure
		// yet, and whatever it sends in the meantime must not count against a
		// stream that no longer has anywhere to put it.
		for {
			if _, ok := s.next(); !ok {
				break
			}
		}

		return
	}

	m.carry(ctx, id, s, conn)
}

// carry moves one stream's bytes between the tunnel and a connection, whichever
// side opened it. The hub's streams end at a socket to the node's own API; the
// node's end at the pipe whoever called dial is writing on.
func (m *mux) carry(ctx context.Context, id uint32, s *stream, conn net.Conn) {
	var local sync.WaitGroup
	local.Add(2)

	// A dropped stream's connection is closed at once: the loop below may be
	// blocked writing to a connection that takes nothing.
	carried := make(chan struct{})
	go func() {
		defer local.Done()
		select {
		case <-s.dropped:
			_ = conn.Close()
		case <-carried:
		}
	}()

	go func() {
		defer local.Done()
		m.pump(ctx, id, conn)
	}()

	// The hub's bytes, in arrival order. A write failure does not end the loop:
	// what is queued still has to be taken, or the bytes in it stay held and
	// this goroutine never reaches the end of the stream.
	failed := false
	for {
		payload, ok := s.next()
		if !ok {
			break
		}

		if failed {
			continue
		}
		if _, err := conn.Write(payload); err != nil {
			m.log.Debug("local write failed", "stream", id, "err", err)
			failed = true
			_ = conn.Close() // unblocks pump
		}
	}

	_ = conn.Close()
	close(carried)
	local.Wait()
}

// pump copies the local connection's output back to the hub, and reports the
// stream closed when it ends.
func (m *mux) pump(ctx context.Context, id uint32, conn net.Conn) {
	buf := make([]byte, readChunk)

	for {
		n, err := conn.Read(buf)
		if n > 0 {
			m.emit(ctx, Frame{
				Stream:  id,
				Kind:    KindData,
				Payload: append([]byte(nil), buf[:n]...),
			})
		}
		if err != nil {
			break
		}
	}

	// Sent even when the hub is the side that closed first: it costs one frame,
	// and the alternative is tracking who spoke first for no benefit. A close
	// for a stream the hub has forgotten is a frame it ignores.
	m.emit(ctx, Frame{Stream: id, Kind: KindClose})
}

// closedNormally reports whether a read error is just the tunnel ending, which
// is not a failure: a cancelled context or a peer that said goodbye.
func closedNormally(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		// The read failed because the tunnel was told to stop, which is what
		// the caller asked for, not something to report back to them.
		return nil //nolint:nilerr // see above
	}

	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway:
		return nil
	}

	return fmt.Errorf("tunnel read: %w", err)
}
