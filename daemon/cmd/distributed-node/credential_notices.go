package main

import (
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// credentialNotices owns runtime transitions, not a second persistent health
// store. Producers report only their own operation's outcome to their own key.
type credentialNotices struct {
	mu       sync.Mutex
	active   map[string]protocol.Notice
	announce func(protocol.Notice)
}

func newCredentialNotices(announce func(protocol.Notice)) *credentialNotices {
	return &credentialNotices{active: make(map[string]protocol.Notice), announce: announce}
}

func (c *credentialNotices) report(notice protocol.Notice) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, wasFailed := c.active[notice.Key]
	// Suppress repeated polls and first healthy observations. Hold the lock
	// through publication so concurrent recovery cannot overtake the failure.
	if wasFailed == !notice.Cleared {
		return
	}
	if !notice.Cleared {
		if notice.At.IsZero() {
			// Retain the event's timestamp so replay is the same observation,
			// including when the original is still pending in the notice outbox.
			notice.At = time.Now().UTC()
		}
		c.active[notice.Key] = notice
	} else {
		delete(c.active, notice.Key)
	}
	c.announce(notice)
}

// replay publishes the current conditions in a new hub connection's notice
// context. Serialize publication with recovery so a resolved condition cannot
// be queued after its clear. The existing notice outbox coalesces each key.
func (c *credentialNotices) replay(publish func([]protocol.Notice)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	active := make([]protocol.Notice, 0, len(c.active))
	for _, notice := range c.active {
		active = append(active, notice)
	}
	publish(active)
}

func (c *credentialNotices) grant(key, service string, err error) {
	notice := protocol.Notice{
		Source: "oauth", Key: key,
		Title:   "the " + service + " login cannot be served to sandboxes",
		Cleared: err == nil,
	}
	if err != nil {
		notice.Detail = err.Error()
	}
	c.report(notice)
}
