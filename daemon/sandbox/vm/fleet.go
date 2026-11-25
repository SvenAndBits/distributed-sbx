package vm

import (
	"context"

	"github.com/SvenAndBits/distributed-sbx/fleet"
)

const (
	FleetRuntimeDir = "/run/distributed-fleet"
	LayerFleet      = LayerMount + "/bin/distributed-fleet"
	LayerFleetAgent = LayerMount + "/bin/distributed-fleet-agent"
)

type FleetAgentBridge interface {
	SSHAgentBridge
	Configure(context.Context, []fleet.Target) (string, error)
}
