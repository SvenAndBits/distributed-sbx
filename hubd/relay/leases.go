package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const (
	idleLifetime   = 30 * time.Minute
	maxLifetime    = 12 * time.Hour
	ticketLifetime = 30 * time.Second
	controlTimeout = 10 * time.Second
	maxControlBody = 64 << 10
	// A single operator can open several browsers without unbounded per-origin
	// memory. Limits refuse new allocations, never evict another working browser.
	maxBrowserGrants = 32
	maxLeaseTickets  = 32
)

type Fleet interface {
	Get(string) (nodes.Connected, bool)
}

type Request struct {
	Port        int    `json:"port"`
	Scheme      string `json:"scheme,omitempty"`
	RewriteHost bool   `json:"rewriteHost,omitempty"`
}

// Origin is where a browser goes and what lets it in. Both kinds of origin the
// router serves answer with these two links: the page itself, and the one-shot
// bootstrap that exchanges a ticket for this origin's cookie.
type Origin struct {
	URL          string `json:"url"`
	BootstrapURL string `json:"bootstrapUrl"`
}

type Result struct {
	LeaseID string `json:"leaseId"`
	Origin
}

type lease struct {
	id, topic     string
	node          nodes.Connected
	request       Request
	scheme        string
	created, used time.Time
	done          chan struct{}
	ready         bool
	timer         *time.Timer
}

type ticket struct {
	// origin is the DNS label the ticket is for: a lease's id.
	origin  string
	expires time.Time
}

// grant is the browsers authorized on one origin, by the secret each holds.
// Keyed by origin label in Leases.grants.
type grant struct {
	cookies map[string]struct{}
}

// Leases owns pending creations as well as active leases. Publication and all
// invalidations share mu: cancellation scheduling never decides who wins a race.
type Leases struct {
	Config Config
	Store  *store.Store
	Nodes  Fleet
	// Now is what this manager calls the time, for a test that has to be
	// half an hour later without waiting half an hour. Nil is time.Now.
	Now       func() time.Time
	mu        sync.Mutex
	closed    bool
	leases    map[string]*lease
	tickets   map[string]ticket
	grants    map[string]*grant
	instances map[string]string
	tlsLeaves map[string]cachedLeaf
}

func (m *Leases) now() time.Time {
	if m.Now == nil {
		return time.Now()
	}

	return m.Now()
}

func secret(size int) string {
	b := make([]byte, size)
	_, _ = rand.Read(b) // crypto/rand.Read either fills the buffer or terminates the process.
	return hex.EncodeToString(b)
}

func (m *Leases) target(ctx context.Context, topicID string) (store.Topic, nodes.Connected, int, error) {
	topic, found, err := m.Store.FindTopic(ctx, topicID)
	if err != nil {
		return topic, nodes.Connected{}, http.StatusInternalServerError, fmt.Errorf("read relay topic: %w", err)
	}
	if !found {
		return topic, nodes.Connected{}, http.StatusNotFound, fmt.Errorf("no such topic")
	}
	views, err := m.Store.TopicViews(ctx)
	if err != nil {
		return topic, nodes.Connected{}, http.StatusInternalServerError, fmt.Errorf("read relay topic view: %w", err)
	}
	for _, view := range views {
		if view.TopicID == topicID && view.NodeID == topic.NodeID && view.Archived {
			return topic, nodes.Connected{}, http.StatusConflict, fmt.Errorf("archived topics cannot open relay leases")
		}
	}
	node, connected := m.Nodes.Get(topic.NodeID)
	if !connected {
		return topic, node, http.StatusBadGateway, fmt.Errorf("that topic's node is not connected")
	}
	// Enrollment announces the new identity before replacing the registry entry.
	// An old entry in that interval must not authorize another pending creation.
	if instance, announced := m.instances[topic.NodeID]; announced && instance != node.InstanceID {
		return topic, node, http.StatusConflict, fmt.Errorf("that topic's node is reconnecting")
	}
	return topic, node, 0, nil
}

