package fleetagent

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
)

// Public snapshots use the hub's 1 MiB metadata budget. This envelope budget
// permits JSON/base64 overhead; individual SSH packets retain the 256 KiB bound.
const MaxBrokerFrame = 2 << 20

// Only local retirement produces this error; transport failures remain distinct.
var errPeerRetired = fmt.Errorf("fleet broker retired: %w", net.ErrClosed)

func readBrokerFrame(r io.Reader) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, transportError(err)
	}
	n := binary.BigEndian.Uint32(header[:])
	// Caller allocation bound: validate the length before allocating JSON bytes.
	if n == 0 || n > MaxBrokerFrame {
		return nil, fmt.Errorf("fleet broker frame must contain 1–%d bytes", MaxBrokerFrame)
	}
	data := make([]byte, int(n))
	_, err := io.ReadFull(r, data)
	return data, transportError(err)
}

func writeBrokerFrame(w io.Writer, data []byte) error {
	if len(data) == 0 || len(data) > MaxBrokerFrame {
		return fmt.Errorf("fleet broker frame must contain 1–%d bytes", MaxBrokerFrame)
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(data)))
	_, err := io.Copy(w, io.MultiReader(bytes.NewReader(header[:]), bytes.NewReader(data)))
	return transportError(err)
}

// Packet belongs to the private node/guest stream, not the SSH wire protocol.
// IDs correlate simultaneous clients without serializing approval waits.
type Packet struct {
	ID        uint64         `json:"id"`
	Reply     bool           `json:"reply,omitempty"`
	Ack       bool           `json:"ack,omitempty"`
	Cancel    bool           `json:"cancel,omitempty"`
	Retire    bool           `json:"retire,omitempty"`
	Operation string         `json:"operation,omitempty"`
	Machine   string         `json:"machine,omitempty"`
	Client    string         `json:"client,omitempty"`
	Data      []byte         `json:"data,omitempty"`
	Targets   []fleet.Target `json:"targets,omitempty"`
	Path      string         `json:"path,omitempty"`
	Failed    bool           `json:"failed,omitempty"`
}

type Peer struct {
	conn          net.Conn
	ctx           context.Context
	cancel        context.CancelFunc
	write         sync.Mutex
	retiring      bool // protected by write; no packets may follow the retirement frame
	mu            sync.Mutex
	next          uint64
	pending       map[uint64]chan Packet
	incoming      map[uint64]*incomingOperation
	done          chan struct{}
	err           error
	remoteRetired bool // protected by mu; a retirement frame or clean EOF was received
}

// An open remains owned by the incoming operation until its caller acknowledges
// receipt. Cancellation, a lost reply, or stream retirement must close it.
type incomingOperation struct {
	cancel   context.CancelFunc
	resolved chan bool // true: receipt acknowledged; false: caller abandoned it
}

// NewPeer owns conn. The owner must Close to join all incoming handlers.
func NewPeer(parent context.Context, conn net.Conn, handle func(context.Context, Packet) (Packet, error)) *Peer {
	ctx, cancel := context.WithCancel(parent)
	p := &Peer{conn: conn, ctx: ctx, cancel: cancel, pending: make(map[uint64]chan Packet), incoming: make(map[uint64]*incomingOperation), done: make(chan struct{})}
	go p.run(ctx, handle)
	return p
}

func (p *Peer) Done() <-chan struct{} { return p.done }

func (p *Peer) fail(err error) {
	// Owner retirement rejects queued sends without inventing a transport failure.
	if errors.Is(err, errPeerRetired) {
		return
	}
	p.mu.Lock()
	p.err = errors.Join(p.err, err)
	p.mu.Unlock()
	p.cancel()
}

