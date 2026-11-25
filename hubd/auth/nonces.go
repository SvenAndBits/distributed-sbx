package auth

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// One-shot secrets with a deadline.
//
// One thing here needs them: an attach ticket, which is meaningful for a few
// seconds to one socket. It is answered once and is worthless afterwards, valid
// or not — accepting an answer twice is what makes a replay possible. The
// generic shape is left because a passkey challenge was the second user of it,
// and losing the shape would not have made the ticket any simpler.
//
// They live in memory. A hub restart in the middle of an attach is an attach you
// retry, and a durable record of something that expires in thirty seconds is a
// table that only ever needs sweeping.

// TicketLifetime is how long an attach ticket is worth presenting. Short: the
// only legitimate holder opens the socket in the same breath it asked.
const TicketLifetime = 30 * time.Second

// ticketBytes is how much entropy an attach ticket carries: 256 bits, because
// it stands in for a session token on a request that cannot carry one.
const ticketBytes = 32

// nonces is a set of keys, each good once and not for long, each remembering
// one thing about why it was issued.
type nonces[T any] struct {
	lifetime time.Duration

	// now is what this calls the time. Nil means time.Now.
	now func() time.Time

	mu     sync.Mutex
	issued map[string]held[T]
}

type held[T any] struct {
	expires time.Time
	value   T
}

func newNonces[T any](lifetime time.Duration) *nonces[T] {
	return &nonces[T]{lifetime: lifetime, issued: make(map[string]held[T])}
}

func (n *nonces[T]) clock() time.Time {
	if n.now != nil {
		return n.now()
	}

	return time.Now()
}

func (n *nonces[T]) issue(key string, value T) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.issued[key] = held[T]{expires: n.clock().Add(n.lifetime), value: value}
}

// spend accepts a key once and returns what was issued with it.
func (n *nonces[T]) spend(key string) (T, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()

	now := n.clock()

	entry, ok := n.issued[key]
	delete(n.issued, key)

	// Sweeping as they are spent is enough: nothing but an issue grows this,
	// and every issue is followed either by an attempt to spend it or by an
	// operator who gave up, of which there are not many.
	for issued, other := range n.issued {
		if other.expires.Before(now) {
			delete(n.issued, issued)
		}
	}

	if !ok || !entry.expires.After(now) {
		var missing T

		return missing, false
	}

	return entry.value, true
}

// Tickets are how a browser gets a WebSocket past a door that wants a header.
//
// The WebSocket constructor sends no Authorization header and never will, and
// the alternatives are worse: a session token in the query string lands in every
// access log between here and the browser, and a cookie is the thing this whole
// design stopped using. So a logged-in caller asks for a ticket over a normal
// request and spends it on the socket seconds later. A ticket that does leak
// into a log is a ticket that expired before anyone read the log, and that was
// only ever good for the one node it names.
//
// The zero value is not usable; call NewTickets.
type Tickets struct {
	nonces *nonces[string]
}

func NewTickets() *Tickets {
	return &Tickets{nonces: newNonces[string](TicketLifetime)}
}

// Issue mints a ticket good once, soon, for one node.
func (t *Tickets) Issue(node string) (string, error) {
	raw := make([]byte, ticketBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("mint ticket: %w", err)
	}

	ticket := hex.EncodeToString(raw)
	t.nonces.issue(ticket, node)

	return ticket, nil
}

// Spend reports whether this ticket lets the holder attach to this node, and
// uses it up either way.
func (t *Tickets) Spend(ticket, node string) bool {
	if ticket == "" {
		return false
	}

	issuedFor, ok := t.nonces.spend(ticket)

	return ok && issuedFor == node
}
