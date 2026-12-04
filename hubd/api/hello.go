package api

import (
	"net"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
)

// Saying what this is, to whoever is already on this machine.
//
// It exists so that a single-machine install needs no browser. `distributed-node
// enroll` with no hub named probes loopback, and this is what answers: enough to
// say a hub is here, which version, and where a node should dial it. Everything
// after that is the operator's password, which they type at the terminal.
//
// `GET /api/hub` cannot do this job — it is behind the session gate, and the
// point is to be asked by something that has not logged in yet — and
// `/api/auth/state` identifies nothing: an empty `{"authenticated":false}` is
// the same answer any number of programs give.

// Hello is what this hub says to a caller on its own machine.
type Hello struct {
	// Product names what answered, because something has to. A node probing a
	// port needs to tell a hub from whatever else the operator has on that port.
	Product string `json:"product"`

	// Version is what this hub is, so an operator enrolling a node against it
	// can see the two halves they installed are the same age.
	Version string `json:"version"`

	// EnrollURL is where a node dials this hub, as its operator configured it.
	// Empty when they have not said — on the machine the hub is running on, a
	// loopback address the prober already has is the better answer anyway.
	EnrollURL string `json:"enrollUrl"`
}

// Product is what this daemon calls itself when asked.
const Product = "distributed-hubd"

// DefaultAddr is where the hub serves its API when nothing says otherwise: the
// loopback address its hello answers on.
const DefaultAddr = "127.0.0.1:29300"

// hello answers a caller on loopback and nobody else.
//
// Checked on RemoteAddr rather than assumed from the bind address, because the
// container image binds 0.0.0.0 by default: an unauthenticated version banner
// and an enrollment URL on every interface is the announcing half of a discovery
// mechanism this project deliberately does not build, and it would be on by
// accident.
//
// Not found, rather than forbidden. A caller who is not on this machine learns
// nothing at all, which is the same thing they learn from a port with nothing
// behind it.
func (a *API) hello(w http.ResponseWriter, r *http.Request) {
	if !loopback(r.RemoteAddr) {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such hub endpoint"})

		return
	}

	auth.WriteJSON(w, http.StatusOK, Hello{
		Product:   Product,
		Version:   a.Version,
		EnrollURL: enrollURL(a.PublicURL),
	})
}

// loopback is whether a request arrived over this machine's loopback interface.
//
// The connection's own address, never a header. `X-Forwarded-For` is written by
// whoever is talking to us unless something strips it, and a check that can be
// asserted by the caller is not a check.
//
// It follows that a reverse proxy on this same machine — which is how this
// project recommends running a hub — makes every request look local, so this
// banner is then reachable from wherever that proxy is. That is a deliberate
// acceptance rather than an oversight: what is behind this door is the product's
// name, its version, and an address printed on the hub's own Nodes screen for an
// operator to paste. The secret is the password, and this never sees one.
//
// Anything that needed a stronger boundary than that would need the bind address
// as well, and would take the endpoint away from the container install, which is
// the one that most needs it.
//
// An address that will not parse is not loopback.
func loopback(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return false
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}
