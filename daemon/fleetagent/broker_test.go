package fleetagent

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBrokerFrameBoundsBeforeAllocation(t *testing.T) {
	for _, size := range []uint32{0, MaxBrokerFrame + 1} {
		var header [4]byte
		binary.BigEndian.PutUint32(header[:], size)
		if _, err := readBrokerFrame(bytes.NewReader(header[:])); err == nil || !strings.Contains(err.Error(), strconv.Itoa(MaxBrokerFrame)) {
			t.Fatalf("invalid frame %d did not report its allocation limit: %v", size, err)
		}
	}
	data := bytes.Repeat([]byte("public metadata"), MaxBrokerFrame/len("public metadata"))
	var wire bytes.Buffer
	if err := writeBrokerFrame(&wire, data); err != nil {
		t.Fatal(err)
	}
	got, err := readBrokerFrame(&wire)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, got) {
		t.Fatal("bounded public metadata frame did not round-trip")
	}
}

// These sessions model the Broker's acquisition/retirement contract, not hub
// authorization. Channels control nondeterministic RPC completion without sleeps.
type brokerTestSession struct {
	closed   atomic.Int32
	closeErr error
	handling chan struct{}
}

func (s *brokerTestSession) Handle(ctx context.Context, _ []byte) ([]byte, error) {
	close(s.handling)
	<-ctx.Done()
	return nil, ctx.Err()
}

func (s *brokerTestSession) Close(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.closed.Add(1)
	return s.closeErr
}

func brokerTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func brokerTestResult[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-ctx.Done():
		t.Fatal("broker operation did not complete before the test deadline")
	}
	var zero T
	return zero
}

func assertBrokerEmpty(t *testing.T, b *Broker) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.clients) != 0 || len(b.opening) != 0 {
		t.Fatalf("retained clients/openings: %d/%d", len(b.clients), len(b.opening))
	}
}

func TestBrokerBlockedOpenDoesNotBlockOtherClientsOrClose(t *testing.T) {
	ctx := brokerTestContext(t)
	active := &brokerTestSession{handling: make(chan struct{})}
	other, late := &brokerTestSession{}, &brokerTestSession{}
	entered, release := make(chan struct{}), make(chan struct{})
	b := &Broker{Open: func(_ context.Context, machine string) (Session, error) {
		switch machine {
		case "active":
			return active, nil
		case "other":
			return other, nil
		default:
			close(entered)
			<-release
			return late, nil
		}
	}}
	first, err := b.Handle(ctx, Packet{Operation: "open", Machine: "active"})
	if err != nil {
		t.Fatal(err)
	}
	request := make(chan error, 1)
	go func() { _, err := b.Handle(ctx, Packet{Operation: "request", Client: first.Client}); request <- err }()
	brokerTestResult(t, ctx, active.handling)
	opening := make(chan error, 1)
	go func() { _, err := b.Handle(ctx, Packet{Operation: "open", Machine: "blocked"}); opening <- err }()
	brokerTestResult(t, ctx, entered)
	independent := make(chan error, 1)
	go func() { _, err := b.Handle(ctx, Packet{Operation: "open", Machine: "other"}); independent <- err }()
	if err := brokerTestResult(t, ctx, independent); err != nil {
		t.Fatal(err)
	}
	closing := make(chan error, 1)
	go func() { _, err := b.Handle(ctx, Packet{Operation: "close", Client: first.Client}); closing <- err }()
	if err := brokerTestResult(t, ctx, closing); err != nil {
		t.Fatal(err)
	}
	if err := brokerTestResult(t, ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("active request was not independently cancelled: %v", err)
	}
	go func() { closing <- b.Close(ctx) }()
	if err := brokerTestResult(t, ctx, closing); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := brokerTestResult(t, ctx, opening); err == nil {
		t.Fatal("retired broker registered a late open")
	}
	if active.closed.Load() != 1 || other.closed.Load() != 1 || late.closed.Load() != 1 {
		t.Fatal("broker did not retire every acquired session exactly once")
	}
	assertBrokerEmpty(t, b)
}

