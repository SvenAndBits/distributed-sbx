package tunnel

import (
	"net"
	"sync"
)

// waiting is how many node-originated streams may sit accepted-but-not-served
// before the next one is refused.
//
// It is small on purpose. A hub that is not keeping up with a node's reports
// has a problem that a longer queue postpones rather than solves, and the read
// loop carrying every session on that machine must never wait on it.
const waiting = 16

// streams is one tunnel's node-originated streams, presented as a net.Listener
// so that an ordinary http.Server can be the thing that answers them.
//
// The alternative was for the hub to dial its own API and proxy, which costs a
// round trip to reach a handler already in this process — and would have put
// the node's reports on the same port as the operator's, where they would have
// needed a credential of their own to be told apart. Arriving here instead,
// they are already told apart: this listener yields streams from exactly one
// tunnel, so the node they came from is not a claim in a request but a property
// of the connection.
type streams struct {
	// addr is the tunnel's own port. A net.Listener has to name an address, and
	// this is the honest one: it is where this tunnel is, even though nothing
	// dials it to get here.
	addr net.Addr

	in chan net.Conn

	closing sync.Once
	done    chan struct{}
}

func newStreams(addr net.Addr) *streams {
	return &streams{
		addr: addr,
		in:   make(chan net.Conn, waiting),
		done: make(chan struct{}),
	}
}

// Accept waits for the node to open a stream.
func (s *streams) Accept() (net.Conn, error) {
	select {
	case conn := <-s.in:
		return conn, nil
	case <-s.done:
		return nil, net.ErrClosed
	}
}

// Close stops accepting. It is what makes an http.Server serving this return
// when the tunnel ends, and it is safe to call more than once.
func (s *streams) Close() error {
	s.closing.Do(func() { close(s.done) })

	return nil
}

func (s *streams) Addr() net.Addr { return s.addr }

// offer queues a stream for whoever is accepting, and reports false rather than
// waiting when nobody is or the queue is full.
//
// Never blocking is the point: the caller is the tunnel's read loop, which
// carries every session on the machine. A report that cannot be handed over is
// worth losing; a terminal that stops redrawing because a report could not be
// is not.
func (s *streams) offer(conn net.Conn) bool {
	select {
	case <-s.done:
		return false
	default:
	}

	select {
	case s.in <- conn:
	default:
		return false
	}

	// Checked again, because Close may have happened between the two: a stream
	// left in the queue of a listener nobody is accepting any more is one
	// nothing will ever close, and the node would wait on it until it gave up.
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}