func (p *Peer) Close() error {
	// Keep reading until the other peer observes retirement and closes its side.
	// Closing TCP first can break its in-flight replies and client cleanup calls.
	// Do not cancel on a failed final write before the reader classifies remote EOF.
	sendErr := p.send(Packet{Retire: true})
	timer := time.NewTimer(FrameTimeout)
	defer timer.Stop()
	select {
	case <-p.done:
	case <-timer.C:
		p.fail(errors.New("fleet broker retirement timed out"))
	}
	err := closeConn(p.conn)
	<-p.done
	p.mu.Lock()
	remoteRetired := p.remoteRetired
	p.mu.Unlock()
	// A remote close can reach the kernel before the reader reports its clean EOF.
	// Only confirmed remote retirement makes this final disconnected write expected;
	// read failures, truncated frames and backend cleanup failures remain errors.
	if errors.Is(sendErr, errPeerRetired) || (remoteRetired && clientDisconnected(sendErr)) {
		sendErr = nil
	}
	if sendErr != nil {
		p.fail(sendErr)
	}
	p.mu.Lock()
	failure := p.err
	p.mu.Unlock()
	return errors.Join(err, failure)
}

func (p *Peer) send(packet Packet) error {
	data, err := json.Marshal(packet)
	if err != nil {
		return transportError(err)
	}
	p.write.Lock()
	defer p.write.Unlock()
	// Owner retirement must stop queued replies and cleanup RPCs before they write.
	if p.retiring || p.ctx.Err() != nil {
		return errPeerRetired
	}
	p.retiring = packet.Retire
	if err := p.conn.SetWriteDeadline(time.Now().Add(FrameTimeout)); err != nil {
		if p.ctx.Err() != nil {
			return errPeerRetired
		}
		return transportError(err)
	}
	err = writeBrokerFrame(p.conn, data)
	// A canceled owner closes its connection to interrupt an in-flight write.
	if err != nil && p.ctx.Err() != nil {
		return errPeerRetired
	}
	return err
}

func (p *Peer) Call(ctx context.Context, packet Packet) (Packet, error) {
	p.mu.Lock()
	// Caller resource bound: one pending call per bounded guest/client operation.
	if len(p.pending) >= 2*MaxClients {
		p.mu.Unlock()
		return Packet{}, errors.New("fleet broker pending request limit reached")
	}
	p.next++
	packet.ID = p.next
	response := make(chan Packet, 2) // Normal reply and correlated cancellation acknowledgement.
	p.pending[packet.ID] = response
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.pending, packet.ID); p.mu.Unlock() }()
	if err := p.send(packet); err != nil {
		p.fail(err) // A partial frame cannot leave this stream reusable.
		return Packet{}, err
	}
	select {
	case reply := <-response:
		// The remote operation can expire before the caller's own deadline.
		// A retirement acknowledgement is never a successful agent response.
		if reply.Cancel {
			return Packet{}, errors.New("fleet broker operation was cancelled")
		}
		if err := p.send(Packet{ID: packet.ID, Ack: true}); err != nil {
			p.fail(err)
			return Packet{}, err
		}
		if reply.Failed {
			return Packet{}, errors.New("fleet broker request failed")
		}
		return reply, nil
	case <-ctx.Done():
		// Keep correlation until remote cleanup is acknowledged. In particular,
		// a normal open reply racing the deadline is not an accepted session.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), MetadataTimeout)
		defer cancel()
		if err := p.send(Packet{ID: packet.ID, Cancel: true}); err != nil {
			p.fail(err)
			return Packet{}, errors.Join(ctx.Err(), err)
		}
		for {
			select {
			case reply := <-response:
				if !reply.Cancel {
					continue
				}
				if reply.Failed {
					return Packet{}, errors.Join(ctx.Err(), errors.New("fleet broker cancellation cleanup failed"))
				}
				return Packet{}, transportError(ctx.Err())
			case <-cleanup.Done():
				// No confirmed cancellation means the stream must retire all of
				// its operations, not retain an unclaimed remote socket forever.
				p.fail(cleanup.Err())
				return Packet{}, errors.Join(ctx.Err(), cleanup.Err())
			case <-p.ctx.Done():
				return Packet{}, errors.Join(ctx.Err(), net.ErrClosed)
			}
		}
	case <-p.ctx.Done():
		return Packet{}, net.ErrClosed
	}
}

