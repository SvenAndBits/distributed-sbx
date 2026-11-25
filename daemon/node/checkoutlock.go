package node

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
)

type checkoutRead struct {
	dir       string
	lock      *sync.RWMutex
	topic     string
	readers   int
	succeeded bool
	retired   bool
	preparing bool
}

// BeginCheckoutRead keeps the hub's configuration read and the later VM source
// copy in one read interval. The operation ID makes repeated delivery idempotent.
func (n *Node) BeginCheckoutRead(operation, dir string) error {
	return n.beginCheckoutRead(operation, dir, "", false)
}

func (n *Node) beginCheckoutRead(operation, dir, topic string, reading bool) error {
	lock := n.checkoutLock(dir)
	n.checkoutMu.Lock()
	if old, ok := n.checkoutReads[operation]; ok {
		err := reuseCheckoutRead(old, dir, topic, reading)
		n.checkoutMu.Unlock()
		return err
	}
	n.checkoutMu.Unlock()
	lock.RLock()
	n.checkoutMu.Lock()
	defer n.checkoutMu.Unlock()
	if old, ok := n.checkoutReads[operation]; ok {
		lock.RUnlock()
		return reuseCheckoutRead(old, dir, topic, reading)
	}
	if n.lifecycleCtx.Err() != nil {
		lock.RUnlock()
		return fmt.Errorf("begin checkout read: %w", n.lifecycleCtx.Err())
	}
	if n.checkoutReads == nil {
		n.checkoutReads = map[string]*checkoutRead{}
	}
	read := &checkoutRead{dir: dir, lock: lock, topic: topic}
	if reading {
		read.readers = 1
	}
	n.checkoutReads[operation] = read
	return nil
}

func reuseCheckoutRead(read *checkoutRead, dir, topic string, reading bool) error {
	// Caller validation: retirement fences late requests, including ones whose
	// release arrived before any checkout identity was registered.
	if read.retired {
		return errors.New("checkout read operation was canceled")
	}
	// Caller validation: an operation cannot transfer another topic's checkout.
	if read.dir != dir || read.topic != topic {
		return errors.New("checkout read operation names another topic or directory")
	}
	if reading {
		read.readers++
	}
	return nil
}

// EndCheckoutRead abandons a command which could not be assembled or executed.
func (n *Node) EndCheckoutRead(operation string) {
	n.checkoutMu.Lock()
	defer n.checkoutMu.Unlock()
	if n.checkoutReads == nil {
		n.checkoutReads = map[string]*checkoutRead{}
	}
	read := n.checkoutReads[operation]
	if read == nil { // A release can arrive before the corresponding GET.
		read = &checkoutRead{}
		n.checkoutReads[operation] = read
	}
	n.endCheckoutReadLocked(read)
}

func (n *Node) endCheckoutReadLocked(read *checkoutRead) {
	read.retired = true
	// Disk integrity: an abandoned command cannot unlock an HTTP read still
	// accessing the checkout. Its last reader releases the shared interval.
	if read.readers == 0 && !read.preparing && read.lock != nil {
		read.lock.RUnlock()
		read.lock = nil
	}
	// Keep one ephemeral tombstone per retired operation until daemon exit.
	// Expiry or deletion would admit late GETs after their DELETE was acknowledged.
	// Transport requests cannot survive a daemon restart, so persistence is unnecessary.
}

func (n *Node) finishCheckoutFile(operation string, failed bool) bool {
	n.checkoutMu.Lock()
	defer n.checkoutMu.Unlock()
	read := n.checkoutReads[operation]
	read.readers--
	if !failed {
		read.succeeded = true
	}
	if read.retired {
		n.endCheckoutReadLocked(read)
	} else if read.readers == 0 && !read.preparing && !read.succeeded {
		// Transport cancellation or another file-read failure does not retire
		// the operation. Release an entirely failed interval for same-ID retry,
		// but preserve any concurrent successful read or preparation's interval.
		read.lock.RUnlock()
		delete(n.checkoutReads, operation)
	}
	return read.retired
}

func (n *Node) endTopicCheckoutReads(topic string) {
	n.checkoutMu.Lock()
	defer n.checkoutMu.Unlock()
	for _, read := range n.checkoutReads {
		if read.topic == topic {
			n.endCheckoutReadLocked(read)
		}
	}
}

func (n *Node) takeCheckoutRead(operation string) (func(), error) {
	n.checkoutMu.Lock()
	defer n.checkoutMu.Unlock()
	read, ok := n.checkoutReads[operation]
	if !ok {
		return nil, nil
	} // Commands restored after a daemon restart acquire a fresh read lock.
	if read.retired {
		return nil, errors.New("checkout read operation was canceled")
	} // Retired commands cannot acquire a fresh, unstamped source interval.
	if read.preparing {
		return nil, errors.New("checkout read operation is already preparing")
	} // Redelivery cannot transfer a preparation's interval twice.
	read.preparing = true
	return func() {
		n.checkoutMu.Lock()
		defer n.checkoutMu.Unlock()
		read.preparing = false
		n.endCheckoutReadLocked(read)
	}, nil
}

// checkoutLock serializes mutations of a shared checkout against its readers.
// Preparations keep the shared lock through the VM's source copy, not just
// configuration decoding. Independent preparations may read concurrently.
func (n *Node) checkoutLock(dir string) *sync.RWMutex {
	n.checkoutMu.Lock()
	defer n.checkoutMu.Unlock()
	if n.checkoutLocks == nil {
		n.checkoutLocks = make(map[string]*sync.RWMutex)
	}
	dir = filepath.Clean(dir)
	lock := n.checkoutLocks[dir]
	if lock == nil { // First operation on this checkout owns its lock identity.
		lock = &sync.RWMutex{}
		n.checkoutLocks[dir] = lock
	}
	return lock
}
