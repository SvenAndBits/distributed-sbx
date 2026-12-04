package store

import (
	"context"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// GuestRelayEnv is generated from the last successful boot, never current
// deployment settings. Callers attach it at delivery.
func (s *Store) GuestRelayEnv(ctx context.Context, topicID string) (map[string]string, error) {
	snapshot, found, err := s.Lifecycle(ctx, topicID)
	if err != nil {
		return nil, fmt.Errorf("read armed guest relay: %w", err)
	}
	// Boots without declared leases have no relay environment.
	if !found || snapshot.ArmedRelay.Relay == nil || len(snapshot.ArmedRelay.Leases) == 0 {
		return nil, nil
	}
	armed := snapshot.ArmedRelay
	// Defends the caller from exporting another VM generation's public URLs.
	if armed.Generation != snapshot.ResourceGeneration {
		return nil, fmt.Errorf("armed guest relay belongs to another environment generation")
	}
	label, err := RelayTopicLabel(topicID)
	if err != nil {
		return nil, err
	}
	values := map[string]string{
		"SSL_CERT_FILE":       protocol.RelayCABundlePath,
		"REQUESTS_CA_BUNDLE":  protocol.RelayCABundlePath,
		"CURL_CA_BUNDLE":      protocol.RelayCABundlePath,
		"NODE_EXTRA_CA_CERTS": protocol.RelayCABundlePath,
	}
	for _, lease := range armed.Leases {
		address := armed.Relay.Scheme + "://" + lease.Subdomain + "." + label + "." + armed.Relay.Authority
		for _, name := range lease.Env {
			values[name] = address
		}
	}
	return values, nil
}
