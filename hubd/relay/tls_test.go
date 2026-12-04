package relay

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relayca"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func TestRelayTLSOnlySignsExistingSandboxTopicsAndNeverServesHubAPI(t *testing.T) {
	m, _ := fixture(t, http.NotFoundHandler())
	existing, found, err := m.Store.FindTopic(t.Context(), "topic")
	if err != nil || !found {
		t.Fatalf("fixture topic: %v", err)
	}
	if _, err := m.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "tpc_0123456789abcdef", NodeID: existing.NodeID}, "opn_tls_prepare", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	ca, err := relayca.New("example.com", "relay", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(m.TLSHandler())
	server.TLS = m.TLSConfig(ca)
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(ca.Certificate)
	for _, name := range []string{"app.t0123456789abcdef.example.com", "t0123456789abcdef.example.com", "app.tfedcba9876543210.example.com", "app.t0000000000000000.example.com", "app.deep.t0123456789abcdef.example.com", "app.t0123456789abcdef.other.com"} {
		conn, err := (&tls.Dialer{Config: &tls.Config{RootCAs: roots, ServerName: name, MinVersion: tls.VersionTLS12}}).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
		if name == "app.t0123456789abcdef.example.com" {
			if err != nil {
				t.Fatalf("valid SNI: %v", err)
			}
		} else if err == nil {
			t.Errorf("accepted forbidden SNI %s", name)
		}
		if conn != nil {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{RootCAs: roots, ServerName: "app.t0123456789abcdef.example.com", MinVersion: tls.VersionTLS13, ClientSessionCache: tls.NewLRUClientSessionCache(4)},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	for _, host := range []string{"foreign.example", "deep.app.t0123456789abcdef.example.com:8443", "app.t0123456789abcdef.example.com:8443"} {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://app.t0123456789abcdef.example.com:8443/api/settings", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Host = host
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "404") {
			t.Fatalf("relay leaked hub route for %s: %d %s", host, response.StatusCode, body)
		}
		if response.TLS == nil || response.TLS.DidResume {
			t.Fatal("relay handshake bypassed certificate eligibility through resumption")
		}
	}
	now := time.Now()
	m.Now = func() time.Time { return now }
	serial := func() string {
		connection, err := (&tls.Dialer{Config: &tls.Config{RootCAs: roots, ServerName: "app.t0123456789abcdef.example.com", MinVersion: tls.VersionTLS12, Time: func() time.Time { return now }}}).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		value := connection.(*tls.Conn).ConnectionState().PeerCertificates[0].SerialNumber.String()
		if err := connection.Close(); err != nil {
			t.Fatal(err)
		}
		return value
	}
	first := serial()
	if serial() != first {
		t.Fatal("leaf was not cached")
	}
	now = now.Add(46 * 24 * time.Hour)
	if serial() == first {
		t.Fatal("leaf was not renewed before half validity remained")
	}
	cacheSize := func() int { m.mu.Lock(); defer m.mu.Unlock(); return len(m.tlsLeaves) }
	m.mu.Lock()
	leaf := m.tlsLeaves["tpc_0123456789abcdef"]
	m.tlsLeaves = make(map[string]cachedLeaf)
	for i := range maxTLSLeaves {
		m.tlsLeaves[fmt.Sprintf("cached-%d", i)] = leaf
	}
	m.mu.Unlock()
	serial()
	if cacheSize() != maxTLSLeaves {
		t.Fatal("certificate cache exceeded its bound")
	}
	m.End("", "tpc_0123456789abcdef", "")
	if cacheSize() != maxTLSLeaves-1 {
		t.Fatal("topic termination retained its leaf")
	}
	m.End("", "", existing.NodeID)
	if cacheSize() != 0 {
		t.Fatal("node termination retained private leaves")
	}
	serial()
	m.sweep(now.Add(relayca.LeafValidity))
	if cacheSize() != 0 {
		t.Fatal("expired leaf survived the sweeper")
	}
	// The same client clock succeeds immediately before deletion, so the next
	// failure cannot be a not-yet-valid renewed certificate.
	serial()
	if _, err := m.Store.ForgetTopic(t.Context(), "tpc_0123456789abcdef", existing.NodeID); err != nil {
		t.Fatal(err)
	}
	connection, err := (&tls.Dialer{Config: &tls.Config{RootCAs: roots, ServerName: "app.t0123456789abcdef.example.com", MinVersion: tls.VersionTLS12, Time: func() time.Time { return now }}}).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
	if err == nil {
		_ = connection.Close()
		t.Fatal("deleted topic retained cached certificate access")
	}
	if cacheSize() != 0 {
		t.Fatal("deleted topic retained private cached leaf")
	}
}

func TestRelayHostCapAndOptionalTLSListener(t *testing.T) {
	for _, length := range []int{171, 172} {
		host := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", length-128)
		err := (Config{Host: host, Scheme: "https"}).Check("https://hub.example", nil)
		if (err == nil) != (length == 171) {
			t.Fatalf("host length %d: %v", length, err)
		}
	}
	if err := (Config{Host: "example.com", Scheme: "https"}).CheckListener("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []Config{{}, {Host: "relay.localhost", Scheme: "http"}} {
		if err := cfg.CheckListener("127.0.0.1:29301"); err == nil {
			t.Fatal("TLS listener accepted without https relay")
		}
	}
}
