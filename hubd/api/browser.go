package api

import (
	"errors"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type BrowserRequest = store.BrowserRequest

func (a *API) browserRequests(w http.ResponseWriter, r *http.Request) {
	requests, err := a.Store.BrowserRequests(r.Context())
	if err != nil {
		a.fail(w, r, "could not list browser requests", err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, requests)
}

func (a *API) handleBrowserRequest(w http.ResponseWriter, r *http.Request) {
	if err := a.Store.HandleBrowserRequest(r.Context(), r.PathValue("requestId")); err != nil {
		a.fail(w, r, "could not handle browser request", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// recordBrowserRequest durably accepts one browser request a node reports for
// one of its topics. The node names the topic from the guest's Vault bearer;
// a topic of another node, or one already deleted, is refused.
func (a *API) recordBrowserRequest(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := reportingNode(w, r)
	if !ok {
		return
	}
	var report protocol.BrowserReport
	if !read(w, r, &report) {
		return
	}
	// Caller validation: the node forwards guest input it has already checked.
	if report.TopicID == "" {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "a browser request names its topic"})
		return
	}
	if err := protocol.ValidateBrowserRequestID(report.Request.ID); err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
		return
	}
	if err := protocol.ValidateBrowserURL(report.Request.URL); err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
		return
	}
	instanceID, _ := nodes.ReportingInstance(r.Context())
	err := a.Store.RecordBrowserRequest(r.Context(), nodeID, instanceID, report.TopicID, report.Request)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, store.ErrBrowserRequestConflict):
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: err.Error()})
	case errors.Is(err, store.ErrBrowserRequestTopic):
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: err.Error()})
	default:
		a.fail(w, r, "could not record browser request", err)
	}
}
