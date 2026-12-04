package relay

import (
	"context"
	"encoding/json"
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
	cookieName    = "__Host-distributed_relay"
	hubCookieName = "__Host-distributed_session"
	// bootstrapPath is where a browser spends its ticket on a lease origin.
	bootstrapPath = "__distributed/bootstrap"
)

// Router runs before the hub's CORS, authentication, headers and path mux. A
// target path is application data, not a hub path to clean or redirect.
func (m *Leases) Router(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m.Config.Host == "" {
			next.ServeHTTP(w, r)
			return
		}
		base := strings.Split(m.Config.Host, ":")[0]
		host := strings.ToLower(strings.Split(r.Host, ":")[0])
		id, matched := strings.CutSuffix(host, "."+base)
		if !matched {
			next.ServeHTTP(w, r)
			return
		}
		// Relay namespace paths are never hub API requests. Declared two-label
		// routing is added with lease opening; deeper or malformed names stay 404.
		if strings.Contains(id, ".") || !dnsName(id) {
			relayhttp.SetRefusal(w, "404 page not found")
			http.NotFound(w, r)
			return
		}
		// Do not authenticate an alternative port or authority as the lease origin.
		incoming := Config{Host: r.Host, Scheme: m.Config.Scheme}.authority()
		if !strings.EqualFold(incoming, id+"."+m.Config.authority()) {
			relayhttp.SetRefusal(w, "relay authentication required")
			http.Error(w, "relay authentication required", http.StatusUnauthorized)
			return
		}
		m.serve(w, r, id)
	})
}

