package oauthgrant

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

const (
	actionLoad    = "load"
	actionAcquire = "acquire"
	actionCommit  = "commit"
	actionMint    = "mint"
	// SocketName is the broker socket beside the node's state file.
	SocketName   = "oauth-grants.sock"
	leaseTimeout = 2 * time.Minute
)

// Request is one newline-delimited request from the sandbox runtime.
type Request struct {
	Action     string  `json:"action"`
	GrantID    string  `json:"grant_id"`
	Generation uint64  `json:"generation,omitempty"`
	Access     string  `json:"access,omitempty"`
	Refresh    string  `json:"refresh,omitempty"`
	ExpiresAt  *uint64 `json:"expires_at,omitempty"`
	// Scope is the `scope` string the token response carried, absent when it
	// carried none. The store records it as the grant's scopes on the commit
	// that creates the document, and a login inside a guest is the only way
	// that document ever gets them.
	Scope string `json:"scope,omitempty"`
	// Value is the secret a mint endpoint just handed the guest. The runtime
	// sends the response field it came out of beside it; nothing here reads it,
	// so nothing here declares it — a minted secret is stored under the grant
	// rather than under a field name, because what the guest sends back is the
	// value and the field is only where it arrived.
	Value string `json:"value,omitempty"`
}

// Response is one newline-delimited response to the sandbox runtime.
//
// AccessSentinel and RefreshSentinel are what the guest is currently holding in
// place of the tokens, and the runtime adopts the pair for the rest of the
// connection. They ride every answer rather than only the ones that change,
// because the broker is the only thing that knows: a JWT-shaped sentinel
// mirrors the claims of the token it stands for, so a commit mints a new one,
// and a runtime still substituting the pair it was configured with at boot
// would hand the guest a sentinel whose `exp` is last week's.
type Response struct {
	OK              *bool  `json:"ok,omitempty"`
	Conflict        bool   `json:"conflict,omitempty"`
	Access          string `json:"access,omitempty"`
	Refresh         string `json:"refresh,omitempty"`
	Generation      uint64 `json:"generation,omitempty"`
	AccessSentinel  string `json:"access_sentinel,omitempty"`
	RefreshSentinel string `json:"refresh_sentinel,omitempty"`
	// Sentinel is a mint's answer: the placeholder the runtime writes into the
	// response body in place of the secret the endpoint just handed back.
	Sentinel string `json:"sentinel,omitempty"`
	// Minted is every secret this grant already holds, so a connection opened
	// after the one that minted a secret still substitutes it back. It rides
	// every load and acquire because a connection learns of it nowhere else.
	Minted []MintedSecret `json:"minted,omitempty"`
	Error  string         `json:"error,omitempty"`
	// grant marks a load or acquire answer. See MarshalJSON.
	grant bool
}

// MarshalJSON writes access, refresh and generation unconditionally on a load
// or acquire answer, and omits them on every other.
//
// The runtime's LoadResponse takes all three as required fields — `access:
// String`, `refresh: String`, `generation: u64`, no serde default — so
// `omitempty` alone would drop all three from the one answer that needs them
// most: the empty grant at generation 0, which is a node nobody has logged
// this service in on. The runtime cannot deserialize that and drops the TLS
// connection, which is exactly the wall a first login inside a guest used to
// hit.
//
// They stay omitted everywhere else, and that is the other half of the same
// rule: an `error` answer that carried an empty access, an empty refresh and a
// generation of 0 would deserialize into a perfectly good empty grant, and the
// runtime would carry on where it is meant to fail closed — a source that
// cannot be read, a grant this node does not have, a minted list the store
// could not answer for.
func (r Response) MarshalJSON() ([]byte, error) {
	// A defined type from Response drops this method, so encoding it is the
	// ordinary struct encoding rather than a recursion.
	type wire Response
	if !r.grant {
		body, err := json.Marshal(wire(r))
		if err != nil {
			return nil, fmt.Errorf("encode oauth broker response: %w", err)
		}
		return body, nil
	}
	// The outer three are shallower than the embedded ones of the same name, so
	// they win and no key is written twice. Their position in the object is not
	// load-bearing — serde reads by name.
	body, err := json.Marshal(struct {
		Access     string `json:"access"`
		Refresh    string `json:"refresh"`
		Generation uint64 `json:"generation"`
		wire
	}{Access: r.Access, Refresh: r.Refresh, Generation: r.Generation, wire: wire(r)})
	if err != nil {
		return nil, fmt.Errorf("encode oauth broker grant answer: %w", err)
	}
	return body, nil
}

