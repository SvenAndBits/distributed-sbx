package vm

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestGuestRelayRoutesLocalHTTPAndHTTPSAndIsolatesHeaders(t *testing.T) {
	for _, encrypted := range []bool{false, true} {
		t.Run(strconv.FormatBool(encrypted), func(t *testing.T) {
			upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					return
				}
				if r.Host != "app.t0123456789abcdef.relay.localhost:31000" || r.Header.Get("X-Forwarded-Proto") != "http" || r.Header.Get("X-Forwarded-Port") != "31000" || r.Header.Get("X-Forwarded-For") == "spoof" {
					t.Error("proxy did not establish forwarding facts")
				}
				for _, cookie := range r.Cookies() {
					if reservedRelayCookie(cookie.Name) {
						t.Error("reserved cookie forwarded")
					}
				}
				w.Header().Add("Set-Cookie", "session=ok; Domain=.T0123456789ABCDEF.RELAY.LOCALHOST; Path=/")
				w.Header().Add("Set-Cookie", "foreign=bad; Domain=relay.localhost; Path=/")
				w.Header().Add("Set-Cookie", "__Secure-distributed_relay_topic=bad; Path=/")
				_, _ = io.WriteString(w, r.URL.RequestURI())
			}))
			if encrypted {
				upstream.StartTLS()
			} else {
				upstream.Start()
			}
			t.Cleanup(upstream.Close)
			address, err := url.Parse(upstream.URL)
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(address.Port())
			if err != nil {
				t.Fatal(err)
			}
			proxy, err := NewGuestRelayProxy(RelayProxyConfig{TopicID: "tpc_0123456789abcdef", Relay: protocol.RelayAuthority{Authority: "relay.localhost:31000", Scheme: "http"}, Leases: []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: port}}})
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(proxy)
			t.Cleanup(server.Close)
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/login?next=%2Fapp", nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Host = "app.t0123456789abcdef.relay.localhost:31000"
			request.Header.Set("X-Forwarded-For", "spoof")
			request.Header.Set("Cookie", "ordinary=yes; __Host-distributed_session=secret; __Host-distributed_relay=secret; __Secure-distributed_relay_topic=secret")
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK || string(body) != "/login?next=%2Fapp" {
				t.Fatalf("proxy response: %d %s", response.StatusCode, body)
			}
			cookies := response.Cookies()
			if len(cookies) != 1 || cookies[0].Name != "session" {
				t.Fatalf("cookie isolation: %+v", cookies)
			}
			request.Host = "unknown.t0123456789abcdef.relay.localhost:31000"
			response, err = server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusNotFound {
				t.Fatalf("unknown host: %d", response.StatusCode)
			}
		})
	}
}

func TestGuestRelayPresentsItsHubSignedLeaf(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer backend.Close()
	u, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	material := relayMaterial(t)
	sibling := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer sibling.Close()
	siblingURL, err := url.Parse(sibling.URL)
	if err != nil {
		t.Fatal(err)
	}
	siblingPort, err := strconv.Atoi(siblingURL.Port())
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewGuestRelayProxy(RelayProxyConfig{TopicID: "tpc_0123456789abcdef", Relay: protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"}, Leases: []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: port}, {Key: "auth", Subdomain: "auth", Port: siblingPort}}, TLS: material})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(proxy)
	server.TLS = proxy.TLS
	server.StartTLS()
	defer server.Close()
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(material.CA)) {
		t.Fatal("invalid root")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://app.t0123456789abcdef.relay.example:31000/", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("HTTPS proxy status: %d", response.StatusCode)
	}
	request.Host = "auth.t0123456789abcdef.relay.example:31000"
	response, err = (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("SNI/Host mismatch: %d", response.StatusCode)
	}
	unknown := &tls.Dialer{Config: &tls.Config{RootCAs: roots, ServerName: "unknown.t0123456789abcdef.relay.example", MinVersion: tls.VersionTLS12}}
	connection, err := unknown.DialContext(t.Context(), "tcp", server.Listener.Addr().String())
	if err == nil {
		_ = connection.Close()
		t.Fatal("undeclared SNI completed TLS handshake")
	}
}

func TestRelayHostsReplaceOnlyTheirOwnBlock(t *testing.T) {
	file := filepath.Join(t.TempDir(), "hosts")
	if err := os.WriteFile(file, []byte("127.0.0.1 localhost\n192.0.2.2 retained.example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	config := RelayProxyConfig{TopicID: "tpc_0123456789abcdef", Relay: protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"}, Leases: []protocol.RelayLeaseBoot{{Subdomain: "app"}}}
	if err := ReplaceRelayHosts(file, config); err != nil {
		t.Fatal(err)
	}
	config.Leases = []protocol.RelayLeaseBoot{{Subdomain: "auth"}}
	if err := ReplaceRelayHosts(file, config); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Count(text, relayHostsBegin) != 1 || strings.Contains(text, "app.t0123456789abcdef") || !strings.Contains(text, "192.0.2.2 retained.example") || !strings.Contains(text, "127.0.0.1 auth.t0123456789abcdef.relay.example") || !strings.Contains(text, "::1 auth.t0123456789abcdef.relay.example") {
		t.Fatalf("hosts replacement: %s", text)
	}
}
