package httpapi

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/relayhttp"
)

// maxRequestBytes bounds ordinary REST request bodies. Sandbox stamps have
// their own route-scoped limits.
const maxRequestBytes = 64 * 1024

// Server exposes a node's topics over HTTP.
//
// Nothing it serves has a CORS story or a cookie story: the only credential
// anywhere in it is a bearer token.
//
// Handler is served on loopback and reached from outside through the hub's
// reverse tunnel, so the only holder of the node's own token is the hub.
// GuestHandler is the guest API, for the listener a sandbox guest reaches —
// which is deliberately not loopback, and is the reason the two are separate.
type Server struct {
	Node  *node.Node
	Token string

	// Projects maps a repository to a directory on this machine. Nil is a node
	// that has no idea where projects go, which fails every sandbox probe at
	// its checkout stage the same way: not here.
	Projects *projects.Checkout

	// StartedAt is when this daemon came up. It is reported rather than derived
	// so that a node restarting in a loop is visible as one.
	StartedAt time.Time

	// SandboxLogRoot is the node's directory of per-sandbox runtime logs.
	// Empty when this node cannot run sandboxes.
	SandboxLogRoot string

	// SandboxDiagnosticsRoot is the node's directory of per-sandbox
	// instrumentation samples. Empty when this node cannot sample sandboxes.
	SandboxDiagnosticsRoot string

	Logger *slog.Logger
}

// Handler returns the hub's API, presented with the node's token: everything
// about the machine and everything about the work on it. One holder, one
// secret, generated at every start and reported over the enrollment socket.
func (s *Server) Handler() http.Handler {
	hub := http.NewServeMux()
	hub.HandleFunc("GET /health", s.health)
	hub.HandleFunc("GET /inventory", s.inventory)
	hub.HandleFunc("GET /topics/{topicId}/sandbox-file", s.topicSandboxFile)
	hub.HandleFunc("POST /topic-lifecycle", s.acceptLifecycle)
	hub.HandleFunc("POST /golden-check", s.goldenCheck)
	hub.HandleFunc("DELETE /checkout-reads/{operationId}", s.endCheckoutRead)
	hub.HandleFunc("POST /topic-cleanup", s.cleanupTopic)
	hub.HandleFunc("GET /topics/{topicId}/operations/{operationId}/output", s.operationOutput)
	hub.HandleFunc("GET /topics/{topicId}/stats", s.topicStats)
	hub.HandleFunc("GET /topics/{topicId}/sandbox-storage", s.sandboxStorage)
	hub.HandleFunc("POST /topic-lifecycle-inventory", s.lifecycleInventory)
	hub.HandleFunc("POST /sandbox-probes", s.sandboxProbe)
	// A repository GitHub moved: this node's checkout follows it (ProjectMove).
	hub.HandleFunc("POST /project-moves", s.moveProject)
	// Terminals are here and nowhere else. Opening a login shell is the
	// operator's to do, and putting it on the guest mux would hand every
	// guest a way to get one with no permission prompt in front of it.
	hub.HandleFunc("POST /topics/{topicId}/terminals", s.openTerminal)
	hub.HandleFunc("GET /topics/{topicId}/terminals", s.topicTerminals)
	hub.HandleFunc("GET /terminals", s.terminals)
	hub.HandleFunc("GET /terminals/{terminalId}/attach", s.attachTerminal)
	hub.HandleFunc("DELETE /terminals/{terminalId}", s.closeTerminal)
	// The topic's guest sshd, for the same reason: shell access is the
	// operator's, reached through hubd's bearer-only routes (ADR 0060).
	hub.HandleFunc("POST /topics/{topicId}/sshd", s.ensureGuestSSHD)
	hub.HandleFunc("GET /topics/{topicId}/sshd/stream", s.guestSSHDStream)
	// The file browser, and like the terminals it is the operator's and not a
	// guest's: a guest already has its own filesystem, and these routes exist
	// for the one client that does not.
	hub.HandleFunc("GET /files", s.listFiles)
	hub.HandleFunc("GET /files/content", s.readFile)
	hub.HandleFunc("GET /files/media-content", s.mediaFileContent)
	hub.HandleFunc("GET /files/head", s.headFile)
	hub.HandleFunc("GET /files/details", s.fileDetails)
	hub.HandleFunc("PUT /files", s.writeFile)
	hub.HandleFunc("POST /files/clipboard-image", s.writeClipboardImage)
	hub.HandleFunc("DELETE /files", s.deleteFile)
	hub.HandleFunc("POST /files/move", s.moveFile)
	hub.HandleFunc("POST /files/create", s.createEntry)
	// The hub probes a target once, then supplies it on every proxied request.
	// The browser never reaches this daemon directly.
	hub.HandleFunc("POST /relay-probe", s.probeRelay)

	authenticated := s.asHub(hub)

	// Relay target paths are opaque. ServeMux cleans dot segments and repeated
	// slashes before dispatch, so intercept this prefix before the mux.
	relay := s.asHub(http.HandlerFunc(s.relay))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.EscapedPath(), "/relay/") {
			relay.ServeHTTP(w, r)
			return
		}
		authenticated.ServeHTTP(w, r)
	})
}