// Broker serves a Store over a node-owned Unix socket.
type Broker struct {
	store              *Store
	sentinels          *SentinelStore
	minted             *MintStore
	ln                 net.Listener
	done               chan struct{}
	once               sync.Once
	beforeLeaseAcquire func()

	// Notify observes credential operations, including healthy ones. The node
	// publishes only condition transitions. Keys distinguish reads from writes;
	// native bindings use the full grant ID to isolate accounts of one service.
	// Errors never carry tokens. Set before Serve; it is read without a lock.
	Notify func(key, service string, err error)
}

func (b *Broker) notify(key, service string, err error) {
	if b.Notify == nil {
		return
	}
	b.Notify(key, service, err)
}

// Listen creates a mode-0600 Unix socket. The parent directory must already exist.
func Listen(ctx context.Context, path string, store *Store, sentinels *SentinelStore, minted *MintStore) (*Broker, error) {
	if store == nil {
		return nil, errors.New("oauth broker: no grant store")
	}
	if sentinels == nil {
		return nil, errors.New("oauth broker: no sentinel store")
	}
	if minted == nil {
		return nil, errors.New("oauth broker: no minted secret store")
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove stale oauth broker socket: %w", err)
	}
	var listenConfig net.ListenConfig
	ln, err := listenConfig.Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen for oauth grants: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()      //nolint:errcheck // chmod error is primary
		os.Remove(path) //nolint:errcheck // best effort after failed creation
		return nil, fmt.Errorf("secure oauth broker socket: %w", err)
	}
	return &Broker{store: store, sentinels: sentinels, minted: minted, ln: ln, done: make(chan struct{})}, nil
}

// Serve accepts connections until the context ends or Close is called.
func (b *Broker) Serve(ctx context.Context) error {
	go func() {
		select {
		case <-ctx.Done():
			b.ln.Close() //nolint:errcheck // unblocks Accept; context supplies the reason
		case <-b.done:
		}
	}()
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				// Context cancellation is the broker's ordinary shutdown path.
				return nil //nolint:nilerr // Accept was interrupted deliberately
			}
			if errors.Is(err, net.ErrClosed) {
				select {
				case <-b.done:
					return nil
				default:
					return errors.New("oauth broker closed unexpectedly")
				}
			}
			return fmt.Errorf("accept oauth broker connection: %w", err)
		}
		go b.serveConn(ctx, conn)
	}
}

