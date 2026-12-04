package api

import (
	"encoding/json"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	apprelay "github.com/SvenAndBits/distributed-sbx/v2/hubd/relay"
)

type openRelayLeaseRequest struct {
	Port        int             `json:"port"`
	Scheme      string          `json:"scheme,omitempty"`
	RewriteHost json.RawMessage `json:"rewriteHost,omitempty"`
}

// openRelayLease mints an ephemeral origin and a one-shot browser bootstrap
// ticket. The node alone authorizes the topic's listener and selects its scheme.
func (a *API) openRelayLease(w http.ResponseWriter, r *http.Request) {
	if a.Relay == nil {
		// An unset relay host is an explicitly disabled feature.
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "relay is off"})
		return
	}
	var asked openRelayLeaseRequest
	if !read(w, r, &asked) {
		return
	}
	var rewriteHost bool
	// Omitted caller policy inherits the persisted default; explicit false wins.
	switch string(asked.RewriteHost) {
	case "":
		var err error
		rewriteHost, err = a.Store.RelayRewriteHost(r.Context())
		if err != nil {
			a.fail(w, r, "could not read relay settings", err)
			return
		}
	case "true", "false":
		rewriteHost = string(asked.RewriteHost) == "true"
	default:
		// The caller supplied a value: null and non-booleans cannot inherit policy.
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "rewriteHost must be a boolean"})
		return
	}
	result, status, err := a.Relay.Open(r.Context(), r.PathValue("topicId"), apprelay.Request{
		Port: asked.Port, Scheme: asked.Scheme, RewriteHost: rewriteHost,
	})
	if err != nil {
		auth.WriteJSON(w, status, auth.Problem{Error: err.Error()})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, status, result)
}

// closeRelayLease ends pending creation, active streams and browser grants.
// Repeating a deletion is harmless, including after a hub restart.
func (a *API) closeRelayLease(w http.ResponseWriter, r *http.Request) {
	a.endRelayLeases(r.PathValue("id"), "", "")
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) endRelayLeases(id, topic, node string) {
	// No manager is installed when relay is off.
	if a.Relay != nil {
		a.Relay.End(id, topic, node)
	}
}
