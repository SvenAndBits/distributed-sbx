package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/coder/websocket"
)

const relayTopic = "tpc_relay"

type (
	// originInfo names the origins as URLs. Silent accepts connections and
	// never answers; Closed was a guest listener and is closed.
	originInfo    struct{ HTTP, HTTPS, Silent, Closed string }
	originRequest struct {
		Host, URI, Method, Body string
		Header                  http.Header
	}
)

// relaySandbox is readySandbox whose guest relay reaches this machine's
// loopback: the VM boundary is the only scripted part. Node resolution, the
// HTTP proxy and every TCP connection are real.
type relaySandbox struct {
	readySandbox
	guest *loopbackGuestRelay
}

func (r relaySandbox) GuestRelay(topic string, _ uint64) (vm.RelayTarget, bool) {
	if topic != relayTopic {
		return nil, false
	}
	return r.guest, true
}

// loopbackGuestRelay is a guest whose listening ports are listening. Confirm
// refuses any other port, as the guest's socket table does; DialContext
// connects to the confirmed loopback address.
type loopbackGuestRelay struct{ listening map[int]bool }

func (g *loopbackGuestRelay) Confirm(_ context.Context, port int) (string, error) {
	if !g.listening[port] {
		return "", fmt.Errorf("guest port %d is not listening", port)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil
}

func (g *loopbackGuestRelay) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, address)
}

func (g *loopbackGuestRelay) Close() error { return nil }

// relayFixture is a prepared sandbox topic whose guest listens on an HTTP, an
// HTTPS, a silent and a closed origin. It returns the node API, its hub
// listener, its guest listener, the origins and the topic's Vault bearer.
func relayFixture(t *testing.T) (*httpapi.Server, *httptest.Server, *httptest.Server, originInfo, string) {
	t.Helper()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ws":
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer func() { _ = c.CloseNow() }()
			for {
				kind, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				if err := c.Write(r.Context(), kind, data); err != nil {
					return
				}
			}
		case "/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			if _, err := io.WriteString(w, "ready\n"); err != nil {
				return
			}
			if err := http.NewResponseController(w).Flush(); err != nil {
				return
			}
			<-r.Context().Done()
		default:
			w.Header().Set(protocol.RelayRefusalHeader, "forged application refusal")
			w.Header().Add("Set-Cookie", "app=ok; Domain=localhost; Path=/; HttpOnly; SameSite=Lax")
			w.Header().Add("Set-Cookie", "__Host-distributed_relay=stolen; Path=/; Secure")
			w.Header().Add("Set-Cookie", "other=yes; dOmAiN = example.com; Secure")
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if err := json.NewEncoder(w).Encode(originRequest{Host: r.Host, URI: r.RequestURI, Method: r.Method, Body: string(body), Header: r.Header}); err != nil {
				t.Error(err)
			}
		}
	})
	httpOrigin := httptest.NewServer(handler)
	httpsOrigin := httptest.NewTLSServer(handler)
	// Cleanup runs last-registered first: the node's relayed connections close
	// before the origins wait for their handlers.
	t.Cleanup(func() {
		for _, origin := range []*httptest.Server{httpOrigin, httpsOrigin} {
			origin.CloseClientConnections()
			origin.Close()
		}
	})
	silent, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	closed, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddress := closed.Addr().String()
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	origins := originInfo{HTTP: httpOrigin.URL, HTTPS: httpsOrigin.URL, Silent: "http://" + silent.Addr().String(), Closed: "http://" + closedAddress}

	guestRelay := &loopbackGuestRelay{listening: map[int]bool{}}
	for _, origin := range []string{origins.HTTP, origins.HTTPS, origins.Silent, origins.Closed} {
		guestRelay.listening[originPort(t, origin)] = true
	}
	api, guest, bearer := sandboxTopicOn(t, relayTopic, relaySandbox{
		readySandbox: readySandbox{Files: &recordingFiles{}, Topics: []string{relayTopic}, Shell: hostShell{}},
		guest:        guestRelay,
	})
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	return api, srv, guest, origins, bearer
}

