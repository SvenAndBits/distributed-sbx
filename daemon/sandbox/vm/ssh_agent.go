package vm

import (
	"context"
	"net"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sshagent"
)

// SSHAgentConfig contains public launch parameters only. User must be the actual
// image user, and RuntimeDir must be provisioned for that user before launch.
type SSHAgentConfig struct {
	User       string
	RuntimeDir string
	// Apply acknowledges the exact node-owned operation/epoch/public snapshot.
	// Apply and Validate run under the topic lifecycle lock; they must not
	// re-enter the manager's lifecycle methods.
	Apply func(context.Context, string) error
	// Validate rechecks the node-owned operation/epoch on every request and reply.
	Validate func(context.Context) error
	Handle   sshagent.Handler
	// Fleet uses the same protected runtime/exec custody, with its own binary
	// and independently multiplexed protocol. Git keeps its existing defaults.
	Binary       string
	Announcement string
	Connect      func(context.Context, net.Conn) error
	Serve        func(context.Context, net.Conn) error
}

// SSHAgentBridge owns both the helper exec and its runtime TCP stream. Done is
// bridge failure, not proof of helper exit; Close reports cleanup uncertainty.
type SSHAgentBridge interface {
	Done() <-chan struct{}
	Wait() error
	Close() error
}
