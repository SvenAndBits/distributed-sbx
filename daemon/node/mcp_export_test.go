package node

// MCPTestPreparation mints the same credential as VM preparation without
// starting a sandbox runtime. Only the external integration tests can call it;
// this file and constructor are absent from every production binary.
func MCPTestPreparation(topic string) (*Node, string, func()) {
	credential := newMCPCredential()
	n := &Node{prep: map[string]*sandboxPrep{topic: {status: prepReady, mcpCredential: credential}}}
	return n, credential, func() {
		n.prepMu.Lock()
		defer n.prepMu.Unlock()
		n.prep[topic].mcpCredential = ""
	}
}
