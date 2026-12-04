package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func ArmGuestRelay(ctx context.Context, shell RelayTrustShell, config RelayProxyConfig) (protocol.RelayProxyStatus, error) {
	encoded, err := json.Marshal(config)
	if err != nil {
		return protocol.RelayProxyStatus{}, fmt.Errorf("encode guest proxy command: %w", err)
	}
	stdout, stderr, exit, err := shell.RunAsRoot(ctx, shellQuote(LayerBinary)+" relay-proxy start", "/", map[string]string{RelayProxyConfigEnv: string(encoded)})
	if err != nil {
		return protocol.RelayProxyStatus{}, fmt.Errorf("arm guest relay: %w", err)
	}
	if exit != 0 {
		status := protocol.RelayProxyStatus{Error: strings.TrimSpace(stderr)}
		return status, fmt.Errorf("guest relay proxy: %s", status.Error)
	}
	var status protocol.RelayProxyStatus
	if err := json.Unmarshal([]byte(stdout), &status); err != nil {
		return status, fmt.Errorf("read guest relay readiness: %w", err)
	}
	if !status.Up {
		return status, fmt.Errorf("guest relay proxy is down: %s", status.Error)
	}
	return status, nil
}

func GuestRelayStatus(ctx context.Context, shell RelayTrustShell) (protocol.RelayProxyStatus, error) {
	stdout, stderr, exit, err := shell.RunAsRoot(ctx, shellQuote(LayerBinary)+" relay-proxy status", "/", nil)
	if err != nil {
		return protocol.RelayProxyStatus{}, fmt.Errorf("inspect guest relay: %w", err)
	}
	if exit != 0 {
		return protocol.RelayProxyStatus{}, fmt.Errorf("inspect guest relay: %s", strings.TrimSpace(stderr))
	}
	var status protocol.RelayProxyStatus
	if err := json.Unmarshal([]byte(stdout), &status); err != nil {
		return status, fmt.Errorf("decode guest relay status: %w", err)
	}
	return status, nil
}