func targetHeader(t *testing.T, target protocol.RelayTarget) string {
	t.Helper()
	encoded, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func originPort(t *testing.T, origin string) int {
	t.Helper()
	u, err := url.Parse(origin)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func relayRequest(t *testing.T, origin, scheme string) protocol.RelayTarget {
	t.Helper()
	return protocol.RelayTarget{TopicID: relayTopic, Port: originPort(t, origin), Scheme: scheme, PublicHost: "lease.proxy.example"}
}

func relayDo(t *testing.T, srv *httptest.Server, method, path string, target protocol.RelayTarget) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+"/relay"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set(protocol.RelayTargetHeader, targetHeader(t, target))
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestRelayHTTPAndHTTPS(t *testing.T) {
	_, srv, _, origin, _ := relayFixture(t)
	for _, tc := range []struct {
		origin, scheme, want string
		rewrite              bool
	}{
		{origin.HTTP, "http", "http", false},
		{origin.HTTPS, "https", "https", false},
		{origin.HTTP, "", "http", false},
		{origin.HTTPS, "", "https", true},
	} {
		target := relayRequest(t, tc.origin, tc.scheme)
		target.RewriteHost = tc.rewrite
		var result protocol.RelayProbeResult
		decodeBody(t, do(t, srv, "POST", "/relay-probe", target), 200, &result)
		if result.Scheme != tc.want {
			t.Fatalf("scheme = %q", result.Scheme)
		}
		target.Scheme = result.Scheme
		const path = "/a%2Fb/%25?q=%2F&x=1&x=2"
		req, err := http.NewRequestWithContext(t.Context(), "PATCH", srv.URL+"/relay"+path, strings.NewReader("payload"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = http.Header{"Authorization": {"Bearer " + testToken}, "Cookie": {"app=yes; __Host-distributed_relay=secret; other=ok"}, "Forwarded": {"for=192.0.2.1;proto=https"}, "X-Forwarded-For": {"192.0.2.1"}, "X-Forwarded-Host": {"lease.proxy.example"}, "X-Forwarded-Proto": {"https"}, "X-Forwarded-Port": {"443"}}
		req.Header.Set(protocol.RelayTargetHeader, targetHeader(t, target))
		req.Header.Add("Cookie", `__Host-distributed_relay="unterminated; __Host-distributed_relay=bad\value; preserved=yes`)
		req.Header.Add("Cookie", "__Host-distributed_relay; __Host-distributed_relay = duplicate")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Header.Get(protocol.RelayRefusalHeader) != "" {
			t.Fatal("application forged a refusal")
		}
		cookies := resp.Header.Values("Set-Cookie")
		if len(cookies) != 2 || cookies[0] != "app=ok; Path=/; HttpOnly; SameSite=Lax" || cookies[1] != "other=yes; Secure" {
			t.Fatalf("cookies = %v", cookies)
		}
		var got originRequest
		decodeBody(t, resp, 200, &got)
		wantHost := target.PublicHost
		if tc.rewrite {
			wantHost = strings.TrimPrefix(tc.origin, tc.want+"://")
		}
		if got.Host != wantHost || got.URI != path || got.Method != "PATCH" || got.Body != "payload" {
			t.Fatalf("request = %+v", got)
		}
		if got.Header.Get("Authorization") != "" || got.Header.Get(protocol.RelayTargetHeader) != "" || strings.Contains(strings.Join(got.Header.Values("Cookie"), ";"), "distributed_relay") {
			t.Fatalf("private headers leaked: %v", got.Header)
		}
		if cookies := got.Header.Values("Cookie"); len(cookies) != 1 || cookies[0] != "app=yes; other=ok; preserved=yes" {
			t.Fatalf("cookies = %v", cookies)
		}
		for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port"} {
			if got.Header.Get(name) != req.Header.Get(name) {
				t.Errorf("%s = %q", name, got.Header.Get(name))
			}
		}
	}
}

func TestRelayRefusalsAndAuth(t *testing.T) {
	api, srv, guest, origin, bearer := relayFixture(t)
	target := relayRequest(t, origin.HTTP, "http")
	// The topic's own guest bearer does not open the node's hub routes.
	for _, token := range []string{"", "wrong", bearer} {
		for _, route := range []struct{ method, path string }{{"POST", "/relay-probe"}, {"GET", "/relay/"}} {
			resp := doAs(t, srv, token, route.method, route.path, target)
			if route.path == "/relay/" && resp.Header.Get(protocol.RelayRefusalHeader) == "" {
				t.Fatal("missing auth refusal")
			}
			decodeBody(t, resp, 401, nil)
		}
	}
	// The guest listener serves no relay route, whichever bearer is sent.
	for _, token := range []string{bearer, testToken} {
		for _, path := range []string{"/relay-probe", "/relay/"} {
			decodeBody(t, doAs(t, guest, token, "POST", path, target), 404, nil)
		}
	}
	// Each header fails to decode into a target. JSON null would decode to a
	// zero target, which is target validation, not decoding.
	for _, header := range []string{"", "{", "[]"} {
		req := httptest.NewRequestWithContext(t.Context(), "GET", "/relay/", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set(protocol.RelayTargetHeader, header)
		w := httptest.NewRecorder()
		api.Handler().ServeHTTP(w, req)
		if w.Code != 400 || w.Header().Get(protocol.RelayRefusalHeader) == "" {
			t.Fatalf("header %q: %d %v", header, w.Code, w.Header())
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*protocol.RelayTarget)
		status int
	}{
		{"topic", func(r *protocol.RelayTarget) { r.TopicID = "" }, 400},
		{"zero", func(r *protocol.RelayTarget) { r.Port = 0 }, 400},
		{"high", func(r *protocol.RelayTarget) { r.Port = 65536 }, 400},
		{"scheme", func(r *protocol.RelayTarget) { r.Scheme = "ftp" }, 400},
		{"empty-scheme", func(r *protocol.RelayTarget) { r.Scheme = "" }, 400},
		{"host", func(r *protocol.RelayTarget) { r.PublicHost = "evil\r\nInjected: yes" }, 400},
		{"host-nul", func(r *protocol.RelayTarget) { r.PublicHost = "evil\x00host" }, 400},
		{"host-port", func(r *protocol.RelayTarget) { r.PublicHost = "example.com:65536" }, 400},
		{"host-ipv6", func(r *protocol.RelayTarget) { r.PublicHost = "::1" }, 400},
		// A topic without a prepared sandbox never falls back to this host.
		{"unprepared", func(r *protocol.RelayTarget) { r.TopicID = "tpc_other" }, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := target
			tc.mutate(&req)
			resp := relayDo(t, srv, "GET", "/", req)
			if resp.Header.Get(protocol.RelayRefusalHeader) == "" {
				t.Fatal("missing refusal")
			}
			decodeBody(t, resp, tc.status, nil)
		})
	}
	// A loopback listener the guest does not hold is not the topic's.
	foreign := httptest.NewServer(http.NotFoundHandler())
	defer foreign.Close()
	decodeBody(t, relayDo(t, srv, "GET", "/", relayRequest(t, foreign.URL, "http")), 404, nil)
	decodeBody(t, relayDo(t, srv, "GET", "/", relayRequest(t, origin.Closed, "http")), 404, nil)
	target.Scheme = "https"
	decodeBody(t, relayDo(t, srv, "GET", "/", target), 502, nil)
	decodeBody(t, do(t, srv, "POST", "/relay-probe", relayRequest(t, origin.Silent, "")), 500, nil)
}

func TestRelayPreservesOpaquePathsAndMethods(t *testing.T) {
	_, srv, _, origin, _ := relayFixture(t)
	target := relayRequest(t, origin.HTTP, "http")
	for _, path := range []string{"/", "//other.example/", "/a//b/../c", "/%2e%2e/%2f/%3f?q=a+b&x=%25", "/space%20here?x=1;x=2"} {
		for _, method := range []string{"GET", "POST", "PUT", "DELETE", "OPTIONS", "CUSTOM"} {
			var got originRequest
			decodeBody(t, relayDo(t, srv, method, path, target), 200, &got)
			if got.URI != path || got.Method != method {
				t.Fatalf("target saw %s %s", got.Method, got.URI)
			}
		}
	}
	decodeBody(t, relayDo(t, srv, "HEAD", "/", target), 200, nil)
}

func TestRelayRequestCancellationEndsStreamsAndWebSockets(t *testing.T) {
	api, _, _, origin, _ := relayFixture(t)
	cancellations := make(chan context.CancelFunc, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		cancellations <- cancel
		api.Handler().ServeHTTP(w, r.WithContext(ctx))
	}))
	defer srv.Close()
	target := relayRequest(t, origin.HTTP, "http")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ws, resp, err := websocket.Dial(ctx, strings.Replace(srv.URL, "http://", "ws://", 1)+"/relay/ws", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + testToken}, protocol.RelayTargetHeader: {targetHeader(t, target)}}})
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		t.Fatal(err)
	}
	defer func() { _ = ws.CloseNow() }()
	stopWS := <-cancellations
	if err := ws.Write(ctx, websocket.MessageText, []byte("echo")); err != nil {
		t.Fatal(err)
	}
	_, data, err := ws.Read(ctx)
	if err != nil || string(data) != "echo" {
		t.Fatalf("echo %q: %v", data, err)
	}
	streamCtx, stop := context.WithCancel(ctx)
	defer stop()
	req, err := http.NewRequestWithContext(streamCtx, "GET", srv.URL+"/relay/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set(protocol.RelayTargetHeader, targetHeader(t, target))
	stream, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Body.Close() }()
	stopStream := <-cancellations
	ready := make([]byte, len("ready\n"))
	if _, err := io.ReadFull(stream.Body, ready); err != nil || string(ready) != "ready\n" {
		t.Fatalf("stream %q: %v", ready, err)
	}
	stopStream()
	if _, err := io.ReadAll(stream.Body); err == nil {
		t.Fatal("stream survived cancellation")
	}
	stopWS()
	if _, _, err := ws.Read(ctx); err == nil {
		t.Fatal("WebSocket survived cancellation")
	}
	if ctx.Err() != nil {
		t.Fatal("test timed out")
	}
}
