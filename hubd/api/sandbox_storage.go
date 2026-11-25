package api

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

func (a *API) sandboxStorageTopic(w http.ResponseWriter, r *http.Request) (store.Topic, bool) {
	topic, found, err := a.Store.FindTopic(r.Context(), r.PathValue("topicId"))
	if err != nil {
		a.fail(w, r, "could not read topic", err)
		return topic, false
	}
	if !found {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})
		return topic, false
	}
	return topic, true
}

func (a *API) storageError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrStaleRevision), errors.Is(err, lifecycle.ErrActiveOperation), errors.Is(err, lifecycle.ErrIllegalTransition), errors.Is(err, lifecycle.ErrStaleReport):
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: err.Error()})
	case errors.Is(err, store.ErrSandboxStorage):
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, store.ErrNoLifecycle):
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no managed sandbox storage record"})
	default:
		a.fail(w, r, "could not update sandbox storage", err)
	}
}

func (a *API) topicSandboxStorage(w http.ResponseWriter, r *http.Request) {
	topic, ok := a.sandboxStorageTopic(w, r)
	if !ok {
		return
	}
	var value protocol.TopicSandboxStorage
	var err error
	if r.Method == http.MethodPatch {
		var patch store.SandboxStoragePatch
		if !read(w, r, &patch) {
			return
		}
		value, err = a.Store.SetTopicSandboxStorage(r.Context(), topic.ID, patch)
	} else {
		value, err = a.Store.TopicSandboxStorage(r.Context(), topic.ID)
	}
	if err != nil {
		a.storageError(w, r, err)
		return
	}
	_, connected := a.Nodes.Get(topic.NodeID)
	state, found, err := a.Store.Lifecycle(r.Context(), topic.ID)
	if err != nil {
		a.storageError(w, r, err)
		return
	}
	value.Stale = value.Stale || !connected || !found || state.State != lifecycle.StateReady
	auth.WriteJSON(w, http.StatusOK, value)
}

type sandboxStorageDefaultsRequest struct {
	Enabled    *bool                             `json:"enabled"`
	Capacities protocol.SandboxStorageCapacities `json:"capacities"`
}

func (a *API) sandboxStorageDefaults(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPatch {
		var request sandboxStorageDefaultsRequest
		if !read(w, r, &request) {
			return
		}
		if request.Enabled == nil {
			auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "enabled must be a boolean"})
			return
		}
		settings := protocol.SandboxDockerSettings{Enabled: *request.Enabled, Capacities: request.Capacities}
		if err := a.Store.SetSandboxStorageDefaults(r.Context(), settings); err != nil {
			a.storageError(w, r, err)
			return
		}
	}
	settings, err := a.Store.SandboxStorageDefaults(r.Context())
	if err != nil {
		a.storageError(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, settings)
}

type nodeSandboxStorageRequest struct {
	HostReserveBytes *int64 `json:"hostReserveBytes"`
}

func (a *API) nodeSandboxStorage(w http.ResponseWriter, r *http.Request) {
	nodeID := r.PathValue("nodeId")
	if r.Method == http.MethodPatch {
		var request nodeSandboxStorageRequest
		if !read(w, r, &request) {
			return
		}
		if request.HostReserveBytes == nil {
			auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "hostReserveBytes is required"})
			return
		}
		settings := protocol.NodeSandboxStorage{HostReserveBytes: *request.HostReserveBytes}
		if err := a.Store.SetNodeSandboxStorage(r.Context(), nodeID, settings); err != nil {
			a.storageError(w, r, err)
			return
		}
	}
	settings, err := a.Store.NodeSandboxStorage(r.Context(), nodeID)
	if err != nil {
		a.storageError(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, settings)
}

type sandboxStorageActionRequest struct {
	ExpectedRevision       uint64 `json:"expectedRevision"`
	ConfirmVolumeLoss      bool   `json:"confirmVolumeLoss"`
	ConfirmInterruption    bool   `json:"confirmInterruption"`
	ConfirmUncleanShutdown bool   `json:"confirmUncleanShutdown"`
}

func (a *API) sandboxStorageAction(w http.ResponseWriter, r *http.Request) {
	topic, ok := a.sandboxStorageTopic(w, r)
	if !ok {
		return
	}
	var req sandboxStorageActionRequest
	if !read(w, r, &req) {
		return
	}
	kind := lifecycle.Kind(r.PathValue("storageAction"))
	switch kind {
	case lifecycle.KindDeleteDockerData:
		// Caller must explicitly consent to both retained volume loss and interruption.
		if !req.ConfirmVolumeLoss || !req.ConfirmInterruption {
			auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "confirm volume loss and interruption of agents and terminals"})
			return
		}
	case lifecycle.KindForceStop:
		// Caller must consent separately to an unclean shutdown, never inferred from purge.
		if !req.ConfirmUncleanShutdown {
			auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "confirm unclean shutdown"})
			return
		}
	case lifecycle.KindSuspend:
	default:
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such storage action"})
		return
	}
	snap, err := a.Store.IntendLifecycle(r.Context(), topic.ID, kind, store.NewID("opn"), req.ExpectedRevision)
	if err != nil {
		a.storageError(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusAccepted, lifecycleWire(snap))
	a.KickDrain(r.Context())
}

func (a *API) recordSandboxStorage(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := reportingNode(w, r)
	if !ok {
		return
	}
	instance, _ := nodes.ReportingInstance(r.Context())
	var report protocol.SandboxStorageReport
	if !read(w, r, &report) {
		return
	}
	topic, found, err := a.Store.FindTopic(r.Context(), report.TopicID)
	if err != nil {
		a.storageError(w, r, err)
		return
	}
	if !found || topic.NodeID != nodeID {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic on this node"})
		return
	}
	if err := a.Store.ApplySandboxStorageReport(r.Context(), nodeID, instance, report); err != nil {
		if !errors.Is(err, lifecycle.ErrStaleReport) {
			a.storageError(w, r, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