func (b *Broker) serveConn(ctx context.Context, conn net.Conn) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Broker shutdown ends active connections and their native database work.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	go func() {
		select {
		case <-b.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	defer conn.Close() //nolint:errcheck // peer owns connection completion
	decoder := json.NewDecoder(bufio.NewReader(conn))
	encoder := json.NewEncoder(conn)
	for {
		var request Request
		if err := decoder.Decode(&request); err != nil {
			if !errors.Is(err, io.EOF) {
				_ = encoder.Encode(Response{Error: "invalid_request"})
			}
			return
		}
		if request.Action == actionAcquire {
			b.serveLease(ctx, conn, decoder, encoder, request)
			return
		}
		if err := encoder.Encode(b.handle(ctx, request)); err != nil {
			return
		}
	}
}

func (b *Broker) serveLease(ctx context.Context, conn net.Conn, decoder *json.Decoder, encoder *json.Encoder, request Request) {
	ctx, cancel := context.WithTimeout(ctx, leaseTimeout)
	defer cancel()
	_ = conn.SetDeadline(time.Now().Add(leaseTimeout))
	topic, service, ok := sandbox.SplitGrantID(request.GrantID)
	if !ok {
		_ = encoder.Encode(Response{Error: "invalid_request"})
		return
	}
	source, err := b.store.lookupGrant(request.GrantID, service)
	if err != nil {
		_ = encoder.Encode(Response{Error: "grant_unavailable"})
		return
	}
	if b.beforeLeaseAcquire != nil {
		b.beforeLeaseAcquire()
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	// A node nobody has logged this service in on answers the zero grant here
	// rather than an error: the guest is about to do that login, and the
	// commit at the end of this lease creates the document. Only a source that
	// is there and cannot be read is unavailable.
	noticeID := service
	if source.sqlite != nil {
		noticeID = request.GrantID
	}
	if source.native != nil {
		noticeID = service + "/" + source.native.profile.Service + "/" + source.native.profile.Account
	}
	release, err := source.acquireNativeLease()
	if err != nil {
		b.notify("grant-unavailable:"+noticeID, service, err)
		_ = encoder.Encode(Response{Error: "grant_unavailable"})
		return
	}
	defer func() {
		if err := release(); err != nil {
			b.notify("grant-unavailable:"+noticeID, service, err)
		}
	}()
	if source.native != nil {
		stopWatching := b.watchNativeLease(ctx, conn, source.native.lease, noticeID, service)
		defer stopWatching()
	}
	// Like native Claude, reload after acquiring the cross-process refresh lock;
	// the host may have rotated its grant while this request was acquiring it.
	grant, err := source.load(ctx)
	if err == nil && source.native != nil {
		// Coordination integrity: a native read may outlast lock ownership.
		// Never lend the grant returned by that read after losing the lease.
		err = source.native.lease.check()
	}
	b.notify("grant-unavailable:"+noticeID, service, err)
	if err != nil {
		_ = encoder.Encode(Response{Error: "grant_unavailable"})
		return
	}
	response := Response{Access: grant.Access, Refresh: grant.Refresh, Generation: grant.Generation, grant: true}
	b.attachSentinels(&response, topic, service, grant)
	b.attachMinted(&response, topic, service)
	if source.native != nil {
		// Sentinel and mint lookups can perform I/O too. Recheck immediately
		// before lending credentials for an external token exchange.
		if err := source.native.lease.check(); err != nil {
			b.notify("grant-unavailable:"+noticeID, service, err)
			_ = encoder.Encode(Response{Error: "grant_unavailable"})
			return
		}
	}
	if err := encoder.Encode(response); err != nil {
		return
	}
	var commit Request
	if err := decoder.Decode(&commit); err != nil {
		return
	}
	if commit.Action != actionCommit || commit.GrantID != request.GrantID {
		_ = encoder.Encode(Response{Error: "invalid_request"})
		return
	}
	updated, err := source.commit(ctx, commit.Generation, commit.Access, commit.Refresh, commit.ExpiresAt, commit.Scope)
	err = finishNativeLease(err, release)
	if errors.Is(err, ErrConflict) {
		ok := false
		_ = encoder.Encode(Response{OK: &ok, Conflict: true})
		return
	}
	b.notify("grant-write-failed:"+noticeID, service, err)
	if err != nil {
		_ = encoder.Encode(Response{Error: "grant_unavailable"})
		return
	}
	committed := true
	response = Response{OK: &committed, Generation: updated.Generation}
	b.attachSentinels(&response, topic, service, updated)
	_ = encoder.Encode(response)
}

// A compromised native lock invalidates the broker connection. The runtime must
// monitor its lease socket during an exchange to cancel on EOF. Closing the
// socket does not cancel a submitted native write or establish rollback.
func (b *Broker) watchNativeLease(ctx context.Context, conn net.Conn, lease *claudeRefreshLock, noticeID, service string) func() {
	watchCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-watchCtx.Done():
		case <-lease.compromised:
			err := lease.check()
			if closeErr := conn.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
				err = errors.Join(err, fmt.Errorf("close compromised native OAuth lease: %w", closeErr))
			}
			b.notify("grant-unavailable:"+noticeID, service, err)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (b *Broker) handle(ctx context.Context, request Request) Response {
	// A mint answers first and answers for itself, because it is the one action
	// whose every refusal has to be an `ok: false`: the runtime reads that as
	// fail-closed, and a reply carrying only `error` is a decode failure on a
	// response type whose `ok` has no default. Both end the connection, but only
	// one of them says why.
	if request.Action == actionMint {
		return b.mint(request.GrantID, request.Value)
	}
	if request.Action != actionLoad && request.Action != actionCommit {
		return Response{Error: "invalid_action"}
	}
	topic, service, ok := sandbox.SplitGrantID(request.GrantID)
	if !ok {
		return Response{Error: "invalid_request"}
	}
	var grant Grant
	var err error
	noticeID := service
	source, lookupErr := b.store.lookupGrant(request.GrantID, service)
	if lookupErr != nil {
		key := "grant-unavailable:" + noticeID
		if request.Action == actionCommit {
			key = "grant-write-failed:" + noticeID
		}
		b.notify(key, service, lookupErr)
		return Response{Error: "grant_unavailable"}
	}
	if source.sqlite != nil {
		noticeID = request.GrantID
	}
	if source.native != nil {
		noticeID = service + "/" + source.native.profile.Service + "/" + source.native.profile.Account
	}
	// Publish the observation before another operation can overtake it.
	source.mu.Lock()
	defer source.mu.Unlock()
	switch request.Action {
	case actionLoad:
		grant, err = source.load(ctx)
	case actionCommit:
		grant, err = source.commit(ctx, request.Generation, request.Access, request.Refresh, request.ExpiresAt, request.Scope)
	}
	if errors.Is(err, ErrConflict) {
		refused := false
		return Response{OK: &refused, Conflict: true}
	}
	key := "grant-unavailable:" + noticeID
	if request.Action == actionCommit {
		key = "grant-write-failed:" + noticeID
	}
	b.notify(key, service, err)
	if err != nil {
		return Response{Error: "grant_unavailable"}
	}
	response := Response{Access: grant.Access, Refresh: grant.Refresh, Generation: grant.Generation, grant: true}
	if request.Action == actionCommit {
		committed := true
		response = Response{OK: &committed, Generation: grant.Generation}
	}
	b.attachSentinels(&response, topic, service, grant)
	if request.Action == actionLoad {
		b.attachMinted(&response, topic, service)
	}
	return response
}

// mint stores a secret the guest's OAuth session just created and answers with
// the sentinel that stands for it.
//
// It fails rather than degrades. Every other answer this broker gives has a
// sensible weaker form — a load with no sentinels means "keep the ones you
// booted with" — but there is no weaker form of this one: the runtime writes
// the sentinel into a response body and forwards it, so a refusal it read as
// "carry on" would be the real secret reaching the guest. The runtime closes
// the connection on `ok: false`, which is the login failing rather than
// succeeding unsafely, and the reason is this side's to log.
//
// The value is never logged and never named in an error. It is a live provider
// credential from the moment the endpoint answered.
func (b *Broker) mint(grantID, value string) Response {
	refused := false
	topic, service, ok := sandbox.SplitGrantID(grantID)
	if !ok {
		return Response{OK: &refused, Error: "invalid_request"}
	}
	if _, err := b.store.lookupGrant(grantID, service); err != nil {
		return Response{OK: &refused, Error: "grant_unavailable"}
	}
	if value == "" {
		return Response{OK: &refused, Error: "invalid_request"}
	}
	// The topic's token sentinels, so the one minted here overlaps neither —
	// the runtime refuses an overlapping pair across every grant of a sandbox,
	// and a sentinel refused there fails a connection that was mid-login.
	reserved, err := b.sentinels.Held(topic)
	if err != nil {
		slog.Warn("oauth broker could not read the topic's sentinels for a mint",
			"service", service, "error", err)
		return Response{OK: &refused, Error: "mint_failed"}
	}
	sentinel, err := b.minted.Mint(topic, service, value, reserved)
	if errors.Is(err, ErrMintLimit) {
		slog.Warn("oauth broker refused a mint: the grant is at its limit",
			"service", service, "limit", MaxMintedPerGrant)
		return Response{OK: &refused, Error: "mint_limit"}
	}
	if errors.Is(err, ErrMintTooLarge) {
		slog.Warn("oauth broker refused a mint: the value is too large to be a secret",
			"service", service, "limit", MaxMintedValueBytes)
		return Response{OK: &refused, Error: "mint_too_large"}
	}
	if err != nil {
		slog.Warn("oauth broker could not mint a secret", "service", service, "error", err)
		return Response{OK: &refused, Error: "mint_failed"}
	}
	minted := true
	return Response{OK: &minted, Sentinel: sentinel}
}

// attachMinted names every secret this grant already holds. A store that cannot
// answer is a failure the runtime has to see: unlike an absent sentinel pair,
// an absent minted list is indistinguishable from "this grant has minted
// nothing", and a runtime told that would send the guest's sentinel upstream
// verbatim — a placeholder no provider accepts, and a session that fails with
// nothing to point at. So the answer becomes an error instead.
func (b *Broker) attachMinted(response *Response, topic, service string) {
	held, err := b.minted.For(topic, service)
	if err != nil {
		slog.Warn("oauth broker could not read minted secrets",
			"service", service, "error", err)
		*response = Response{Error: "grant_unavailable"}
		return
	}
	response.Minted = held
}

// attachSentinels names the pair the guest should be holding for this grant,
// minting a fresh one when the grant it stands for has moved on. A store that
// cannot answer leaves the fields empty, which the runtime reads as "keep the
// ones you were configured with" — the right answer for an opaque service,
// where the configured pair never goes out of date, and a degraded but working
// one for a JWT service whose sentinel file has become unreadable. Failing the
// request instead would take a running VM's refresh down over a placeholder.
func (b *Broker) attachSentinels(response *Response, topic, service string, grant Grant) {
	shape := b.store.Shape(service)
	if boundShape := b.store.Shape(sandbox.GrantID(topic, service)); boundShape != "" {
		shape = boundShape
	}
	sentinels, err := b.sentinels.For(topic, service, shape, grant)
	if err != nil {
		slog.Warn("oauth broker could not report sentinels",
			"service", service, "error", err)
		return
	}
	response.AccessSentinel = sentinels.Access
	response.RefreshSentinel = sentinels.Refresh
}

// Close stops the broker and removes its socket.
func (b *Broker) Close() error {
	b.once.Do(func() { close(b.done) })
	path := b.ln.Addr().String()
	err := b.ln.Close()
	removeErr := os.Remove(path)
	if err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("close oauth broker: %w", err)
	}
	if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return fmt.Errorf("remove oauth broker socket: %w", removeErr)
	}
	return nil
}