// Open is called only by the authenticated operator API. Settings are immutable;
// another setting for the same topic and port replaces, never reuses, its origin.
func (m *Leases) Open(ctx context.Context, topicID string, asked Request) (Result, int, error) {
	if m.Config.Host == "" {
		return Result{}, http.StatusConflict, fmt.Errorf("relay is off")
	}
	if asked.Port < 1 || asked.Port > 65535 || (asked.Scheme != "" && asked.Scheme != "http" && asked.Scheme != "https") {
		return Result{}, http.StatusBadRequest, fmt.Errorf("relay needs a port between 1 and 65535 and an optional http or https scheme")
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Result{}, http.StatusServiceUnavailable, fmt.Errorf("relay is stopping")
	}
	_, node, status, err := m.target(ctx, topicID)
	if err != nil {
		m.mu.Unlock()
		return Result{}, status, err
	}
	snapshot, _, err := m.Store.Lifecycle(ctx, topicID)
	if err != nil {
		m.mu.Unlock()
		return Result{}, http.StatusInternalServerError, fmt.Errorf("read armed relay: %w", err)
	}
	if armed := snapshot.ArmedRelay; armed.Relay != nil && len(armed.Leases) > 0 {
		authority, err := url.Parse(armed.Relay.Scheme + "://" + armed.Relay.Authority)
		if err != nil {
			m.mu.Unlock()
			return Result{}, http.StatusInternalServerError, fmt.Errorf("read armed relay authority: %w", err)
		}
		port := 443
		if armed.Relay.Scheme == "http" {
			port = 80
		}
		if authority.Port() != "" {
			port, err = strconv.Atoi(authority.Port())
			if err != nil {
				m.mu.Unlock()
				return Result{}, http.StatusInternalServerError, fmt.Errorf("read armed relay port: %w", err)
			}
		}
		// The caller cannot lease the proxy back into itself, even when an
		// unrelated listener took that reserved port and arming failed.
		if asked.Port == port {
			m.mu.Unlock()
			return Result{}, http.StatusConflict, fmt.Errorf("the relay public port is reserved for the guest proxy")
		}
	}
	for _, l := range m.leases {
		if l.topic != topicID || l.request.Port != asked.Port {
			continue
		}
		if l.ready && l.request == asked && l.node.Record.ID == node.Record.ID && l.node.InstanceID == node.InstanceID && live(l, m.now()) {
			result, status, err := m.result(l, http.StatusOK)
			m.mu.Unlock()
			return result, status, err
		}
		m.remove(l)
	}
	l := &lease{id: secret(16), topic: topicID, node: node, request: asked, done: make(chan struct{})}
	if m.leases == nil {
		m.leases = make(map[string]*lease)
	}
	m.leases[l.id] = l
	m.mu.Unlock()

	call, cancel := context.WithTimeout(ctx, controlTimeout)
	stop := cancelOnEnd(call, l.done, cancel)
	defer stop()
	var answer protocol.RelayProbeResult
	status, err = control(call, node, &protocol.RelayTarget{
		TopicID: topicID, Port: asked.Port, Scheme: asked.Scheme, RewriteHost: asked.RewriteHost,
		PublicHost: l.id + "." + m.Config.authority(),
	}, &answer)
	m.mu.Lock()
	if err == nil {
		_, current, currentStatus, currentErr := m.target(ctx, topicID)
		if currentErr != nil {
			status, err = currentStatus, currentErr
		} else if current.InstanceID != node.InstanceID || current.Record.ID != node.Record.ID || current.BaseURL != node.BaseURL {
			status, err = http.StatusConflict, fmt.Errorf("relay node connection changed during creation")
		}
	}
	if err == nil && (m.closed || m.leases[l.id] != l) {
		status, err = http.StatusConflict, fmt.Errorf("relay creation was ended or replaced")
	}
	if err == nil && answer.Scheme != "http" && answer.Scheme != "https" {
		status, err = http.StatusBadGateway, fmt.Errorf("node returned an invalid relay scheme")
	}
	if err != nil {
		if m.leases[l.id] == l {
			m.remove(l)
		}
		m.mu.Unlock()
		return Result{}, status, err
	}
	l.ready, l.scheme, l.created, l.used = true, answer.Scheme, m.now(), m.now()
	// One timer per lease, not per byte. Traffic moves used; a timer that wakes
	// early re-arms itself for the earlier of the idle and absolute deadlines.
	l.timer = time.AfterFunc(idleLifetime, func() {
		m.mu.Lock()
		if m.leases[l.id] != l {
			m.mu.Unlock()
			return
		}
		now := m.now()
		if live(l, now) {
			l.timer.Reset(min(l.used.Add(idleLifetime).Sub(now), l.created.Add(maxLifetime).Sub(now)))
			m.mu.Unlock()
			return
		}
		m.remove(l)
		m.mu.Unlock()
	})
	result, status, err := m.result(l, http.StatusCreated)
	m.mu.Unlock()
	return result, status, err
}

func live(l *lease, now time.Time) bool {
	return now.Before(l.created.Add(maxLifetime)) && now.Before(l.used.Add(idleLifetime))
}

// result and remove are called with mu held.
func (m *Leases) result(l *lease, status int) (Result, int, error) {
	origin, err := m.issue(l.id, "/")
	if err != nil {
		return Result{}, http.StatusTooManyRequests, err
	}
	l.used = m.now()

	return Result{LeaseID: l.id, Origin: origin}, status, nil
}

