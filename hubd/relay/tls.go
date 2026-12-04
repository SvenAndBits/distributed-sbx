package relay

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relayca"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// Bound private leaf material even when topics churn faster than lifecycle cleanup.
const maxTLSLeaves = 256

type cachedLeaf struct {
	certificate *tls.Certificate
	node        string
}

// TLSConfig mints in-memory leaves only for existing topic names. A deleted
// topic is refused even if its leaf was cached.
func (m *Leases) TLSConfig(authority *relayca.Authority) *tls.Config {
	base := strings.Split(m.Config.Host, ":")[0]
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		// Resumption skips GetCertificate in TLS 1.3; every handshake must
		// recheck whether its topic still exists.
		SessionTicketsDisabled: true,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			prefix, matches := strings.CutSuffix(strings.ToLower(hello.ServerName), "."+base)
			labels := strings.Split(prefix, ".")
			// The TLS caller may only select a two-label declared relay name.
			if !matches || len(labels) != 2 || !dnsName(labels[0]) || len(labels[1]) != 17 || labels[1][0] != 't' {
				return nil, errors.New("relay TLS requires a sandbox topic hostname")
			}
			id := "tpc_" + labels[1][1:]
			if _, err := store.RelayTopicLabel(id); err != nil {
				return nil, fmt.Errorf("relay TLS topic: %w", err)
			}
			topic, found, err := m.Store.FindTopic(hello.Context(), id)
			if err != nil {
				return nil, fmt.Errorf("lookup relay TLS topic: %w", err)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			if !found || m.closed {
				delete(m.tlsLeaves, id)
				return nil, errors.New("relay TLS topic is not an existing sandbox")
			}
			now := m.now()
			if cached, ok := m.tlsLeaves[id]; ok && now.Before(cached.certificate.Leaf.NotAfter.Add(-relayca.LeafValidity/2)) {
				return cached.certificate, nil
			}
			leaf, err := authority.Issue(labels[1], now)
			if err != nil {
				return nil, fmt.Errorf("issue relay topic certificate: %w", err)
			}
			if m.tlsLeaves == nil {
				m.tlsLeaves = make(map[string]cachedLeaf)
			}
			delete(m.tlsLeaves, id)
			if len(m.tlsLeaves) >= maxTLSLeaves {
				oldest := ""
				for candidate, cached := range m.tlsLeaves {
					if oldest == "" || cached.certificate.Leaf.NotAfter.Before(m.tlsLeaves[oldest].certificate.Leaf.NotAfter) {
						oldest = candidate
					}
				}
				delete(m.tlsLeaves, oldest)
			}
			m.tlsLeaves[id] = cachedLeaf{certificate: leaf, node: topic.NodeID}
			return leaf, nil
		},
	}
}

// TLSHandler never dispatches to the hub mux. Forwarding metadata arriving on
// this directly terminated listener is untrusted regardless of its caller.
func (m *Leases) TLSHandler() http.Handler {
	router := m.Router(http.NotFoundHandler())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name := range r.Header {
			if strings.HasPrefix(strings.ToLower(name), "x-forwarded-") {
				r.Header.Del(name)
			}
		}
		r.Header.Del("Forwarded")
		r.Header.Del("X-Real-Ip")
		router.ServeHTTP(w, r)
	})
}
