package vm

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/relayhttp"
)

const (
	RelayProxyConfigEnv   = "DISTRIBUTED_RELAY_PROXY_CONFIG"
	guestProxyDialTimeout = 3 * time.Second
)

// RelayProxyConfig is passed to the hidden guest process through exec env. It
// includes a delivery-only leaf key and must never be written to a guest file.
type RelayProxyConfig struct {
	TopicID string                    `json:"topicId"`
	Relay   protocol.RelayAuthority   `json:"relay"`
	Leases  []protocol.RelayLeaseBoot `json:"leases"`
	TLS     *protocol.RelayGuestTLS   `json:"tls,omitempty"`
}

func (RelayProxyConfig) String() string     { return "RelayProxyConfig{REDACTED}" }
func (c RelayProxyConfig) GoString() string { return c.String() }

// GuestRelayProxy serves only explicitly declared names on the guest loopback.
type GuestRelayProxy struct {
	Port    int
	TLS     *tls.Config
	handler http.Handler
}

func NewGuestRelayProxy(config RelayProxyConfig) (*GuestRelayProxy, error) {
	if len(config.TopicID) != 20 || !strings.HasPrefix(config.TopicID, "tpc_") {
		return nil, errors.New("relay proxy requires a canonical topic id")
	}
	for _, c := range config.TopicID[4:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return nil, errors.New("relay proxy requires a canonical topic id")
		}
	}
	u, err := url.Parse(config.Relay.Scheme + "://" + config.Relay.Authority)
	if err != nil || u.Host != config.Relay.Authority || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("relay proxy authority is invalid")
	}
	port := 443
	if config.Relay.Scheme == "http" {
		port = 80
		if u.Hostname() != "localhost" && !strings.HasSuffix(u.Hostname(), ".localhost") {
			return nil, errors.New("plaintext relay requires localhost")
		}
	} else if config.Relay.Scheme != "https" {
		return nil, errors.New("relay proxy scheme is invalid")
	}
	if u.Port() != "" {
		port, err = strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 {
			return nil, errors.New("relay proxy port is invalid")
		}
	}
	proxy := &GuestRelayProxy{Port: port}
	if config.Relay.Scheme == "https" {
		if err := ValidateRelayTrust(config.TopicID, &config.Relay, config.TLS, time.Now()); err != nil {
			return nil, err
		}
		pair, err := tls.X509KeyPair([]byte(config.TLS.Certificate), []byte(config.TLS.PrivateKey))
		if err != nil {
			return nil, fmt.Errorf("load guest relay leaf: %w", err)
		}
		proxy.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, SessionTicketsDisabled: true}
	}
	topicDomain := "t" + config.TopicID[4:] + "." + u.Hostname()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("read guest interface addresses: %w", err)
	}
	targets := make(map[string]*url.URL, len(config.Leases))
	for _, lease := range config.Leases {
		if !relayDNSLabel(lease.Subdomain) || lease.Port < 1 || lease.Port > 65535 || lease.Port == port {
			return nil, fmt.Errorf("invalid guest relay declaration %s", lease.Key)
		}
		address := lease.Address
		ip := net.ParseIP(address)
		if address == "" || ip != nil && ip.IsUnspecified() {
			address = "127.0.0.1"
			ip = net.ParseIP(address)
		}
		local := ip != nil && ip.IsLoopback()
		for _, candidate := range addresses {
			if network, ok := candidate.(*net.IPNet); ok && ip != nil && ip.Equal(network.IP) {
				local = true
			}
		}
		// A declaration may narrow a local listener, never turn this into an
		// unrestricted forward proxy to another machine.
		if !local {
			return nil, fmt.Errorf("relay declaration %s address is not guest-local", lease.Key)
		}
		name := lease.Subdomain + "." + topicDomain
		if _, exists := targets[name]; exists {
			return nil, errors.New("duplicate guest relay name")
		}
		targets[name] = &url.URL{Scheme: "http", Host: net.JoinHostPort(address, strconv.Itoa(lease.Port))}
	}
	if proxy.TLS != nil {
		pair := proxy.TLS.Certificates[0]
		proxy.TLS.Certificates = nil
		proxy.TLS.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			// The guest listener serves only declared names, including at TLS setup.
			if targets[strings.ToLower(hello.ServerName)] == nil {
				return nil, errors.New("unknown guest relay server name")
			}
			return &pair, nil
		}
	}
	proxy.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, incomingPort := r.Host, ""
		if strings.Contains(host, ":") {
			var err error
			host, incomingPort, err = net.SplitHostPort(host)
			if err != nil {
				http.NotFound(w, r)
				return
			}
		}
		if incomingPort == "" {
			if config.Relay.Scheme == "https" {
				incomingPort = "443"
			} else {
				incomingPort = "80"
			}
		}
		target := targets[strings.ToLower(host)]
		// A TLS connection cannot select a different declaration through Host.
		if r.TLS != nil && !strings.EqualFold(r.TLS.ServerName, host) {
			http.NotFound(w, r)
			return
		}
		if target == nil || incomingPort != strconv.Itoa(port) {
			http.NotFound(w, r)
			return
		}
		dialer := &net.Dialer{Timeout: guestProxyDialTimeout}
		scheme, err := relayhttp.ProbeScheme(r.Context(), dialer.DialContext, target.Host, r.Host)
		if err != nil {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "declared relay target is not listening", http.StatusServiceUnavailable)
			return
		}
		upstream := *target
		upstream.Scheme = scheme
		// Only a validated guest-local target reaches this transport.
		transport := &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: guestProxyDialTimeout, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true} //nolint:gosec // local application certificates may be self-signed
		defer transport.CloseIdleConnections()
		reverse := &httputil.ReverseProxy{
			Transport: transport,
			Rewrite: func(p *httputil.ProxyRequest) {
				p.SetURL(&upstream)
				p.Out.Host = p.In.Host
				for name := range p.Out.Header {
					if strings.HasPrefix(strings.ToLower(name), "x-forwarded-") {
						p.Out.Header.Del(name)
					}
				}
				p.Out.Header.Del("Forwarded")
				p.Out.Header.Del("X-Real-Ip")
				p.SetXForwarded()
				p.Out.Header.Set("X-Forwarded-Proto", config.Relay.Scheme)
				p.Out.Header.Set("X-Forwarded-Port", strconv.Itoa(port))
				p.Out.Header.Del("Cookie")
				for _, cookie := range p.In.Cookies() {
					if !reservedRelayCookie(cookie.Name) {
						p.Out.AddCookie(cookie)
					}
				}
			},
			ModifyResponse: func(response *http.Response) error {
				cookies := response.Cookies()
				response.Header.Del("Set-Cookie")
				for _, cookie := range cookies {
					if reservedRelayCookie(cookie.Name) {
						continue
					}
					if cookie.Domain != "" && strings.TrimPrefix(strings.ToLower(cookie.Domain), ".") != topicDomain {
						continue
					}
					response.Header.Add("Set-Cookie", cookie.String())
				}
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "declared relay target is not listening", http.StatusServiceUnavailable)
			},
		}
		reverse.ServeHTTP(w, r)
	})
	return proxy, nil
}

func (p *GuestRelayProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.handler.ServeHTTP(w, r)
}

func reservedRelayCookie(name string) bool {
	return name == "__Host-distributed_session" || name == "__Host-distributed_relay" || name == "__Secure-distributed_relay_topic"
}

func relayDNSLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for _, c := range label {
		if c != '-' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}