// issue mints one bootstrap ticket for an origin and says where to send the
// browser. Called with mu held.
func (m *Leases) issue(label, to string) (Origin, error) {
	now := m.now()
	outstanding := 0
	for key, t := range m.tickets {
		if !now.Before(t.expires) {
			delete(m.tickets, key)
		} else if t.origin == label {
			outstanding++
		}
	}
	// Refuse ticket accumulation on this origin without invalidating issued links.
	if outstanding >= maxLeaseTickets {
		return Origin{}, fmt.Errorf("relay origin has too many outstanding bootstrap tickets; use one or wait for expiry")
	}
	if m.tickets == nil {
		m.tickets = make(map[string]ticket)
	}
	t := secret(32)
	m.tickets[t] = ticket{origin: label, expires: now.Add(ticketLifetime)}
	origin := m.Config.origin(label)

	return Origin{
		URL:          origin + to,
		BootstrapURL: origin + "/__distributed/bootstrap?t=" + t + "&to=" + url.QueryEscape(to),
	}, nil
}

// dropOrigin is called with mu held.
func (m *Leases) dropOrigin(label string) {
	delete(m.grants, label)
	for key, t := range m.tickets {
		if t.origin == label {
			delete(m.tickets, key)
		}
	}
}

func (m *Leases) remove(l *lease) {
	delete(m.leases, l.id)
	close(l.done)
	if l.timer != nil {
		l.timer.Stop()
	}
	m.dropOrigin(l.id)
}

// End invalidates matching active and pending leases. Empty selectors match
// everything. Node instance is handled separately.
func (m *Leases) End(id, topic, node string) {
	m.mu.Lock()
	// Topic/node termination and shutdown retire their private cached leaves too.
	if id == "" {
		for topicID, leaf := range m.tlsLeaves {
			if (topic == "" || topic == topicID) && (node == "" || node == leaf.node) {
				delete(m.tlsLeaves, topicID)
			}
		}
	}
	for _, l := range m.leases {
		if (id == "" || l.id == id) && (topic == "" || l.topic == topic) && (node == "" || l.node.Record.ID == node) {
			m.remove(l)
		}
	}
	m.mu.Unlock()
}

// NodeConnected is synchronous with enrollment, before the new tunnel is exposed.
func (m *Leases) NodeConnected(node nodes.Connected) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.instances == nil {
		m.instances = make(map[string]string)
	}
	m.instances[node.Record.ID] = node.InstanceID
	for _, l := range m.leases {
		if l.node.Record.ID == node.Record.ID && l.node.InstanceID != node.InstanceID {
			m.remove(l)
		}
	}
}

func (m *Leases) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.End("", "", "")
}

func (m *Leases) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			m.sweep(now)
		}
	}
}

func (m *Leases) sweep(now time.Time) {
	m.mu.Lock()
	for id, leaf := range m.tlsLeaves {
		if !now.Before(leaf.certificate.Leaf.NotAfter) {
			delete(m.tlsLeaves, id)
		}
	}
	for _, l := range m.leases {
		if l.ready && !live(l, now) {
			m.remove(l)
		}
	}
	for key, t := range m.tickets {
		if !now.Before(t.expires) {
			delete(m.tickets, key)
		}
	}
	m.mu.Unlock()
}

func control(ctx context.Context, node nodes.Connected, body *protocol.RelayTarget, answer *protocol.RelayProbeResult) (int, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return http.StatusInternalServerError, fmt.Errorf("encode relay request: %w", err)
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, node.BaseURL+"/relay-probe", bytes.NewReader(payload))
	if err != nil {
		return http.StatusBadGateway, fmt.Errorf("build relay request: %w", err)
	}
	r.Header.Set("Authorization", "Bearer "+node.Token)
	r.Header.Set("Content-Type", "application/json")
	response, err := nodes.HTTPClient(nil).Do(r)
	if err != nil {
		return http.StatusBadGateway, fmt.Errorf("reach relay node: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxControlBody+1))
	if err != nil || len(raw) > maxControlBody {
		return http.StatusBadGateway, fmt.Errorf("unreadable relay node response")
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		var problem struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(raw, &problem); err != nil || problem.Error == "" {
			return http.StatusBadGateway, fmt.Errorf("node refused relay with status %d", response.StatusCode)
		}
		return response.StatusCode, fmt.Errorf("%s", problem.Error)
	}
	if err := json.Unmarshal(raw, answer); err != nil {
		return http.StatusBadGateway, fmt.Errorf("decode relay node response: %w", err)
	}
	return response.StatusCode, nil
}

func cancelOnEnd(ctx context.Context, done <-chan struct{}, cancel context.CancelFunc) func() {
	go func() {
		select {
		case <-done:
			cancel()
		case <-ctx.Done():
		}
	}()
	return cancel
}
