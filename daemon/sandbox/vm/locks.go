package vm

import (
	"context"
	"fmt"
	"sync"
)

// topicLocks serialises work per topic: two operations on one topic never
// interleave, and operations on different topics do not wait for each other.
//
// A channel rather than a sync.Mutex because acquiring has to be cancellable —
// every operation here is minutes of hypervisor work, and a caller whose
// context is done should get its error rather than block behind a boot it no
// longer cares about.
type topicLocks struct {
	mu sync.Mutex
	// held maps a topic to its one-slot semaphore. Entries are kept for the
	// life of the manager: a node's topics are counted in the dozens, and
	// reclaiming them means knowing nobody is about to take the same lock.
	held map[string]chan struct{}
}

func newTopicLocks() *topicLocks {
	return &topicLocks{held: make(map[string]chan struct{})}
}

// acquire blocks until the topic is free, and returns the release. The error is
// the context's, and on error nothing is held.
func (l *topicLocks) acquire(ctx context.Context, topic string) (release func(), err error) {
	l.mu.Lock()
	sem, ok := l.held[topic]
	if !ok {
		sem = make(chan struct{}, 1)
		l.held[topic] = sem
	}
	l.mu.Unlock()

	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for topic %s: %w", topic, ctx.Err())
	}
}