func (p *Peer) run(ctx context.Context, handle func(context.Context, Packet) (Packet, error)) {
	defer close(p.done)
	stop := closeOnCancel(ctx, p.conn)
	defer func() {
		if err := stop(); err != nil {
			p.fail(err)
		}
	}()
	var workers sync.WaitGroup
	defer workers.Wait()
	defer p.cancel()
	slots := make(chan struct{}, 2*MaxClients)
	for {
		if err := p.conn.SetReadDeadline(time.Time{}); err != nil {
			if p.ctx.Err() == nil {
				p.fail(err)
			}
			return
		}
		var first [1]byte
		if _, err := io.ReadFull(p.conn, first[:]); err != nil {
			// A clean end between frames retires the helper; a truncated frame
			// below is still a transport failure, not a successful shutdown.
			if p.ctx.Err() == nil && !errors.Is(err, io.EOF) {
				p.fail(err)
			}
			if errors.Is(err, io.EOF) {
				p.mu.Lock()
				p.remoteRetired = true
				p.mu.Unlock()
			}
			return
		}
		if err := p.conn.SetReadDeadline(time.Now().Add(FrameTimeout)); err != nil {
			if p.ctx.Err() == nil {
				p.fail(err)
			}
			return
		}
		data, err := readBrokerFrame(io.MultiReader(bytes.NewReader(first[:]), p.conn))
		if err != nil {
			if p.ctx.Err() == nil {
				p.fail(err)
			}
			return
		}
		var packet Packet
		if json.Unmarshal(data, &packet) != nil {
			p.fail(errors.New("invalid Fleet broker packet"))
			return
		}
		if packet.Retire {
			p.mu.Lock()
			p.remoteRetired = true
			p.mu.Unlock()
			return
		}
		if packet.ID == 0 {
			p.fail(errors.New("invalid Fleet broker packet"))
			return
		}
		if packet.Reply {
			p.mu.Lock()
			response := p.pending[packet.ID]
			p.mu.Unlock()
			// A timed-out call can have a late reply; never replay or reassign it.
			if response != nil {
				select {
				case response <- packet:
				default:
					p.fail(errors.New("duplicate Fleet broker reply"))
					return
				}
			}
			continue
		}
		if packet.Ack || packet.Cancel {
			p.mu.Lock()
			operation := p.incoming[packet.ID]
			p.mu.Unlock()
			// Control packets can arrive after an already retired operation.
			// IDs are never reassigned to another operation on this stream.
			if operation != nil {
				if packet.Cancel {
					operation.cancel()
				}
				select {
				case operation.resolved <- packet.Ack && !packet.Cancel:
				default:
				}
			}
			continue
		}
		// Caller resource bound: do not create unlimited request handlers.
		select {
		case slots <- struct{}{}:
		default:
			p.fail(errors.New("fleet broker handler limit reached"))
			return
		}
		operationCtx, cancel := context.WithTimeout(ctx, OperationTimeout)
		operation := &incomingOperation{cancel: cancel, resolved: make(chan bool, 1)}
		p.mu.Lock()
		if p.incoming[packet.ID] != nil {
			p.mu.Unlock()
			cancel()
			<-slots
			p.fail(errors.New("duplicate fleet broker operation"))
			return
		}
		p.incoming[packet.ID] = operation
		p.mu.Unlock()
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() { <-slots }()
			defer cancel()
			defer func() { p.mu.Lock(); delete(p.incoming, packet.ID); p.mu.Unlock() }()
			reply, err := handle(operationCtx, packet)
			var failedCleanup *abandonedSessionError
			if errors.As(err, &failedCleanup) {
				p.fail(err)
			}
			reply.ID = packet.ID
			reply.Reply = true
			reply.Failed = err != nil
			if operationCtx.Err() == nil {
				if err := p.send(reply); err != nil {
					if p.ctx.Err() == nil {
						p.fail(err)
					}
				}
			}
			accepted := false
			select {
			case accepted = <-operation.resolved:
			case <-operationCtx.Done():
			}
			if accepted {
				return
			}
			cleanup, stopCleanup := context.WithTimeout(context.WithoutCancel(operationCtx), MetadataTimeout)
			defer stopCleanup()
			var cleanupErr error
			// Abandoning a close response does not turn a failed backend close
			// into confirmed retirement. Preserve it on the owning peer as well.
			if packet.Operation == "close" && err != nil {
				cleanupErr = err
			}
			if packet.Operation == "open" && reply.Client != "" {
				_, cleanupErr = handle(cleanup, Packet{Operation: "close", Client: reply.Client})
			}
			if errors.As(err, &failedCleanup) {
				cleanupErr = errors.Join(cleanupErr, err)
			}
			if p.ctx.Err() == nil {
				if sendErr := p.send(Packet{ID: packet.ID, Reply: true, Cancel: true, Failed: cleanupErr != nil}); sendErr != nil {
					p.fail(sendErr)
				}
			}
			if cleanupErr != nil {
				p.fail(cleanupErr)
			}
		}()
	}
}

