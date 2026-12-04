package api

import (
	"net/http"
	"slices"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// A project's denied destinations: what the topics of one repository were
// blocked from reaching, summed over every one of them on every node.
//
// It is the same evidence a topic's network panel shows, read from the other
// end. A topic answers "what did this piece of work try to reach"; a project
// answers "what does this codebase need", which is the question an allow rule
// is really about — the rule outlives the topic that provoked it, and the next
// topic on the same repository will want it too.
//
// Silence is classified per checkout before the sum. Policy state, whether
// policy is available and whether changes are pending are facts about one VM
// against one node's overlay, and a sum over many topics on many nodes has no
// single answer to give. What survives the sum is what an operator can act on:
// the rule that would allow the destination, and, per node, whether that node
// already carries it.

// ProjectDenialsResponse is a project's denied destinations, freshest first.
type ProjectDenialsResponse struct {
	Destinations []ProjectDenialView `json:"destinations"`
}

// ProjectDenialView is one destination summed over the project's topics.
type ProjectDenialView struct {
	SilenceMatches []store.NetworkSilenceMatch `json:"silenceMatches,omitempty"`
	SilenceRule    string                      `json:"silenceRule,omitempty"`
	BatchAllow     string                      `json:"batchAllow,omitempty"`
	Direction      string                      `json:"direction"`
	Protocol       string                      `json:"protocol"`
	PeerKind       string                      `json:"peerKind"`
	Peer           string                      `json:"peer"`
	Port           string                      `json:"port"`
	Hostname       string                      `json:"hostname"`
	Packets        int                         `json:"packets"`
	Topics         int                         `json:"topics"`
	FirstSeen      time.Time                   `json:"firstSeen"`
	LastSeen       time.Time                   `json:"lastSeen"`
	// Allow is the host rule that would let this destination through, empty
	// when none can be written safely — and then Reason says why.
	Allow  string `json:"allow,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Known names the known-domain groups the destination belongs to.
	Known []string `json:"known,omitempty"`
	// Nodes is every node this destination was denied on, so an operator can
	// see how wide the rule has to go.
	Nodes []ProjectDenialNodeView `json:"nodes"`
}

// ProjectDenialNodeView is one node the destination was denied on: the freshest
// topic there that saw it, and whether that node's current overlay for this
// project already allows it.
type ProjectDenialNodeView struct {
	NodeID  string `json:"nodeId"`
	TopicID string `json:"topicId"`
	Allowed bool   `json:"allowed"`
	// Reachable is whether the node answered about its current overlay at all.
	// When it did not, Allowed is false because nothing is known, not because
	// the rule is known to be missing — and an operator deciding where to write
	// a rule has to be able to tell those apart.
	//
	// Allowed is also false on every node when the destination has no Allow at
	// all: there is no rule for an overlay to carry. Offer the action on the
	// strength of Allow, and read Allowed only once there is one.
	Reachable bool `json:"reachable"`
}

// projectDenials answers the denied destinations of one project, summed.
//
// Each involved node's current overlay is read once, not once per destination.
// A node that is away or refuses answers nothing rather than failing the
// request: the durable denial history is the hub's and stays readable, and that
// node's entries say so with `reachable: false` instead of claiming to know
// what its overlay holds.
func (a *API) projectDenials(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}

	silence, err := a.networkSilenceRules(r.Context(), repo)
	if err != nil {
		a.fail(w, r, "could not read silence rules", err)
		return
	}
	denials, err := a.Store.ProjectDenials(r.Context(), repo, silence)
	if err != nil {
		a.fail(w, r, "could not read the project's denials", err)

		return
	}

	policies := map[string][]string{}
	topics, err := a.Store.Topics(r.Context())
	if err != nil {
		a.fail(w, r, "could not read project topics", err)
		return
	}
	for _, topic := range topics {
		if topic.ProjectID != repo {
			continue
		}
		stamp, _, configErr := a.effectiveConfig(r.Context(), topic)
		if configErr != nil {
			continue
		}
		cfg, decodeErr := sandbox.Decode(stamp.YAML)
		if decodeErr != nil {
			a.fail(w, r, "could not read effective policy", decodeErr)
			return
		}
		policies[topic.ID] = cfg.Network.Allow
	}
	classifier, err := silence.Classifier()
	if err != nil {
		a.fail(w, r, "could not classify silence rules", err)
		return
	}

	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		a.fail(w, r, "could not read the service catalog", err)
		return
	}
	claudeDesktopHosts, err := catalog.ClaudeDesktopHosts()
	if err != nil {
		a.fail(w, r, "could not read the Claude Desktop hosts", err)
		return
	}

	destinations := make([]ProjectDenialView, 0, len(denials))
	for _, denial := range denials {
		rule, reason := denialAllowRule(denial.DenialDestination)
		allow, known := knownAllowRule(rule)
		// Each topic's Claude Desktop switch governs these hosts; a project
		// rule would open them on topics whose switch is off.
		if reason == "" && coversNetworkRule(claudeDesktopHosts, rule) {
			allow, reason = "", claudeDesktopReason
		}
		view := ProjectDenialView{
			SilenceMatches: denial.SilenceMatches, SilenceRule: suggestedSilenceRule(rule),
			Direction: denial.Direction, Protocol: denial.Protocol, PeerKind: denial.PeerKind,
			Peer: denial.Peer, Port: denial.Port, Hostname: denial.Hostname,
			Packets: denial.Packets, Topics: denial.Topics,
			FirstSeen: denial.FirstSeen, LastSeen: denial.LastSeen,
			Allow: allow, Reason: reason, Known: known,
			Nodes: make([]ProjectDenialNodeView, 0, len(denial.Nodes)),
		}
		for _, node := range denial.Nodes {
			rules, reachable := policies[node.TopicID]
			view.Nodes = append(view.Nodes, ProjectDenialNodeView{
				NodeID: node.NodeID, TopicID: node.TopicID,
				Allowed: coversNetworkRule(rules, rule), Reachable: reachable,
			})
		}
		if view.Allow != "" && len(view.SilenceMatches) == 0 && slices.ContainsFunc(view.Nodes, func(node ProjectDenialNodeView) bool { return node.Reachable && !node.Allowed }) {
			view.BatchAllow = safeBatchRule(rule, known, classifier)
		}
		destinations = append(destinations, view)
	}

	auth.WriteJSON(w, http.StatusOK, ProjectDenialsResponse{Destinations: destinations})
}
