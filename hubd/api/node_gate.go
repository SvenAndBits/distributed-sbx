package api

import "sync"

// nodeGate is what one node's reconnect reconciliation, notices, topic
// deletion and SSH delivery take turns on.
type nodeGate struct {
	mu sync.Mutex
	// SSH waits only for reconciliation, not the node delivery protected by mu.
	// The barrier identity includes the connection URL as well as daemon ID.
	sshMu      sync.Mutex
	sshBarrier *sshReconciliation
}

// gate is the lock for one node, made the first time it is asked for.
func (a *API) gate(nodeID string) *nodeGate {
	a.gatesMu.Lock()
	defer a.gatesMu.Unlock()

	if a.gates == nil {
		a.gates = map[string]*nodeGate{}
	}
	gate, ok := a.gates[nodeID]
	if !ok {
		gate = &nodeGate{}
		a.gates[nodeID] = gate
	}

	return gate
}