type brokerSession struct {
	peer   *Peer
	client string
}

func (s *brokerSession) Handle(ctx context.Context, data []byte) ([]byte, error) {
	p, err := s.peer.Call(ctx, Packet{Operation: "request", Client: s.client, Data: data})
	return p.Data, err
}

func (s *brokerSession) Close(ctx context.Context) error {
	// Stream retirement cancels every client in the node broker. There is no
	// surviving per-client transport to close after that owner has retired.
	select {
	case <-s.peer.ctx.Done():
		return nil
	default:
	}
	_, err := s.peer.Call(ctx, Packet{Operation: "close", Client: s.client})
	return err
}

// RemoteOpen binds each protected guest socket to an independent node session.
func RemoteOpen(peer *Peer) Open {
	return func(ctx context.Context, machine string) (Session, error) {
		p, err := peer.Call(ctx, Packet{Operation: "open", Machine: machine})
		if err != nil {
			return nil, err
		}
		if p.Client == "" {
			return nil, errors.New("fleet broker returned no client identity")
		}
		return &brokerSession{peer: peer, client: p.Client}, nil
	}
}

// Broker serves node-derived sessions. Closing one client cancels only that
// client's pending approval; closing the stream cancels all of its clients.
type Broker struct {
	Open        Open
	mu          sync.Mutex
	next        uint64
	clients     map[string]*brokerClient
	opening     map[string]context.CancelFunc
	closed      bool
	retirements map[string]*brokerRetirement
}

type abandonedSessionError struct{ err error }

func (e *abandonedSessionError) Error() string {
	return "retire abandoned fleet session: " + e.err.Error()
}
func (e *abandonedSessionError) Unwrap() error { return e.err }

type brokerClient struct {
	session Session
	ctx     context.Context
	cancel  context.CancelFunc
	serial  sync.Mutex
}

// Only Broker.Close's captured clients receive retirement records. An abandoned
// open can join that exact cleanup transaction without treating unknown IDs as
// successfully closed or replacing an earlier backend failure.
type brokerRetirement struct {
	client *brokerClient
	once   sync.Once
	done   chan struct{}
	err    error // published by done
}

func (r *brokerRetirement) perform(ctx context.Context) {
	r.once.Do(func() { r.err = r.client.session.Close(ctx); close(r.done) })
}

