package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Operator terminals belong to a topic and run in its sandbox (ADR 0057). The
// hub holds no record of them: the node is the only authority on which shells
// are open, so every route here asks it.

// terminalTopic resolves the route's topic and its connected node, answering
// the browser itself when either is missing.
func (a *API) terminalTopic(w http.ResponseWriter, r *http.Request) (string, nodes.Connected, bool) {
	topic, found, err := a.Store.FindTopic(r.Context(), r.PathValue("topicId"))
	switch {
	case err != nil:
		a.fail(w, r, "could not read that topic", err)
		return "", nodes.Connected{}, false
	case !found:
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})
		return "", nodes.Connected{}, false
	}
	node, connected := a.Nodes.Get(topic.NodeID)
	if !connected {
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "that topic's node is not connected to this hub"})
		return "", nodes.Connected{}, false
	}
	return topic.ID, node, true
}

// openTerminal starts a login shell in the topic's ready sandbox, with the
// hub's shell list and the topic's relay environment.
func (a *API) openTerminal(w http.ResponseWriter, r *http.Request) {
	topicID, node, ok := a.terminalTopic(w, r)
	if !ok {
		return
	}
	shells, err := a.Store.ShellList(r.Context())
	if err != nil {
		a.fail(w, r, "could not read terminal settings", err)
		return
	}
	guestEnv, err := a.Store.GuestRelayEnv(r.Context(), topicID)
	if err != nil {
		a.fail(w, r, "could not read the topic's relay environment", err)
		return
	}
	var result protocol.TerminalCreationResult
	if err := a.sendJSON(r.Context(), node, http.MethodPost,
		"/topics/"+url.PathEscape(topicID)+"/terminals", protocol.TerminalOpenCommand{
			TopicID: topicID, Shells: shells, GuestEnv: guestEnv,
		}, &result); err != nil {
		a.refuseTerminal(w, fmt.Errorf("open terminal in topic %s: %w", topicID, err))
		return
	}
	auth.WriteJSON(w, http.StatusCreated, result)
}

// listTerminals answers the topic's open terminals, oldest first.
func (a *API) listTerminals(w http.ResponseWriter, r *http.Request) {
	topicID, node, ok := a.terminalTopic(w, r)
	if !ok {
		return
	}
	terminals, err := a.topicTerminals(r, node, topicID)
	if err != nil {
		a.refuseTerminal(w, fmt.Errorf("list terminals in topic %s: %w", topicID, err))
		return
	}
	auth.WriteJSON(w, http.StatusOK, terminals)
}

// closeTerminal ends one of the topic's terminals. The node's answer passes
// through unchanged: 204, or the 409 or 500 TerminalTrouble naming the
// processes, which the app shows before asking again with force=true.
func (a *API) closeTerminal(w http.ResponseWriter, r *http.Request) {
	topicID, node, ok := a.terminalTopic(w, r)
	if !ok {
		return
	}
	terminalID := r.PathValue("terminalId")
	// Caller validation: the node closes by terminal id alone, so the hub
	// refuses an id that is not one of this topic's terminals.
	terminals, err := a.topicTerminals(r, node, topicID)
	if err != nil {
		a.refuseTerminal(w, fmt.Errorf("list terminals in topic %s: %w", topicID, err))
		return
	}
	if !slices.ContainsFunc(terminals, func(one protocol.Terminal) bool { return one.ID == terminalID }) {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such terminal in this topic"})
		return
	}
	target := node.BaseURL + "/terminals/" + url.PathEscape(terminalID)
	if r.URL.Query().Get("force") == "true" {
		target += "?force=true"
	}
	request, err := http.NewRequestWithContext(r.Context(), http.MethodDelete, target, nil)
	if err != nil {
		a.fail(w, r, "could not close the terminal", err)
		return
	}
	request.Header.Set("Authorization", "Bearer "+node.Token)
	answer, err := nodes.HTTPClient(a.Client).Do(request)
	if err != nil {
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: fmt.Errorf("close terminal %s: %w", terminalID, err).Error()})
		return
	}
	defer func() { _ = answer.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(answer.Body, upstreamMaxBytes))
	if err != nil {
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: fmt.Errorf("read the node's answer: %w", err).Error()})
		return
	}
	if answer.StatusCode == http.StatusNoContent {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(answer.StatusCode)
	_, _ = w.Write(body)
}

func (a *API) topicTerminals(r *http.Request, node nodes.Connected, topicID string) ([]protocol.Terminal, error) {
	terminals := []protocol.Terminal{}
	err := a.sendJSON(r.Context(), node, http.MethodGet, "/topics/"+url.PathEscape(topicID)+"/terminals", nil, &terminals)
	return terminals, err
}

// refuseTerminal reports a node's refusal with its own words: a sandbox that
// is not ready is a 400 from the node and stays one here.
func (a *API) refuseTerminal(w http.ResponseWriter, err error) {
	var refused nodeResponseError
	if errors.As(err, &refused) && refused.status < http.StatusInternalServerError {
		auth.WriteJSON(w, refused.status, auth.Problem{Error: err.Error()})
		return
	}
	auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: err.Error()})
}
