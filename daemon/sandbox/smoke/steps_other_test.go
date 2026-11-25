//go:build sandboxvm && !linux

package smoke

// The guest TCP flow-control and managed-SSH steps assert against the guest
// kernel's socket table and the agent bridge the way their Linux runs always
// have; on another host the smoke walks the rest.
func tcpFlowSteps() []step   { return nil }
func sshConfigSteps() []step { return nil }