func (m *Leases) serve(w http.ResponseWriter, r *http.Request, id string) {
	m.mu.Lock()
	l := m.leases[id]
	if l == nil || !l.ready || !live(l, m.now()) {
		m.mu.Unlock()
		relayhttp.SetRefusal(w, "relay authentication required")
		http.Error(w, "relay authentication required", http.StatusUnauthorized)
		return
	}
	node, connected := m.Nodes.Get(l.node.Record.ID)
	if !connected || node.InstanceID != l.node.InstanceID {
		m.mu.Unlock()
		relayhttp.SetRefusal(w, "relay authentication required")
		http.Error(w, "relay authentication required", http.StatusUnauthorized)
		return
	}
	if r.URL.Path == "/"+bootstrapPath {
		m.bootstrap(w, r, l.id, l.created.Add(maxLifetime))
		m.mu.Unlock()
		return
	}
	if !m.granted(l.id, r) {
		m.mu.Unlock()
		relayhttp.SetRefusal(w, "relay authentication required")
		http.Error(w, "relay authentication required", http.StatusUnauthorized)
		return
	}
	// SameSite cookies also accompany sibling-origin requests. Unsafe methods
	// and upgrades require this exact origin, not merely the same site.
	unsafe := r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
	if unsafe || strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		origins := r.Header.Values("Origin")
		allowed := len(origins) == 1 && origins[0] == m.Config.origin(id)
		if len(origins) == 0 {
			// Nonbrowser clients can omit browser-only headers. A browser that
			// omits Origin must prove same-origin with Fetch Metadata; sibling,
			// cross-site and originless unsafe navigations are not accepted.
			browser := false
			for name := range r.Header {
				if strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
					browser = true
				}
			}
			sites := r.Header.Values("Sec-Fetch-Site")
			allowed = !browser || (len(sites) == 1 && sites[0] == "same-origin")
		}
		if !allowed {
			m.mu.Unlock()
			relayhttp.SetRefusal(w, "relay request origin refused")
			http.Error(w, "relay request origin refused", http.StatusForbidden)
			return
		}
	}
	l.used = m.now()
	m.mu.Unlock()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancelOnEnd(ctx, l.done, cancel)()
	r = r.WithContext(ctx)
	target, err := url.Parse(node.BaseURL + "/relay")
	if err != nil {
		relayhttp.SetRefusal(w, "invalid relay node address")
		http.Error(w, "invalid relay node address", http.StatusBadGateway)
		return
	}
	transport := &http.Transport{
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: controlTimeout,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := (&net.Dialer{Timeout: controlTimeout}).DialContext(ctx, network, address)
			if err != nil {
				return nil, fmt.Errorf("dial relay node: %w", err)
			}
			return &activityConn{Conn: conn, manager: m, lease: l}, nil
		},
	}
	defer transport.CloseIdleConnections()
	proxy := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			pr.Out.Header.Del("Proxy-Authorization")
			pr.Out.Header.Del("X-Real-Ip")
			for name := range pr.Out.Header {
				if strings.HasPrefix(strings.ToLower(name), "x-forwarded-") {
					pr.Out.Header.Del(name)
				}
			}
			// Authorization is the node control credential on this hop. The node
			// strips it before dialing the app; app bearer authentication is not
			// part of this contract. Hub and relay cookies never cross this hop.
			pr.Out.Header.Set("Authorization", "Bearer "+node.Token)
			encoded, _ := json.Marshal(protocol.RelayTarget{
				TopicID: l.topic, Port: l.request.Port,
				Scheme: l.scheme, PublicHost: id + "." + m.Config.authority(), RewriteHost: l.request.RewriteHost,
			})
			pr.Out.Header.Set(protocol.RelayTargetHeader, string(encoded))
			pr.Out.Header.Del("Cookie")
			for _, line := range pr.In.Header.Values("Cookie") {
				for _, raw := range strings.Split(line, ";") {
					name := strings.TrimSpace(strings.SplitN(raw, "=", 2)[0])
					if name != cookieName && name != hubCookieName {
						pr.Out.Header.Add("Cookie", strings.TrimSpace(raw))
					}
				}
			}
			public, _ := url.Parse(m.Config.origin(id))
			port := public.Port()
			if port == "" {
				port = "443"
				if m.Config.Scheme == "http" {
					port = "80"
				}
			}
			pr.Out.Header.Set("X-Forwarded-Host", public.Host)
			pr.Out.Header.Set("X-Forwarded-Proto", public.Scheme)
			pr.Out.Header.Set("X-Forwarded-Port", port)
			// Only the transport peer is trusted. Behind a TLS front this is the
			// front's address, never a caller-supplied forwarding chain.
			ip, _, err := net.SplitHostPort(pr.In.RemoteAddr)
			forwarded := "host=" + strconv.Quote(public.Host) + ";proto=" + public.Scheme
			if err == nil {
				pr.Out.Header.Set("X-Forwarded-For", ip)
				if strings.Contains(ip, ":") {
					ip = "[" + ip + "]"
				}
				forwarded = "for=" + strconv.Quote(ip) + ";" + forwarded
			}
			pr.Out.Header.Set("Forwarded", forwarded)
		},
		ModifyResponse: func(response *http.Response) error {
			// Enforce reserved cookies here too, rather than trusting a target
			// (or an error response from a node) to respect the hub's boundary.
			set := response.Header.Values("Set-Cookie")
			response.Header.Del("Set-Cookie")
			for _, raw := range set {
				parts := strings.Split(raw, ";")
				name := strings.TrimSpace(strings.SplitN(parts[0], "=", 2)[0])
				if name == cookieName || name == hubCookieName {
					continue
				}
				kept := parts[:1]
				for _, attr := range parts[1:] {
					if !strings.EqualFold(strings.TrimSpace(strings.SplitN(attr, "=", 2)[0]), "Domain") {
						kept = append(kept, attr)
					}
				}
				response.Header.Add("Set-Cookie", strings.Join(kept, ";"))
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			relayhttp.SetRefusal(w, "relay upstream unavailable")
			http.Error(w, "relay upstream unavailable", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
}

// granted is whether this request carries exactly one browser secret this
// origin handed out. Called with mu held, by both kinds of origin.
func (m *Leases) granted(label string, r *http.Request) bool {
	cookies := r.CookiesNamed(cookieName)
	if len(cookies) != 1 {
		return false
	}
	g := m.grants[label]
	if g == nil {
		return false
	}
	_, valid := g.cookies[cookies[0].Value]

	return valid
}

// bootstrap runs under mu, so a ticket can be spent only once and never after
// deletion. The cookie is a different secret, scoped to this single origin.
//
// expires is when the cookie stops being worth sending: the lease's absolute
// deadline.
func (m *Leases) bootstrap(w http.ResponseWriter, r *http.Request, label string, expires time.Time) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		relayhttp.SetRefusal(w, "bootstrap requires GET")
		http.Error(w, "bootstrap requires GET", http.StatusMethodNotAllowed)
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["t"]) != 1 || len(q["to"]) != 1 || !safePath(q.Get("to")) {
		relayhttp.SetRefusal(w, "bootstrap needs a safe relative path")
		http.Error(w, "bootstrap needs a safe relative path", http.StatusBadRequest)
		return
	}
	t, ok := m.tickets[q.Get("t")]
	if !ok || t.origin != label || !m.now().Before(t.expires) {
		relayhttp.SetRefusal(w, "relay authentication required")
		http.Error(w, "relay authentication required", http.StatusUnauthorized)
		return
	}
	delete(m.tickets, q.Get("t"))
	g := m.grants[label]
	if g == nil {
		g = &grant{cookies: map[string]struct{}{}}
		if m.grants == nil {
			m.grants = map[string]*grant{}
		}
		m.grants[label] = g
	}
	key := ""
	if m.granted(label, r) {
		key = r.CookiesNamed(cookieName)[0].Value
	}
	if key == "" {
		// Keep every existing browser authorized; a new browser at capacity
		// receives an explicit refusal instead of evicting somebody else's grant.
		if len(g.cookies) >= maxBrowserGrants {
			relayhttp.SetRefusal(w, "relay origin has too many browser grants; reuse an authorized browser or open it again")
			http.Error(w, "relay origin has too many browser grants; reuse an authorized browser or open it again", http.StatusTooManyRequests)
			return
		}
		key = secret(32)
		g.cookies[key] = struct{}{}
	}
	if l := m.leases[label]; l != nil {
		l.used = m.now()
	}
	cookie := &http.Cookie{
		Name: cookieName, Value: key, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Expires: expires, MaxAge: int(time.Until(expires).Seconds()),
	}
	http.SetCookie(w, cookie)
	w.Header().Set("Location", q.Get("to"))
	w.WriteHeader(http.StatusSeeOther)
}

func safePath(path string) bool {
	parsed, err := url.Parse(path)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return false
	}
	decoded, err := url.PathUnescape(path)
	if err != nil || strings.HasPrefix(decoded, "//") || strings.Contains(decoded, "\\") {
		return false
	}
	for _, c := range decoded {
		if c < ' ' || c == 127 {
			return false
		}
	}
	return true
}

type activityConn struct {
	net.Conn
	manager *Leases
	lease   *lease
}

func (c *activityConn) touch(n int) {
	if n == 0 {
		return
	}
	c.manager.mu.Lock()
	// Data arriving after an idle deadline must not revive an expired stream
	// while its expiry callback is waiting to acquire this lock.
	if now := c.manager.now(); live(c.lease, now) {
		c.lease.used = now
	}
	c.manager.mu.Unlock()
}

func (c *activityConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.touch(n)
	if err != nil {
		return n, fmt.Errorf("read relay connection: %w", err)
	}
	return n, nil
}

func (c *activityConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.touch(n)
	if err != nil {
		return n, fmt.Errorf("write relay connection: %w", err)
	}
	return n, nil
}
