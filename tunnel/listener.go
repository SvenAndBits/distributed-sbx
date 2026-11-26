package tunnel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"

	"github.com/coder/websocket"
)

// DefaultHost is where a listener opens its port. It should stay loopback: the
// port is the node's API without the node's authentication in front of it,
// because the hub adds the credential on the way through.
const DefaultHost = "127.0.0.1"

// maxStream is the largest stream id this side may allocate. Ids are reused as
// streams end, so it bounds how many may be open at once rather than how many a
// tunnel may ever carry.
//
// It stops below the origin bit because the ids above it are the node's to hand
// out, not this side's.
const maxStream = nodeOrigin - 1

// Listener is the hub's half of the tunnel: a local TCP port that behaves as if
// it were the node's own.
//
// Every connection to that port becomes a stream on the node's WebSocket, and
// the node terminates it against its own loopback API. Nothing above this knows
// a tunnel exists — the hub makes a plain HTTP request to 127.0.0.1:<port> —
// which is what would let a direct connection or an SSH forward drop in later
// without hub or daemon logic changing at all.
type Listener struct {
	tcp net.Listener
	log *slog.Logger

	// inbound carries the streams the *node* opened, for a caller that serves
	// them. It is the mirror of the port above: that one turns local
	// connections into streams, this one turns streams into local connections.
	//
	// The hub serves them in process rather than dialling its own API. It has
	// nothing to gain from the round trip — it is the thing being asked — and
	// the handler mounted on these connections is then reachable only from a
	// tunnel, which is the whole of the node's authentication: a stream on this
	// socket came from the node that dialled it and cannot have come from
	// anywhere else.
	inbound *streams

	send chan Frame

	// mu guards everything below it. Two goroutines reach the stream table: the
	// hub opens streams from the accept loop and the node ends them — and now
	// opens them — from the read loop.
	mu      sync.Mutex
	streams map[uint32]*hosted
	next    uint32
	// mine is how many of the streams above this side allocated. The id space
	// is split, so the guard against running out has to count this side's own
	// rather than the size of a table holding both.
	mine   uint32
	closed bool
	cancel context.CancelFunc

	// serving tracks the accept loop and the per-stream goroutines, so Serve
	// does not return while one of them is still writing to the socket.
	serving sync.WaitGroup
}

// hosted is one accepted local connection and the node's bytes waiting for it.
type hosted struct {
	conn  net.Conn
	queue *stream

	// ended says the node has closed this stream, so nothing more should be
	// queued for it and its end needs no reporting back.
	ended atomic.Bool
}

// finish tells the goroutine writing to the local connection that no more bytes
// are coming. The read loop says so when the node ends the stream, and teardown
// says so for whatever is left; both can be the one that gets there, which is
// why the queue's own finish is idempotent.
func (h *hosted) finish() {
	h.queue.finish()
}

// Listen opens the local port. Nothing is accepted on it until Serve runs, so a
// caller is free to publish the port first — connections wait in the backlog.
//
// host may be empty, which means loopback. The context bounds opening the port,
// not the life of the listener: Close is what ends that.
func Listen(ctx context.Context, host string, logger *slog.Logger) (*Listener, error) {
	if host == "" {
		host = DefaultHost
	}
	if logger == nil {
		logger = slog.Default()
	}

	// Port 0: the operating system picks a free one, so a hub can hold a tunnel
	// per node without managing a port range.
	var config net.ListenConfig

	tcp, err := config.Listen(ctx, "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return nil, fmt.Errorf("tunnel: listen on %s: %w", host, err)
	}

	return &Listener{
		tcp:     tcp,
		log:     logger,
		inbound: newStreams(tcp.Addr()),
		send:    make(chan Frame, 64),
		streams: make(map[uint32]*hosted),
		next:    1,
	}, nil
}

// Streams is what the node opened, as a listener to serve.
//
// A hub hands it to an `http.Server` carrying the handler a node is allowed to
// reach. Accepting is optional: a caller that never serves it costs the node a
// refused stream per report and nothing else, which is what the tests that only
// drive the other direction do.
func (l *Listener) Streams() net.Listener { return l.inbound }

