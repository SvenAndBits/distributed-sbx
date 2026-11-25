package node

import (
	"context"
	"fmt"
	"sync"
)

// contextMutex keeps ordinary lifecycle serialization while allowing dependent
// background workers to abandon a wait on shutdown. It spawns no waiter goroutine.
type contextMutex struct {
	once sync.Once
	held chan struct{}
}

func (m *contextMutex) initialize() { m.once.Do(func() { m.held = make(chan struct{}, 1) }) }

func (m *contextMutex) Lock() {
	m.initialize()
	m.held <- struct{}{}
}

func (m *contextMutex) LockContext(ctx context.Context) error {
	m.initialize()
	select {
	case m.held <- struct{}{}:
		if err := ctx.Err(); err != nil {
			m.Unlock()
			return fmt.Errorf("acquire lifecycle lock: %w", err)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("acquire lifecycle lock: %w", ctx.Err())
	}
}

func (m *contextMutex) Unlock() { <-m.held }
