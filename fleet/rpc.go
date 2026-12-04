package fleet

import (
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh/agent"
)

type ConfigRequest struct {
	TopicID    string `json:"topicId"`
	Generation uint64 `json:"generation"`
}
type (
	ConfigResponse struct {
		Targets []Target `json:"targets"`
	}
	OpenRequest struct {
		TopicID    string          `json:"topicId"`
		Generation uint64          `json:"generation"`
		Binding    sshkeys.Binding `json:"binding"`
	}
)

type (
	OpenResponse struct {
		SocketID string `json:"socketId"`
	}
	SocketRequest struct {
		SocketID string `json:"socketId"`
	}
	BindRequest struct {
		SocketID string `json:"socketId"`
		Data     []byte `json:"data"`
	}
)

type Identity struct {
	MachineID string      `json:"machineId"`
	Key       sshkeys.Key `json:"key"`
}
type (
	IdentitiesResponse struct {
		Identities []Identity `json:"identities"`
	}
	SignRequest struct {
		SocketID  string               `json:"socketId"`
		MachineID string               `json:"machineId"`
		Data      []byte               `json:"data"`
		Flags     agent.SignatureFlags `json:"flags"`
	}
)

// Listing is live discovery only, not cached signing authority.
type Listing struct {
	ConfigPath string  `json:"configPath"`
	Machines   []Entry `json:"machines"`
}
type Entry struct {
	ID          string   `json:"id"`
	Aliases     []string `json:"aliases"`
	Description string   `json:"description"`
	Name        string   `json:"name"`
	Account     string   `json:"account"`
	Target      string   `json:"target"`
}