// Port is the local port callers should address the node at.
func (l *Listener) Port() int {
	addr, ok := l.tcp.Addr().(*net.TCPAddr)
	if !ok {
		// net.Listen("tcp", …) hands back a *net.TCPAddr, or it did not listen
		// on TCP — and this did.
		panic("tunnel: listener is not on TCP")
	}

	return addr.Port
}

// OpenStreams is how many streams are open, which is worth being able to see.
func (l *Listener) OpenStreams() int {
	l.mu.Lock()
	defer l.mu.Unlock()

	return len(l.streams)
}

// Serve carries the tunnel over ws until the socket ends, the context does, or
// Close is called. The listener is finished when it returns.
func (l *Listener) Serve(ctx context.Context, ws *websocket.Conn) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()

		return net.ErrClosed
	}
	l.cancel = cancel
	l.mu.Unlock()

	// A length prefix on the wire decides how much this process allocates, so
	// the transport is told the same limit the parser enforces.
	ws.SetReadLimit(HeaderSize + MaxPayload)

	var writer sync.WaitGroup
	writer.Add(1)

	go func() {
		defer writer.Done()
		l.write(ctx, ws)
	}()

	l.serving.Add(1)

	go func() {
		defer l.serving.Done()
		l.accept(ctx)
	}()

	err := l.read(ctx, ws)

	// The read loop has returned, so nothing else can queue bytes for a stream:
	// this is the only point at which every remaining queue can safely be
	// closed. Then the socket's writer goes, once the streams that might still
	// be using it have.
	_ = l.Close()
	l.shutdown()
	l.serving.Wait()
	cancel()
	writer.Wait()

	return err
}

// Close shuts the port and stops the tunnel. It is safe to call more than once,
// and safe to call from outside Serve — which is what a hub does when the
// operator forgets a node.
//
// Streams are not touched here. Ending them is the read loop's business, and
// cancelling the context is what brings the read loop back.
func (l *Listener) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()

		return nil
	}
	l.closed = true
	cancel := l.cancel
	l.mu.Unlock()

	err := l.tcp.Close()
	if cancel != nil {
		cancel()
	}

	if err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("tunnel: close listener: %w", err)
	}

	return nil
}

// shutdown ends every stream still open. It runs after the read loop has
// returned, so nothing is queueing bytes any more.
func (l *Listener) shutdown() {
	// Whoever is serving the node's streams is told there are no more, so an
	// http.Server on them returns instead of blocking on an Accept that this
	// tunnel can no longer answer.
	_ = l.inbound.Close()

	l.mu.Lock()
	streams := l.streams
	l.streams = make(map[uint32]*hosted)
	l.mine = 0
	l.mu.Unlock()

	for _, s := range streams {
		s.ended.Store(true)
		s.finish()
		// Closed outright rather than half-closed: the tunnel is gone, so there
		// is nothing left for the local side to wait for.
		_ = s.conn.Close()
	}
}

// accept turns every local connection into a stream.
func (l *Listener) accept(ctx context.Context) {
	for {
		conn, err := l.tcp.Accept()
		if err != nil {
			// The only way out is Close, which is not a failure to report.
			return
		}

		id, s, ok := l.open(conn)
		if !ok {
			l.log.Warn("no stream id was free", "open", l.OpenStreams())
			_ = conn.Close()

			continue
		}

		l.emit(ctx, Frame{Stream: id, Kind: KindOpen})

		l.serving.Add(1)

		go func() {
			defer l.serving.Done()
			l.serve(ctx, id, s)
		}()
	}
}

// open registers a connection under a free stream id of this side's own.
func (l *Listener) open(conn net.Conn) (uint32, *hosted, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed || l.mine >= maxStream {
		return 0, nil, false
	}

	// Every id in this side's half is either taken or free and that half is not
	// full, so this ends.
	for l.streams[l.next] != nil {
		l.next = nextID(l.next)
	}

	id := l.next
	l.next = nextID(id)
	s := &hosted{conn: conn, queue: newStream()}
	l.streams[id] = s
	l.mine++

	return id, l.streams[id], true
}