func TestBrokerOpeningReservationsEnforceAndReleaseCapacity(t *testing.T) {
	ctx := brokerTestContext(t)
	entered := make(chan struct{}, MaxClients)
	var closed atomic.Int32
	b := &Broker{Open: func(ctx context.Context, _ string) (Session, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return &countedBrokerSession{closed: &closed}, nil
	}}
	results := make(chan error, MaxClients)
	for range MaxClients {
		go func() { _, err := b.Handle(ctx, Packet{Operation: "open"}); results <- err }()
	}
	for range MaxClients {
		brokerTestResult(t, ctx, entered)
	}
	if _, err := b.Handle(ctx, Packet{Operation: "open"}); err == nil {
		t.Fatal("in-flight opens exceeded MaxClients")
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for range MaxClients {
		if err := brokerTestResult(t, ctx, results); err == nil {
			t.Fatal("cancelled acquisition registered a session")
		}
	}
	if closed.Load() != MaxClients {
		t.Fatalf("late sessions closed: %d, want %d", closed.Load(), MaxClients)
	}
	assertBrokerEmpty(t, b)
}

type countedBrokerSession struct{ closed *atomic.Int32 }

func (*countedBrokerSession) Handle(context.Context, []byte) ([]byte, error) {
	return nil, errors.New("unexpected test request")
}

func (s *countedBrokerSession) Close(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("late cleanup has no deadline")
	}
	s.closed.Add(1)
	return nil
}

func pairedBrokerPeers(t *testing.T, ctx context.Context, handle func(context.Context, Packet) (Packet, error)) (*Peer, *Peer) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close() //nolint:errcheck // listener is only the fixture acceptor.
	client, err := (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	local := NewPeer(ctx, client, func(context.Context, Packet) (Packet, error) {
		return Packet{}, errors.New("unexpected reverse test operation")
	})
	remote := NewPeer(ctx, server, handle)
	return local, remote
}

func TestBrokerPeerRetirementPrecedesTCPClosure(t *testing.T) {
	for _, test := range []struct {
		name string
		tail []byte
		want error
	}{
		{name: "clean EOF"},
		{name: "truncated frame", tail: []byte{0}, want: io.ErrUnexpectedEOF},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := brokerTestContext(t)
			listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close() //nolint:errcheck // fixture acceptor only.
			client, err := (&net.Dialer{}).DialContext(ctx, "tcp4", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close() //nolint:errcheck // explicit close is asserted below.
			server, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			peer := NewPeer(ctx, server, func(context.Context, Packet) (Packet, error) {
				return Packet{}, errors.New("unexpected request during retirement")
			})
			finished := make(chan error, 1)
			go func() { finished <- peer.Close() }()
			deadline, _ := ctx.Deadline()
			if err := client.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			data, err := readBrokerFrame(client)
			if err != nil {
				t.Fatalf("TCP closed before the remote peer could observe retirement: %v", err)
			}
			var packet Packet
			if err := json.Unmarshal(data, &packet); err != nil {
				t.Fatal(err)
			}
			if !packet.Retire {
				t.Fatalf("expected retirement frame, got %+v", packet)
			}
			// Hold the remote side open after receiving retirement. A local cleanup RPC
			// queued at this point must not write after retirement or poison Close's result.
			if peer.ctx.Err() != nil {
				t.Fatal("peer canceled before the remote side observed retirement")
			}
			if _, err := peer.Call(ctx, Packet{Operation: "close", Client: "late-client"}); !errors.Is(err, errPeerRetired) {
				t.Fatalf("cleanup call after retirement: %v", err)
			}
			if len(test.tail) != 0 {
				if _, err := client.Write(test.tail); err != nil {
					t.Fatal(err)
				}
			}
			if err := client.(*net.TCPConn).CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if _, err := readBrokerFrame(client); !errors.Is(err, io.EOF) {
				t.Fatalf("peer wrote another frame after retirement: %v", err)
			}
			if err := brokerTestResult(t, ctx, finished); !errors.Is(err, test.want) {
				t.Fatalf("retirement result: %v, want %v", err, test.want)
			}
			if err := peer.Close(); !errors.Is(err, test.want) {
				t.Fatalf("repeated close: %v, want %v", err, test.want)
			}
		})
	}
}

