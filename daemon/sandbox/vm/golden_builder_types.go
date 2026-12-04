package vm

import (
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// GoldenRequest carries only the builder's registry capability, never topic credentials.
type GoldenRequest struct {
	Command                        protocol.GoldenCheck
	Config                         *sandbox.Config
	Build                          golden.Build
	Refs                           []string
	Bearer, Endpoint, DefaultImage string
}

type GoldenResult struct {
	DiskPath string
	Skipped  []string
	Tools    storage.E2FS
	Deferred string
}