// accepted registers a stream the node opened, under the id the node chose.
//
// The id is checked rather than trusted: it has to be one from the node's half
// of the space, and it has to be free. A node that reuses a live id would have
// two connections interleaving their bytes on it, which is not a state to
// recover from — so the stream is refused and the caller says so.
func (l *Listener) accepted(id uint32, conn net.Conn) (*hosted, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed || l.streams[id] != nil {
		return nil, false
	}

	l.streams[id] = &hosted{conn: conn, queue: newStream()}

	return l.streams[id], true
}

// nextID walks this side's half of the id space, skipping zero so that an unset
// stream field in a malformed frame is never mistaken for a live stream.
func nextID(id uint32) uint32 {
	if id >= maxStream {
		return 1
	}

	return id + 1
}

func (l *Listener) stream(id uint32) (*hosted, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	s, ok := l.streams[id]

	return s, ok
}

// forget takes a stream out of the table and reports whether it was still in it.
func (l *Listener) forget(id uint32) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	_, ok := l.streams[id]
	delete(l.streams, id)

	if ok && !openedByNode(id) {
		l.mine--
	}

	return ok
}

// read is the socket's read side: the node's frames, turned into local writes.
func (l *Listener) read(ctx context.Context, ws *websocket.Conn) error {
	var decoder Decoder

	for {
		kind, data, err := ws.Read(ctx)
		if err != nil {
			return closedNormally(ctx, err)
		}
		if kind != websocket.MessageBinary {
			return errors.New("tunnel: node sent a text message; frames are binary")
		}

		frames, err := decoder.Push(data)
		if err != nil {
			return err
		}

		for _, f := range frames {
			if err := l.handle(ctx, f); err != nil {
				return err
			}
		}
	}
}

func (l *Listener) handle(ctx context.Context, f Frame) error {
	switch f.Kind {
	case KindOpen:
		if !openedByNode(f.Stream) {
			// An id out of this side's half, opened by the other. Whoever sent
			// it is allocating from a space that is not theirs, and the next
			// collision is a stream carrying two connections' bytes.
			return fmt.Errorf("tunnel: the node opened stream %d, which is the hub's to open",
				f.Stream)
		}

		l.answer(ctx, f.Stream)

	case KindData:
		s, ok := l.stream(f.Stream)
		if !ok || s.ended.Load() {
			// The stream is over and the node has not heard yet.
			l.log.Debug("data for a stream that is not open", "stream", f.Stream)

			return nil
		}

		if !s.queue.offer(f.Payload) {
			l.log.Warn("stream fell behind and was dropped",
				"stream", f.Stream, "queued", s.queue.depth())
			// Nothing is sent to the node here. The queue is dropped and the
			// local connection closed — the goroutine writing to it may be
			// blocked in a write it never takes — and the goroutine copying it
			// back reports the close, which keeps the read loop out of the
			// write path, the whole point of dropping this stream in the first
			// place.
			s.queue.drop()
			_ = s.conn.Close()
			l.discard(f.Stream)
		}

	case KindClose:
		l.discard(f.Stream)
	}

	return nil
}

// answer takes a stream the node opened and hands it to whoever is serving
// them, as a connection.
//
// A pipe rather than a dial: the handler is in this process, so there is
// nothing to connect to and nothing gained by making the hub reach itself over
// TCP. The far half goes to the caller of Streams; this half is driven by the
// same serve and pump the accept loop uses, so a node-originated stream is read
// and written by exactly the code that already carries every other one.
//
// A refusal is a close and a log line, never an error: the node asking for
// something this hub is not serving is the node being ahead of it — a hub that
// dropped the whole tunnel over it would take every terminal on the machine
// down with the report.
func (l *Listener) answer(ctx context.Context, id uint32) {
	ours, theirs := net.Pipe()

	s, ok := l.accepted(id, ours)
	if !ok {
		l.log.Warn("stream could not be accepted", "stream", id)
		_ = ours.Close()
		_ = theirs.Close()
		l.emit(ctx, Frame{Stream: id, Kind: KindClose})

		return
	}

	if !l.inbound.offer(theirs) {
		l.log.Warn("nothing is serving the streams this node opens", "stream", id)
		l.forget(id)
		_ = ours.Close()
		_ = theirs.Close()
		l.emit(ctx, Frame{Stream: id, Kind: KindClose})

		return
	}

	l.serving.Add(1)

	go func() {
		defer l.serving.Done()
		l.serve(ctx, id, s)
	}()
}