func TestBrokerPeerCancelledOpenRetiresLateAcquisitionAndRecoversCapacity(t *testing.T) {
	ctx := brokerTestContext(t)
	entered := make(chan struct{}, 1)
	var retired atomic.Int32
	b := &Broker{Open: func(ctx context.Context, _ string) (Session, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return &countedBrokerSession{closed: &retired}, nil
	}}
	local, remote := pairedBrokerPeers(t, ctx, b.Handle)
	defer func() {
		if err := local.Close(); err != nil {
			t.Error(err)
		}
		if err := remote.Close(); err != nil {
			t.Error(err)
		}
		if err := b.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	// More cancellations than the entire client capacity must remain reusable.
	for range MaxClients + 1 {
		opening, cancel := context.WithCancel(ctx)
		result := make(chan error, 1)
		go func() { _, err := RemoteOpen(local)(opening, "target"); result <- err }()
		brokerTestResult(t, ctx, entered)
		cancel()
		if err := brokerTestResult(t, ctx, result); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled open: %v", err)
		}
		assertBrokerEmpty(t, b)
	}
	if retired.Load() != MaxClients+1 {
		t.Fatalf("late acquisition cleanup count: %d", retired.Load())
	}
}

func TestBrokerPeerCancellationAfterRegistrationBeforeReplyClosesSession(t *testing.T) {
	ctx := brokerTestContext(t)
	session := &brokerTestSession{}
	b := &Broker{Open: func(context.Context, string) (Session, error) { return session, nil }}
	registered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	local, remote := pairedBrokerPeers(t, ctx, func(ctx context.Context, p Packet) (Packet, error) {
		reply, err := b.Handle(ctx, p)
		if p.Operation == "open" {
			close(registered)
			<-ctx.Done()
			close(cancelled)
			<-release
		}
		return reply, err
	})
	opening, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() { _, err := RemoteOpen(local)(opening, "target"); result <- err }()
	brokerTestResult(t, ctx, registered)
	cancel()
	brokerTestResult(t, ctx, cancelled) // Correlated cancellation reached the remote operation.
	close(release)
	if err := brokerTestResult(t, ctx, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled reply: %v", err)
	}
	if session.closed.Load() != 1 {
		t.Fatal("abandoned open reply leaked a registered session")
	}
	assertBrokerEmpty(t, b)
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	if err := remote.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestBrokerPeerDisconnectDuringOpenPropagatesLateCleanupFailure(t *testing.T) {
	ctx := brokerTestContext(t)
	want := errors.New("backend close failed")
	session := &brokerTestSession{closeErr: want}
	entered, release := make(chan struct{}), make(chan struct{})
	b := &Broker{Open: func(ctx context.Context, _ string) (Session, error) {
		close(entered)
		<-ctx.Done()
		<-release
		return session, nil
	}}
	local, remote := pairedBrokerPeers(t, ctx, b.Handle)
	call := make(chan error, 1)
	go func() { _, err := RemoteOpen(local)(ctx, "target"); call <- err }()
	brokerTestResult(t, ctx, entered)
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := brokerTestResult(t, ctx, call); err == nil {
		t.Fatal("disconnected open succeeded")
	}
	if err := remote.Close(); !errors.Is(err, want) {
		t.Fatalf("late backend cleanup failure was hidden: %v", err)
	}
	if session.closed.Load() != 1 {
		t.Fatal("disconnected open did not retire its late session")
	}
	assertBrokerEmpty(t, b)
}

// Hold a real TCP EOF until the retirement write has completed. This controls
// reader scheduling without substituting a socket error or retrying a race.
type heldBrokerEOFConn struct {
	net.Conn
	eof         chan struct{}
	release     <-chan struct{}
	writeFailed chan error
}

func (c *heldBrokerEOFConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if errors.Is(err, io.EOF) {
		close(c.eof)
		<-c.release
	}
	return n, err
}

func (c *heldBrokerEOFConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err != nil {
		c.writeFailed <- err
	}
	return n, err
}

func TestBrokerPeerDeliveredButUnacknowledgedOpenIsRetired(t *testing.T) {
	ctx := brokerTestContext(t)
	session := &brokerTestSession{}
	b := &Broker{Open: func(context.Context, string) (Session, error) { return session, nil }}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close() //nolint:errcheck // fixture acceptor only.
	client, err := (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	releaseEOF := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseEOF) })
	defer release()
	held := &heldBrokerEOFConn{Conn: server, eof: make(chan struct{}), release: releaseEOF, writeFailed: make(chan error, 1)}
	remote := NewPeer(ctx, held, b.Handle)
	deadline, _ := ctx.Deadline()
	if err := client.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	write := func(packet Packet) {
		t.Helper()
		data, err := json.Marshal(packet)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeBrokerFrame(client, data); err != nil {
			t.Fatal(err)
		}
	}
	read := func() Packet {
		t.Helper()
		data, err := readBrokerFrame(client)
		if err != nil {
			t.Fatal(err)
		}
		var packet Packet
		if err := json.Unmarshal(data, &packet); err != nil {
			t.Fatal(err)
		}
		return packet
	}
	write(Packet{ID: 1, Operation: "open", Machine: "target"})
	reply := read()
	if !reply.Reply || reply.Failed || reply.Client == "" {
		t.Fatal("open response did not register a session")
	}
	// Receiving bytes is not accepting ownership: a caller whose deadline won
	// against its buffered reply cancels this same operation rather than ACKing it.
	write(Packet{ID: reply.ID, Cancel: true})
	retired := read()
	if !retired.Reply || !retired.Cancel || retired.Failed {
		t.Fatalf("cancellation did not acknowledge actual cleanup: %+v", retired)
	}
	if session.closed.Load() != 1 {
		t.Fatal("delivered but abandoned open leaked its session")
	}
	assertBrokerEmpty(t, b)
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	brokerTestResult(t, ctx, held.eof)
	// The kernel has received the caller's FIN, but Peer.run has not received EOF.
	// Closing the real TCP write half makes the retirement write fail regardless
	// of how quickly the remote kernel sends its reset after the caller's close.
	if err := server.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- remote.Close() }()
	if err := brokerTestResult(t, ctx, held.writeFailed); !clientDisconnected(err) {
		t.Fatalf("retirement did not hit the closed TCP write half: %v", err)
	}
	release()
	if err := brokerTestResult(t, ctx, closed); err != nil {
		t.Fatal(err)
	}
}

