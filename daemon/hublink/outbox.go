package hublink

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

const (
	outboxRetryInitial = 100 * time.Millisecond
	outboxRetryMax     = 5 * time.Second
)

// outbox retains the latest report per topic until the Hub acknowledges it.
// Newer reports replace older pending ones, bounding memory at one per topic;
// a 4xx is a rejection retrying cannot fix, so it is dropped with a warning,
// while transport trouble and 5xx retry with backoff and on every tunnel
// reconnect. The denial, network-applied and lifecycle reporters are this,
// with a route each.
type outbox[T any] struct {
	ctx    context.Context
	cancel context.CancelFunc
	uplink *tunnel.Uplink
	log    *slog.Logger
	wake   chan struct{}
	done   chan struct{}

	// send delivers one report; key names the topic a report replaces
	// earlier reports of; what is the full phrase a log line calls one
	// ("a denial report"), kept per reporter so the messages read as before.
	send func(context.Context, T) error
	key  func(T) string
	what string
	// prepare binds a specialized reporter's delivery to its publication context.
	// False leaves the report pending until that context is ready.
	prepare func(*outbox[T], pendingOutbox[T]) (context.Context, bool)

	mu      sync.Mutex
	next    uint64
	pending map[string]pendingOutbox[T]
	// emptied is closed, and replaced, whenever pending becomes empty.
	emptied chan struct{}
}

type pendingOutbox[T any] struct {
	version uint64
	report  T
}

func newOutbox[T any](
	ctx context.Context, uplink *tunnel.Uplink, logger *slog.Logger,
	what string, key func(T) string, send func(context.Context, T) error,
) *outbox[T] {
	return newPreparedOutbox(ctx, uplink, logger, what, key, send, nil)
}

func newPreparedOutbox[T any](
	ctx context.Context, uplink *tunnel.Uplink, logger *slog.Logger,
	what string, key func(T) string, send func(context.Context, T) error,
	prepare func(*outbox[T], pendingOutbox[T]) (context.Context, bool),
) *outbox[T] {
	ctx, cancel := context.WithCancel(ctx)
	if logger == nil {
		logger = slog.Default()
	}
	o := &outbox[T]{
		ctx: ctx, cancel: cancel, uplink: uplink, log: logger,
		wake: make(chan struct{}, 1), done: make(chan struct{}),
		send: send, key: key, what: what, prepare: prepare,
		pending: make(map[string]pendingOutbox[T]),
		emptied: make(chan struct{}),
	}
	go o.run(ctx)

	return o
}

// Report retains report as the latest for its topic.
func (o *outbox[T]) Report(report T) {
	o.mu.Lock()
	o.next++
	o.pending[o.key(report)] = pendingOutbox[T]{version: o.next, report: report}
	o.mu.Unlock()
	o.signal()
}

// Drain waits until the Hub has acknowledged or rejected every pending
// report, or ctx ends. An exiting node calls it so its last reports leave
// before the tunnel closes.
func (o *outbox[T]) Drain(ctx context.Context) error {
	for {
		o.mu.Lock()
		pending := len(o.pending)
		emptied := o.emptied
		o.mu.Unlock()
		if pending == 0 {
			return nil
		}
		select {
		case <-emptied:
		case <-ctx.Done():
			return fmt.Errorf("%d %s pending: %w", pending, o.what, ctx.Err())
		}
	}
}

// Close stops the outbox after the node has stopped producing reports.
func (o *outbox[T]) Close() {
	o.cancel()
	<-o.done
}

func (o *outbox[T]) signal() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

func (o *outbox[T]) run(ctx context.Context) {
	defer close(o.done)
	changes, unsubscribe := o.uplink.SubscribeConnectionChanges()
	defer unsubscribe()
	var retryTimer *time.Timer
	var retry <-chan time.Time
	retryDelay := outboxRetryInitial
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-o.wake:
		case <-changes:
		case <-retry:
		}

		transientFailure := false
		for _, pending := range o.all() {
			sendCtx, ready := o.prepareContext(ctx, pending)
			if !ready {
				continue
			}
			// A prepared connection context must also stop when this outbox closes.
			sendCtx, cancelSend := context.WithCancel(sendCtx)
			stop := context.AfterFunc(ctx, cancelSend)
			err := o.send(sendCtx, pending.report)
			stop()
			cancelSend()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				var response *ResponseError
				if errors.As(err, &response) && response.StatusCode >= 400 && response.StatusCode < 500 {
					o.discard(pending)
					o.log.Warn("the Hub rejected "+o.what,
						"topic", o.key(pending.report), "error", err)

					continue
				}
				o.log.Warn("the Hub did not acknowledge "+o.what,
					"topic", o.key(pending.report), "error", err)
				transientFailure = true

				continue
			}
			o.discard(pending)
		}

		if transientFailure {
			if retryTimer == nil {
				retryTimer = time.NewTimer(retryDelay)
			} else {
				if !retryTimer.Stop() {
					select {
					case <-retryTimer.C:
					default:
					}
				}
				retryTimer.Reset(retryDelay)
			}
			retry = retryTimer.C
			retryDelay = min(retryDelay*2, outboxRetryMax)

			continue
		}
		if retryTimer != nil {
			retryTimer.Stop()
		}
		retry = nil
		retryDelay = outboxRetryInitial
	}
}

// prepareContext selects the publication context, or the worker context for
// reporters that do not bind delivery to a particular connection.
func (o *outbox[T]) prepareContext(ctx context.Context, pending pendingOutbox[T]) (context.Context, bool) {
	if o.prepare != nil {
		return o.prepare(o, pending)
	}
	return ctx, true
}

func (o *outbox[T]) all() []pendingOutbox[T] {
	o.mu.Lock()
	defer o.mu.Unlock()
	pending := make([]pendingOutbox[T], 0, len(o.pending))
	for _, report := range o.pending {
		pending = append(pending, report)
	}

	return pending
}

func (o *outbox[T]) discard(delivered pendingOutbox[T]) {
	o.mu.Lock()
	defer o.mu.Unlock()
	current, exists := o.pending[o.key(delivered.report)]
	if exists && current.version == delivered.version {
		delete(o.pending, o.key(delivered.report))
		if len(o.pending) == 0 {
			close(o.emptied)
			o.emptied = make(chan struct{})
		}
	}
}
