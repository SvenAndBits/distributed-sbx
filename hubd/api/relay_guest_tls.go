package api

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// relayGuestTLS runs after command pinning, on every delivery. Redelivery may
// issue a new leaf; the node reports the expiry of the leaf it actually armed.
func (a *API) relayGuestTLS(ctx context.Context, command *protocol.LifecycleCommand) error {
	command.RelayTLS = nil
	if command.Relay == nil || command.Relay.Scheme != "https" || len(command.RelayLeases) == 0 {
		return nil
	}
	label, err := store.RelayTopicLabel(command.TopicID)
	if err != nil {
		return fmt.Errorf("guest relay topic label: %w", err)
	}
	_, guest, err := a.Store.RelayAuthorities(ctx, strings.Split(command.Relay.Authority, ":")[0])
	if err != nil {
		return fmt.Errorf("relay_guest_trust_unavailable: %w", err)
	}
	leaf, err := guest.Issue(label, a.now())
	if err != nil {
		return fmt.Errorf("sign guest relay certificate: %w", err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
	if err != nil {
		return fmt.Errorf("encode guest relay key: %w", err)
	}
	command.RelayTLS = &protocol.RelayGuestTLS{
		CA:          string(guest.CertificatePEM),
		Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Certificate[0]})),
		PrivateKey:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})),
		ExpiresAt:   store.Stamp(leaf.Leaf.NotAfter),
	}
	return nil
}
