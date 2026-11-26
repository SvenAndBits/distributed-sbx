package node

// SetLifecycleSeams sets the test seams around a lifecycle command's operation
// lock and the shutdown stop's wait for it.
func (n *Node) SetLifecycleSeams(beforeOperationLock, awaitingCommands func(topic string)) {
	n.beforeLifecycleOperationLock = beforeOperationLock
	n.awaitingLifecycleCommands = awaitingCommands
}
