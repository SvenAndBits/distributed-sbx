package api

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
)

// Passing a request through to a node and its answer back.
//
// The node's credential is added here and only here: it is the one thing the
// browser must never hold, and the hub is the only holder of it.

// The headers that cross the proxy, in each direction. A list of what may pass
// rather than a list of what may not, because the two directions of this
// particular hop are a trust boundary and the cost of forgetting an entry
// differs enormously between the two designs.
//
// Going out, the operator's own Authorization header is the one that must not
// be there. A node is a machine running an agent that writes and executes code;
// it is the least trusted thing in the system, and a node handed the hub's
// session token can drive the hub — and so every other node — as the operator.
// The node authenticates by the bearer token the hub adds below and needs
// only the explicitly listed content and range headers from the browser.
//
// Coming back, only content metadata and range validators cross. A node cannot
// set hub cookies, CORS policy or content disposition through this list. Saves
// still pass their precondition as `PUT /files?…&etag=`, not If-Match.
var (
	forwardToNode    = []string{"Accept", "Content-Type", "Content-Length", "Range", "If-Range"}
	forwardToBrowser = []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"}
)

func (a *API) proxy(w http.ResponseWriter, r *http.Request) {
	// The node dispatches relay before ServeMux cleans paths. Defend both that
	// original decoded prefix and the cleaned route against traversal in or out.
	for _, route := range []string{r.PathValue("path"), path.Clean("/" + r.PathValue("path"))} {
		parts := strings.Split(strings.TrimLeft(route, "/"), "/")
		prefix := parts[0]
		// Caller validation: relay leases are orchestrated through the hub's routes.
		if prefix == "relay" || prefix == "relay-probe" {
			auth.WriteJSON(w, http.StatusNotFound,
				auth.Problem{Error: "relay leases are orchestrated through the hub"})
			return
		}
		// Terminals open, list and close through the hub's topic routes, which
		// supply the shell list and relay environment and check the topic.
		if prefix == "terminals" || (prefix == "topics" && len(parts) > 2 && parts[2] == "terminals") {
			auth.WriteJSON(w, http.StatusNotFound,
				auth.Problem{Error: "terminals are opened and closed through the hub's topic routes"})
			return
		}
		// The guest sshd starts and streams through the hub's topic routes,
		// which require the operator bearer, refuse browsers and check the key.
		if prefix == "topics" && len(parts) > 2 && parts[2] == "sshd" {
			auth.WriteJSON(w, http.StatusNotFound,
				auth.Problem{Error: "the guest sshd is reached through the hub's topic routes"})
			return
		}
	}

	node, connected := a.Nodes.Get(r.PathValue("id"))
	if !connected {
		// Unreachable and unknown are the same answer on purpose: to a browser
		// asking for a node it cannot have, they are the same situation.
		auth.WriteJSON(w, http.StatusBadGateway,
			auth.Problem{Error: "that node is not connected to this hub"})

		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// PathValue was already decoded by ServeMux. Re-escape it as a URL path,
	// rather than interpreting caller percent escapes a second time at the node.
	target, err := url.Parse(node.BaseURL)
	if err != nil {
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: "invalid node address"})
		return
	}
	target.Path = "/" + r.PathValue("path")
	target.RawQuery = r.URL.RawQuery

	forwarded, err := http.NewRequestWithContext(ctx, r.Method, target.String(), r.Body)
	if err != nil {
		auth.WriteJSON(w, http.StatusBadGateway,
			auth.Problem{Error: "could not forward the request to the node"})

		return
	}

	for _, name := range forwardToNode {
		if value := r.Header.Get(name); value != "" {
			forwarded.Header.Set(name, value)
		}
	}
	forwarded.Header.Set("Authorization", "Bearer "+node.Token)
	// Go infers a chunked body from an unknown length; the node is happier with
	// the length the browser already told the hub.
	forwarded.ContentLength = r.ContentLength

	deadline := a.NodeResponseHeaderTimeout
	// An unset startup option retains the default header wait, without limiting
	// how long a caller may spend reading the streamed body.
	if deadline == 0 {
		deadline = upstreamTimeout
	}
	timer := time.AfterFunc(deadline, cancel)
	answer, err := nodes.HTTPClient(a.Client).Do(forwarded)
	timer.Stop()
	if err != nil {
		auth.WriteJSON(w, http.StatusBadGateway,
			auth.Problem{Error: "could not reach that node: " + err.Error()})

		return
	}
	defer func() { _ = answer.Body.Close() }()

	for _, name := range forwardToBrowser {
		if value := answer.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	// Agent-written files must not execute on the hub origin. Inline file
	// previews use media links, whose content type is chosen by hubd.
	if route := path.Clean("/" + r.PathValue("path")); route == "/files/content" || route == "/files/head" || route == "/files/media-content" {
		w.Header().Set("Content-Disposition", "attachment")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	}
	w.WriteHeader(answer.StatusCode)

	if _, err := io.Copy(w, answer.Body); err != nil {
		// The status is already on the wire, so there is nothing to say to the
		// browser. The connection ends where the copy did.
		a.log().Warn("proxy: the answer was cut short", "node", node.Record.ID, "error", err)
	}
}
