package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// operationOutput streams one operation's preparation and build diagnostics
// to the hub as server-sent events — the retained tail, then live lines —
// for the hub to relay onward without keeping. The store owns the line
// discipline, the resume-by-id rule and the 404/410 answers; this is the
// door. A node keeping no output file has nothing to stream: 404.
func (s *Server) operationOutput(w http.ResponseWriter, r *http.Request) {
	store := s.Node.OperationOutput()
	if store == nil {
		s.fail(w, http.StatusNotFound, errors.New("this node keeps no operation output"))
		return
	}
	store.Serve(w, r, s.Node.OperationOutputKey(r.PathValue("topicId")), r.PathValue("operationId"))
}

// acceptLifecycle takes one hub-issued lifecycle command into durable custody.
//
// Accepted and running custody are persisted before the 202 goes out — that
// ordering is the whole contract: the hub delivers at least once, and what
// makes the repeats safe is that a command the node already answered for is
// found on disk, not remembered in a process that may have restarted since.
// Redelivery of the held operation is idempotent; a different command
// supersedes one that is still merely accepted and is refused only while one
// is running, because node execution is serialized per topic.
//
// Initial preparation starts asynchronously after custody is durable. The 202
// therefore means accepted, not ready; ordered progress reports carry the
// operation to its terminal state.
// The sandbox command body limit includes the pinned configuration and recipe.
func (s *Server) acceptLifecycle(w http.ResponseWriter, r *http.Request) {
	var command protocol.LifecycleCommand
	if !s.decodeWithin(w, r, &command, protocol.MaxSandboxCommandBytes) {
		return
	}

	switch command.Kind {
	case protocol.OperationPrepare, protocol.OperationRestart, protocol.OperationRecreate,
		protocol.OperationSuspend, protocol.OperationActivate, protocol.OperationDeleteDockerData, protocol.OperationForceStop, protocol.OperationRearmRelay:
	default:
		s.fail(w, http.StatusBadRequest, errors.New("unknown lifecycle operation kind"))

		return
	}
	if command.TopicID == "" || command.OperationID == "" {
		s.fail(w, http.StatusBadRequest, errors.New("a lifecycle command names its topic and operation"))

		return
	}

	err := s.Node.AcceptLifecycleCommand(command) //nolint:contextcheck // accepted lifecycle work must outlive this request
	if errors.Is(err, node.ErrStopping) {
		// Any answer is a refusal the hub fails the operation over. A request
		// dropped without one is a delivery the hub retries after reconnect.
		panic(http.ErrAbortHandler)
	}
	if errors.Is(err, node.ErrCommandHeld) {
		s.fail(w, http.StatusConflict, err)

		return
	}
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err)

		return
	}

	s.respond(w, http.StatusAccepted, protocol.LifecycleCommandAccepted{
		TopicID:     command.TopicID,
		OperationID: command.OperationID,
	})
}

// sandboxStorage reads current host allocation and, only for an already running VM,
// guest usage. Generation and operator authorization are required independently of UI.
func (s *Server) sandboxStorage(w http.ResponseWriter, r *http.Request) {
	generation, err := strconv.ParseUint(r.URL.Query().Get("generation"), 10, 64)
	if err != nil {
		s.fail(w, http.StatusBadRequest, errors.New("storage observation requires an environment generation"))
		return
	}
	observation, err := s.Node.ObserveSandboxStorage(r.Context(), r.PathValue("topicId"), generation)
	if err != nil {
		s.fail(w, http.StatusConflict, err)
		return
	}
	s.respond(w, http.StatusOK, observation)
}

// lifecycleInventory answers the hub's reconnect reconciliation query: what
// this machine can prove about each topic the hub named. Read-only — nothing
// is created, ensured or deleted on this path. Each query uses the sandbox
// command body limit, including all topic stamps.
func (s *Server) lifecycleInventory(w http.ResponseWriter, r *http.Request) {
	var query protocol.LifecycleQuery
	if !s.decodeWithin(w, r, &query, protocol.MaxSandboxCommandBytes) {
		return
	}

	s.respond(w, http.StatusOK, s.Node.LifecycleInventory(r.Context(), query))
}