func (r *brokerRetirement) wait(ctx context.Context) error {
	// A completed transaction's original result takes precedence over a later
	// caller deadline; failure custody cannot become an unrelated timeout.
	select {
	case <-r.done:
		return transportError(r.err)
	default:
	}
	select {
	case <-r.done:
		return transportError(r.err)
	case <-ctx.Done():
		return transportError(ctx.Err())
	}
}

func (b *Broker) Handle(ctx context.Context, packet Packet) (Packet, error) {
	if packet.Operation == "open" {
		opening, cancelOpen := context.WithCancel(ctx)
		defer cancelOpen()
		b.mu.Lock()
		// Capacity includes in-flight acquisitions; no network call holds mu.
		if b.closed {
			b.mu.Unlock()
			return Packet{}, errors.New("fleet broker is closed")
		}
		if len(b.clients)+len(b.opening) >= MaxClients {
			b.mu.Unlock()
			return Packet{}, fmt.Errorf("fleet broker client limit is %d", MaxClients)
		}
		b.next++
		id := strconv.FormatUint(b.next, 10)
		if b.opening == nil {
			b.opening = make(map[string]context.CancelFunc)
		}
		b.opening[id] = cancelOpen
		b.mu.Unlock()
		session, err := b.Open(opening, packet.Machine)
		b.mu.Lock()
		delete(b.opening, id)
		if err != nil {
			b.mu.Unlock()
			return Packet{}, err
		}
		// Caller cancellation and broker retirement cannot publish a late open.
		if b.closed || opening.Err() != nil {
			b.mu.Unlock()
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), MetadataTimeout)
			defer stop()
			if err := session.Close(cleanup); err != nil {
				return Packet{}, &abandonedSessionError{err: err}
			}
			return Packet{}, net.ErrClosed
		}
		if b.clients == nil {
			b.clients = make(map[string]*brokerClient)
		}
		life, cancel := context.WithCancel(context.WithoutCancel(ctx))
		b.clients[id] = &brokerClient{session: session, ctx: life, cancel: cancel}
		b.mu.Unlock()
		return Packet{Client: id}, nil
	}
	b.mu.Lock()
	client := b.clients[packet.Client]
	retirement := b.retirements[packet.Client]
	if packet.Operation == "close" {
		delete(b.clients, packet.Client)
	}
	b.mu.Unlock()
	if client == nil {
		// Cleanup ownership, not an unknown-ID fallback: the broker already
		// captured this specific session and retains its actual close result.
		if packet.Operation == "close" && retirement != nil {
			return Packet{}, retirement.wait(ctx)
		}
		return Packet{}, errors.New("unknown Fleet broker client")
	}
	if packet.Operation == "close" {
		client.cancel()
		return Packet{}, transportError(client.session.Close(ctx))
	}
	if packet.Operation != "request" {
		return Packet{}, errors.New("unsupported Fleet broker operation")
	}
	client.serial.Lock()
	defer client.serial.Unlock()
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	//nolint:contextcheck // The stored client's lifetime must cancel this independent per-request context.
	stop := context.AfterFunc(client.ctx, cancel)
	defer stop()
	data, err := client.session.Handle(request, packet.Data)
	return Packet{Data: data}, transportError(err)
}

func (b *Broker) Close(ctx context.Context) error {
	b.mu.Lock()
	b.closed = true
	clients := b.clients
	b.clients = nil
	if b.retirements == nil {
		b.retirements = make(map[string]*brokerRetirement)
	}
	for id, client := range clients {
		client.cancel()
		b.retirements[id] = &brokerRetirement{client: client, done: make(chan struct{})}
	}
	retirements := b.retirements
	// Acquisition workers own their eventual results and bounded late cleanup.
	// Cancellation here must not wait for unrelated network acquisitions.
	for _, cancel := range b.opening {
		cancel()
	}
	b.mu.Unlock()
	var result error
	for _, retirement := range retirements {
		retirement.perform(ctx)
		result = errors.Join(result, retirement.wait(ctx))
	}
	return result
}