func TestBrokerPeerAbandonedOpenJoinsCapturedShutdownRetirement(t *testing.T) {
	for _, test := range []struct {
		name     string
		closeErr error
	}{{"successful close", nil}, {"failed close", errors.New("captured backend close failed")}} {
		t.Run(test.name, func(t *testing.T) {
			ctx := brokerTestContext(t)
			session := &brokerTestSession{closeErr: test.closeErr}
			b := &Broker{Open: func(context.Context, string) (Session, error) { return session, nil }}
			registered, disconnected, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			local, remote := pairedBrokerPeers(t, ctx, func(ctx context.Context, packet Packet) (Packet, error) {
				reply, err := b.Handle(ctx, packet)
				if packet.Operation == "open" {
					close(registered)
					<-ctx.Done()
					close(disconnected)
					<-release
				}
				return reply, err
			})
			result := make(chan error, 1)
			go func() { _, err := RemoteOpen(local)(ctx, "target"); result <- err }()
			brokerTestResult(t, ctx, registered)
			// fleetBridge.Close's actual order: retire broker clients first, then
			// disconnect the peer while this open has no acknowledged owner.
			if err := b.Close(ctx); !errors.Is(err, test.closeErr) {
				t.Fatalf("captured close result: %v", err)
			}
			if session.closed.Load() != 1 {
				t.Fatal("shutdown did not close its captured session")
			}
			if err := local.Close(); err != nil {
				t.Fatal(err)
			}
			brokerTestResult(t, ctx, disconnected)
			close(release)
			if err := brokerTestResult(t, ctx, result); err == nil {
				t.Fatal("unacknowledged open acquired a surviving caller")
			}
			if err := remote.Close(); !errors.Is(err, test.closeErr) {
				t.Fatalf("abandoned cleanup replaced the captured result: %v", err)
			}
			if err := b.Close(ctx); !errors.Is(err, test.closeErr) {
				t.Fatalf("repeated retirement hid the original result: %v", err)
			}
			if session.closed.Load() != 1 {
				t.Fatal("abandoned cleanup repeated the backend close")
			}
			assertBrokerEmpty(t, b)
			if _, err := b.Handle(ctx, Packet{Operation: "close", Client: "unowned-client"}); err == nil {
				t.Fatal("unknown caller ID was treated as captured cleanup")
			}
			if test.closeErr != nil {
				b.mu.Lock()
				retirement := b.retirements["1"]
				b.mu.Unlock()
				if retirement == nil || !errors.Is(retirement.err, test.closeErr) {
					t.Fatal("failed captured retirement lost its failure custody")
				}
			}
		})
	}
}