// asHub rejects anything without the node credential.
//
// The token is compared in constant time. It is a fixed secret checked on every
// request, which is exactly the shape that leaks through timing if compared the
// obvious way.
func (s *Server) asHub(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presented, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(presented), []byte(s.Token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="distributed"`)
			if strings.HasPrefix(r.URL.EscapedPath(), "/relay/") {
				relayhttp.SetRefusal(w, "a valid bearer token is required")
			}
			s.fail(w, http.StatusUnauthorized, errors.New("a valid bearer token is required"))
			return
		}

		next.ServeHTTP(w, r)
	})
}

// openTerminal starts a login shell in a topic's ready sandbox.
//
// The body supplies the ordered shell candidates and the hub's guest
// environment; it cannot name a directory, which comes from the topic's
// preparation.
func (s *Server) openTerminal(w http.ResponseWriter, r *http.Request) {
	var command protocol.TerminalOpenCommand
	if !s.decode(w, r, &command) {
		return
	}
	if command.TopicID != r.PathValue("topicId") {
		s.fail(w, http.StatusBadRequest, fmt.Errorf("%w: command topic id does not match route", node.ErrInvalid))
		return
	}

	// Not the request's context: the shell outlives the request that opened it.
	// A browser that navigated away mid-POST is not a reason to kill a terminal.
	//nolint:contextcheck // see above
	result, err := s.Node.OpenTerminal(command)
	if err != nil {
		s.failFrom(w, err)
		return
	}

	s.respond(w, http.StatusCreated, result)
}

// topicTerminals lists the terminals open in a topic, oldest first.
func (s *Server) topicTerminals(w http.ResponseWriter, r *http.Request) {
	s.respond(w, http.StatusOK, s.Node.TopicTerminals(r.PathValue("topicId")))
}

// terminals lists every open terminal on this node, oldest first, each naming
// its topic. The hub's overview reads it once per node.
func (s *Server) terminals(w http.ResponseWriter, _ *http.Request) {
	s.respond(w, http.StatusOK, s.Node.Terminals())
}

// attachTerminal is the attach socket, pointed at a shell.
//
// There is no resume here. A shell that has exited has left nothing to reopen —
// its scrollback and environment went with it — so this reports that it is gone
// and the operator opens another.
func (s *Server) attachTerminal(w http.ResponseWriter, r *http.Request) {
	live, err := s.Node.LiveTerminal(r.PathValue("terminalId"))
	if err != nil {
		s.failFrom(w, err)
		return
	}

	(&AttachHandler{Process: live, Logger: s.Logger}).ServeHTTP(w, r)
}

// closeTerminal ends a shell and forgets it. This is what closing the tab does.
//
// A shell with nothing under it closes on the first ask, which is the common
// case and the reason the guard means something when it does appear: anything
// else answers 409 with what is running, having signalled nothing, and
// `?force=true` is the operator saying they have read that list.
//
// Asking and closing are one route rather than two, deliberately. A separate
// "what is in here" route would leave a window between the answer and the close
// in which the tree changes, and would be a guard a caller could forget to ask.
func (s *Server) closeTerminal(w http.ResponseWriter, r *http.Request) {
	// Not the request's context, for the reason in daemon/pty/proctree.go:
	// ending a process tree half-way is worse than not starting — and a shell
	// is the process here most likely to have a build running under it.
	//nolint:contextcheck // see above
	err := s.Node.CloseTerminal(r.PathValue("terminalId"), r.URL.Query().Get("force") == "true")
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	var trouble *node.TerminalTrouble
	if !errors.As(err, &trouble) {
		s.failFrom(w, err)
		return
	}

	// 409 for the guard: the caller asked for something this daemon will not do
	// in the state the machine is in, which is the shape every other conflict
	// here has. 500 for the two that tried and failed — a close that ran and
	// left work behind is this node's problem, not the request's.
	status := http.StatusInternalServerError
	if trouble.Kind == protocol.TerminalBusy {
		status = http.StatusConflict
	} else {
		s.log().Error("closing a terminal failed", "kind", trouble.Kind, "err", err)
	}

	// Never null on the wire: an empty list is "nothing survived", and null
	// would leave what that means to whoever decoded it.
	found := trouble.Processes
	if found == nil {
		found = []protocol.TerminalProcess{}
	}

	s.respond(w, status, protocol.TerminalTrouble{
		Error:     trouble.Error(),
		Kind:      trouble.Kind,
		Processes: found,
	})
}

// decode reads a JSON body, reporting a malformed one to the client. It returns
// false when the caller should stop.
func (s *Server) decode(w http.ResponseWriter, r *http.Request, into any) bool {
	return s.decodeWithin(w, r, into, maxRequestBytes)
}

// decodeWithin is decode with the route's own bound, for routes whose
// ordinary payload outgrows the common one.
func (s *Server) decodeWithin(w http.ResponseWriter, r *http.Request, into any, limit int64) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(into); err != nil {
		s.fail(w, http.StatusBadRequest, fmt.Errorf("malformed request body: %w", err))
		return false
	}
	if limit == protocol.MaxSandboxCommandBytes {
		// Caller validation: the whole stamped command must fit, including
		// trailing whitespace, and a second JSON value is not a command.
		var trailing json.RawMessage
		if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
			if err == nil {
				err = errors.New("sandbox command has trailing content")
			}
			s.fail(w, http.StatusBadRequest, fmt.Errorf("malformed request body: %w", err))
			return false
		}
	}

	return true
}

func (s *Server) respond(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(body); err != nil {
		// The status line is already on the wire, so there is no way to tell
		// the client. All that is left is to say so locally.
		s.log().Debug("response encoding failed", "err", err)
	}
}

// failFrom maps an error from the packages behind this API to a status.
// Anything unrecognised is this node's fault, not the caller's.
func (s *Server) failFrom(w http.ResponseWriter, err error) {
	var tooLong *http.MaxBytesError
	var stale *files.StaleFile

	switch {
	// files.ErrNotFound and not fs.ErrNotExist, deliberately: an ENOENT can
	// come out of anything on this node — a fork/exec of a binary that is
	// gone, an import into a mistyped directory — and those are their routes'
	// faults to explain, not a stale path of the caller's. The files package
	// tags the one kind that is.
	case errors.Is(err, node.ErrNotFound), errors.Is(err, files.ErrNotFound):
		s.fail(w, http.StatusNotFound, err)
	case errors.Is(err, node.ErrInvalid), errors.Is(err, projects.ErrInvalid),
		errors.Is(err, files.ErrEscapes), errors.Is(err, files.ErrNotAbsolute),
		errors.Is(err, files.ErrNotADir), errors.Is(err, files.ErrNotAFile),
		// The image an operator chose cannot answer what the request needs.
		// A 400 rather than a 500: nothing here is broken but the image, and
		// the message names it.
		errors.Is(err, files.ErrImage):
		s.fail(w, http.StatusBadRequest, err)
	case errors.Is(err, projects.ErrUnsupported):
		s.fail(w, http.StatusConflict, err)
	case errors.Is(err, node.ErrSandboxNotReady),
		errors.Is(err, files.ErrExists), errors.Is(err, files.ErrNotEmpty):
		s.fail(w, http.StatusConflict, err)
	// Gone rather than conflict, because the two refusals a sandboxed topic
	// can get are not the same kind of no: a VM that is not running is a
	// state that changes, and one whose layer cannot answer the verb never
	// will until the topic is recreated. A client retries the first and stops
	// on the second — the operation-output stream already tells a replaced
	// operation apart the same way.
	case errors.Is(err, node.ErrSandboxPredatesStats):
		s.fail(w, http.StatusGone, err)
	case errors.As(err, &stale):
		// The one route with a precondition: a save that named the version it
		// meant to replace, and named one that is no longer there. The body
		// carries the token the file holds now as its own field — empty when
		// nothing is there — so the hub offers to reload what is there
		// without reading a token out of a sentence.
		s.respond(w, http.StatusPreconditionFailed, protocol.StaleFile{
			Error: err.Error(),
			ETag:  quotedToken(stale.Current),
		})
	case errors.Is(err, files.ErrTooLarge), errors.As(err, &tooLong):
		s.fail(w, http.StatusRequestEntityTooLarge, err)
	default:
		s.log().Error("request failed", "err", err)
		s.fail(w, http.StatusInternalServerError, err)
	}
}

func (s *Server) fail(w http.ResponseWriter, status int, err error) {
	s.respond(w, status, protocol.ErrorResponse{Error: err.Error()})
}

func (s *Server) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}
