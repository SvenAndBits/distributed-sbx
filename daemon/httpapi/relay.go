package httpapi

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/relayhttp"
)

// The relay routes are the node's end of a relay lease: the hub tells this
// node which port a lease reaches, and then reverse-proxies the browser's
// requests for it here. daemon/node/relay.go decides which socket that is and
// whether the port is still the topic's; this file is the HTTP around it.
//
// Every route is behind the node's hub token. Nothing a
// browser sends reaches this daemon directly — the hub is in between, and the
// hub is where the lease's cookie is checked. The node validates the target
// for every request and never lets the hub's credential travel on: the target
// is a program an agent is running, and
// the bearer that opens this machine is not for it.

// probeRelay is POST /relay-probe. Answers 200 with the target's scheme, 404 when the
// topic is not listening on the port. Ports are authorized from guest init's
// Linux network namespace on either host OS.
func (s *Server) probeRelay(w http.ResponseWriter, r *http.Request) {
	var req protocol.RelayTarget
	if !s.decode(w, r, &req) {
		return
	}

	result, err := s.Node.ProbeRelay(r.Context(), req)
	if err != nil {
		s.failFrom(w, err)
		return
	}

	s.respond(w, http.StatusOK, result)
}

// relay is /relay/{path...} for every method: one request with a hub-authorized
// target, reverse-proxied to its current listener with the path below
// the relay prefix and the query as they came. WebSocket upgrades ride the
// same route — the proxy hands the connection over when the target agrees.
//
// Headers, on the way in: Host is the public host the browser used, unless the
// lease asked for the target's own; the hub's Forwarded and X-Forwarded-*
// values pass through as the hub set them, since only the hub saw the
// browser; Authorization is removed, for the reason at the top of the file.
// On the way out: a cookie the target sets is stripped of its Domain, because
// a Domain that names the target's host is one the browser would refuse and
// a host-only cookie on the lease's origin is what works.
func (s *Server) relay(w http.ResponseWriter, r *http.Request) {
	var target protocol.RelayTarget
	if err := json.Unmarshal([]byte(r.Header.Get(protocol.RelayTargetHeader)), &target); err != nil {
		s.relayFail(w, http.StatusBadRequest, fmt.Errorf("invalid relay target header: %w", err))
		return
	}
	r.Header.Del(protocol.RelayTargetHeader)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	r = r.WithContext(ctx)
	destination, err := s.Node.Resolve(ctx, target)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, node.ErrSandboxNotReady):
			status = http.StatusServiceUnavailable
		case errors.Is(err, node.ErrInvalid):
			status = http.StatusBadRequest
		case errors.Is(err, node.ErrNotFound):
			status = http.StatusNotFound
		}
		s.relayFail(w, status, err)
		return
	}

	// Strip only the relay prefix. RawPath preserves the target's encoded path.
	escaped := r.URL.EscapedPath()
	// Split routing segments before unescaping: encoded slashes belong to the target.
	r.URL.RawPath = strings.TrimPrefix(escaped, "/relay")
	path, err := url.PathUnescape(r.URL.RawPath)
	if err != nil {
		s.relayFail(w, http.StatusBadRequest, err)
		return
	}
	r.URL.Path = path
	proxy := s.relayProxy(target, destination)
	defer proxy.Transport.(*http.Transport).CloseIdleConnections()
	proxy.ServeHTTP(w, r)
}

// Each request owns its transport. No idle pool or proxy cache outlives it.
func (s *Server) relayProxy(lease protocol.RelayTarget, destination *node.RelayDestination) *httputil.ReverseProxy {
	target := &url.URL{Scheme: lease.Scheme, Host: destination.Address}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			// SetURL made the outbound Host the target's; the lease says
			// which one the target is to see.
			if lease.RewriteHost {
				pr.Out.Host = target.Host
			} else {
				pr.Out.Host = lease.PublicHost
			}
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("Cookie")
			var cookies []string
			for _, line := range pr.In.Header.Values("Cookie") {
				for _, cookie := range strings.Split(line, ";") {
					if strings.TrimSpace(strings.SplitN(cookie, "=", 2)[0]) != relayCookie {
						cookies = append(cookies, strings.TrimSpace(cookie))
					}
				}
			}
			if len(cookies) > 0 {
				pr.Out.Header.Set("Cookie", strings.Join(cookies, "; "))
			}
			// ReverseProxy takes the forwarding headers off the outbound
			// request before Rewrite runs, expecting the proxy to set its own.
			// The hub already did, with what only it could see; they go back
			// on as they came.
			for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port"} {
				if values := pr.In.Header.Values(name); len(values) > 0 {
					pr.Out.Header[name] = values
				}
			}
		},
		Transport: &http.Transport{
			DialContext:         destination.DialContext,
			DisableKeepAlives:   true,
			TLSHandshakeTimeout: relayTLSHandshakeTimeout,
			// Not verified, and named: the socket is this machine's own,
			// confirmed the topic's by the dial above, with no network between
			// here and it. The trust an operator relies on is on the leg from
			// their browser to the hub, which is the one with a certificate a
			// browser can check. A self-signed dev server is the ordinary case
			// here, not the exception.
			//nolint:gosec // G402: see above.
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del(protocol.RelayRefusalHeader)
			unscopeCookies(resp.Header)

			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// A port that stopped being the topic's between two requests is
			// the one refusal worth its own status; everything else is the
			// target not answering, which is what a gateway says.
			status := http.StatusBadGateway
			if errors.Is(err, node.ErrNotFound) {
				status = http.StatusNotFound
			}
			if errors.Is(err, node.ErrSandboxNotReady) {
				status = http.StatusServiceUnavailable
			}
			s.relayFail(w, status, fmt.Errorf("relaying to port %d: %w", lease.Port, err))
		},
	}
	return proxy
}

func (s *Server) relayFail(w http.ResponseWriter, status int, err error) {
	relayhttp.SetRefusal(w, err.Error())
	s.fail(w, status, err)
}

const (
	relayCookie              = "__Host-distributed_relay"
	relayTLSHandshakeTimeout = 3 * time.Second
)

// unscopeCookies takes the Domain off every Set-Cookie in a response. A
// target that scopes its cookie to `localhost` has scoped it to a host the
// browser is not on; without a Domain the cookie is host-only on the lease's
// origin, which is where the browser is.
func unscopeCookies(h http.Header) {
	set := h.Values("Set-Cookie")
	if len(set) == 0 {
		return
	}
	h.Del("Set-Cookie")
	for _, raw := range set {
		// The target cannot overwrite the hub's relay credential.
		if strings.TrimSpace(strings.SplitN(raw, "=", 2)[0]) == relayCookie {
			continue
		}
		h.Add("Set-Cookie", withoutDomain(raw))
	}
}

// withoutDomain drops the Domain attribute from one Set-Cookie line, leaving
// every other attribute exactly as the target wrote it.
func withoutDomain(raw string) string {
	parts := strings.Split(raw, ";")
	kept := parts[:1]
	for _, attribute := range parts[1:] {
		if strings.EqualFold(strings.TrimSpace(strings.SplitN(attribute, "=", 2)[0]), "Domain") {
			continue
		}
		kept = append(kept, attribute)
	}

	return strings.Join(kept, ";")
}
