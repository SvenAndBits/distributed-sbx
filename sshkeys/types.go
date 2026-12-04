// Package sshkeys defines the public SSH configuration shared by hub and node.
// Private keys are imported and used only by hubd; snapshots contain no secrets.
package sshkeys

import (
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Key is an immutable public identity. Reimporting a deleted key assigns a new ID.
type Key struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Algorithm   string `json:"algorithm"`
	Fingerprint string `json:"fingerprint"`
	PublicKey   string `json:"publicKey"`
	CreatedAt   string `json:"createdAt"`
}

// Settings is the editable global configuration. Empty selections are deliberate:
// normal SSH agent discovery, and unsigned commits without managed identity.
type Settings struct {
	AuthenticationKeyID  string `json:"authenticationKeyId"`
	SigningKeyID         string `json:"signingKeyId"`
	CommitterName        string `json:"committerName"`
	CommitterEmail       string `json:"committerEmail"`
	AdditionalKnownHosts string `json:"additionalKnownHosts"`
}

// Snapshot is a complete, public, restart-pinned configuration. KnownHosts includes
// bundled trust as well as additions, so a reconnect cannot change applied trust.
type Snapshot struct {
	Revision uint64 `json:"revision"`
	Keys     []Key  `json:"keys"`
	Settings
	KnownHosts string `json:"knownHosts"`
	// Source pins repository destinations alongside key selection and trust.
	Source             *protocol.RepositorySource  `json:"source,omitempty"`
	RepositoryEndpoint *protocol.SSHEndpoint       `json:"repositoryEndpoint,omitempty"`
	Project            *projectidentity.Descriptor `json:"project,omitempty"`
}

// Binding identifies exactly one accepted operation and guest boot. BootID is
// empty in pending state until the node acknowledges the public application.
type Binding struct {
	OperationID string `json:"operationId"`
	Generation  uint64 `json:"generation"`
	Epoch       uint64 `json:"epoch"`
	BootID      string `json:"bootId"`
	Revision    uint64 `json:"revision"`
}

// Application couples the exact public snapshot with its lifecycle binding.
type Application struct {
	Binding  Binding  `json:"binding"`
	Snapshot Snapshot `json:"snapshot"`
}

// TopicState retains applied evidence after retirement for drift and diagnostics.
// Only a binding whose epoch equals Epoch can be eligible for agent requests.
type TopicState struct {
	Epoch   uint64       `json:"epoch"`
	Pending *Application `json:"pending"`
	Applied *Application `json:"applied"`
}