// discard ends a stream the node is done with. Only the read loop calls it, so
// it cannot race the offer above.
func (l *Listener) discard(id uint32) {
	s, ok := l.stream(id)
	if !ok {
		return
	}

	s.ended.Store(true)
	s.finish()
}

// serve carries one local connection for as long as it lasts.
func (l *Listener) serve(ctx context.Context, id uint32, s *hosted) {
	var local sync.WaitGroup
	local.Add(1)

	go func() {
		defer local.Done()
		l.pump(ctx, id, s)
	}()

	// The node's bytes, in arrival order. A write failure does not end the loop:
	// what is queued still has to be taken, or the bytes in it stay held and
	// this goroutine never reaches the end of the stream.
	failed := false
	for {
		payload, ok := s.queue.next()
		if !ok {
			break
		}

		if failed {
			continue
		}
		if _, err := s.conn.Write(payload); err != nil {
			l.log.Debug("local write failed", "stream", id, "err", err)
			failed = true
			_ = s.conn.Close() // unblocks pump
		}
	}

	// Half-closed rather than closed: an HTTP response with no content length
	// ends at end-of-file, so the client has to see one on a connection it can
	// still be finishing its own side of. Everything the node sent has already
	// gone out above, in order, so the file ends exactly where it should.
	//
	// A pipe has no half to close — it is the in-process end of a stream the
	// node opened, not a socket — so that one is closed outright. It has to be:
	// the far half is an http.Server that would otherwise sit waiting for a
	// request that is never coming, and pump below would wait on it forever.
	if !failed {
		if closer, ok := s.conn.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite()
		} else {
			_ = s.conn.Close()
		}
	}

	local.Wait()
	_ = s.conn.Close()
	l.forget(id)
}

// pump copies the local connection's output to the node, and reports the stream
// closed when it ends.
func (l *Listener) pump(ctx context.Context, id uint32, s *hosted) {
	buf := make([]byte, readChunk)

	for {
		n, err := s.conn.Read(buf)
		if n > 0 {
			l.emit(ctx, Frame{
				Stream:  id,
				Kind:    KindData,
				Payload: append([]byte(nil), buf[:n]...),
			})
		}
		if err != nil {
			break
		}
	}

	// The local side is gone, so nothing is left to deliver to it. Saying so is
	// what makes the other end close its own.
	//
	// Sent even when the node closed first, which is not a wasted frame: a
	// stream the *node* opened is one the node is waiting to be told the end of,
	// because its side is only taken out of its table by its read loop. Staying
	// quiet there left it blocked on a queue nothing would ever close, holding
	// an id and a goroutine for the life of the tunnel — once per report whose
	// caller went away first, which is every idle connection that times out.
	// A close for a stream the other end has already forgotten is a frame it
	// ignores, which is the cheaper mistake by far.
	l.emit(ctx, Frame{Stream: id, Kind: KindClose})
}

// write is the only goroutine that touches the socket's write side.
func (l *Listener) write(ctx context.Context, ws *websocket.Conn) {
	for {
		select {
		case <-ctx.Done():
			return
		case f := <-l.send:
			if err := ws.Write(ctx, websocket.MessageBinary, Append(nil, f)); err != nil {
				// The socket is gone. Stopping the read loop is what turns that
				// into a returned error rather than a silent half-tunnel.
				l.log.Debug("tunnel write failed", "stream", f.Stream, "err", err)
				_ = l.Close()

				return
			}
		}
	}
}

// emit queues a frame, giving up if the tunnel is going down.
func (l *Listener) emit(ctx context.Context, f Frame) {
	select {
	case l.send <- f:
	case <-ctx.Done():
	}
}
