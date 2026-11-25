package hublink

import (
	"sync"
	"time"
)

// What a link is doing, for whoever has to report on it.
//
// This exists because it is the one thing about a node that nothing on the
// machine can otherwise find out. Whether the daemon is running is a question
// for the process table; which address it bound is a question for the socket
// table; what it was configured with is a question for its environment file.
// Whether it is actually talking to its hub, and why it is not, is known only
// inside this loop and, until now, only ever said in a log line.
//
// It is deliberately not health. A link that is down because the hub is being
// restarted is a link that will come back on its own, and this reports the fact
// rather than a judgement about it.

// Connection is the state of a node's link to its hub, at the moment it was
// asked.
type Connection struct {
	// Connected is whether a connection is up right now.
	Connected bool `json:"connected"`

	// Since is when the current state began: when the connection came up, or
	// when the last one ended. Zero before the first attempt finishes.
	Since time.Time `json:"since,omitzero"`

	// LastError is why the last attempt ended, empty when the last one ended
	// cleanly or none has ended yet. It is the sentence that used to exist only
	// in the daemon's log, which is the whole reason this type is here.
	LastError string `json:"lastError,omitempty"`

	// Attempts is how many connections have been tried since this daemon
	// started. A node reconnecting in a loop has a number here that climbs
	// while Connected stays false, which reads differently from a node that has
	// simply been down since it started.
	Attempts int `json:"attempts"`
}

// state is a link's connection state, guarded because the loop writes it and
// the diagnostic socket reads it.
type state struct {
	mu         sync.Mutex
	connection Connection
}

// Connection is what this link is doing now.
//
// Safe to call from another goroutine, which is the only way it is ever called:
// the caller is a socket handler answering somebody who asked.
func (l *Link) Connection() Connection {
	l.state.mu.Lock()
	defer l.state.mu.Unlock()

	return l.state.connection
}

// attempting records that another connection is being tried.
func (l *Link) attempting() {
	l.state.mu.Lock()
	defer l.state.mu.Unlock()

	l.state.connection.Attempts++
}

// connected records a connection that is up.
func (l *Link) connected(now time.Time) {
	l.state.mu.Lock()
	defer l.state.mu.Unlock()

	l.state.connection.Connected = true
	l.state.connection.Since = now
	l.state.connection.LastError = ""
}

// ended records a connection that has stopped, with why when there was a why.
//
// The error is kept rather than cleared on the next attempt: an operator
// looking at a node that is retrying needs the reason it keeps failing, and
// that reason is only ever produced at the moment an attempt ends.
func (l *Link) ended(now time.Time, err error) {
	l.state.mu.Lock()
	defer l.state.mu.Unlock()

	l.state.connection.Connected = false
	l.state.connection.Since = now
	if err != nil {
		l.state.connection.LastError = err.Error()
	}
}
