package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/SvenAndBits/distributed-sbx/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/hubd/sandboxhealth"
	"github.com/SvenAndBits/distributed-sbx/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

// One list of everything, across every node.
//
// The per-node pages answer "what is on this machine". This answers it for the
// whole fleet: the hub lists every topic it owns, asks every connected node
// which terminals it has open, files each terminal under its topic, and puts
// the answers in one order.
//
// It is built here rather than in the browser so that a slow or dead node costs
// one page one round trip instead of the browser N of them, and so the ordering
// is decided in one place that can be tested.

// nodeTimeout is how long a node has to answer before it is treated as one that
// did not.
const nodeTimeout = 5 * time.Second

// drainTimeout bounds one pass over the deletion backlog. Generous, because a
// pass is a request per errand, each with nodeTimeout for an inventory or
// endTimeout for a cleanup attempt,
// and bounded, because nothing should still be draining when the next poll
// arrives.
const drainTimeout = time.Minute

// TopicView is a topic with its node and its terminals, as the front page
// needs it.
type TopicView struct {
	ProjectID int64                   `json:"projectId"`
	Health    *protocol.SandboxHealth `json:"health,omitempty"`
	NodeID    string                  `json:"nodeId"`
	NodeName  string                  `json:"nodeName"`
	Topic     protocol.Topic          `json:"topic"`
	// Terminals are the operator's shells open in this topic's sandbox, oldest
	// first. Live from the node and never stored; empty for an away node.
	Terminals []protocol.Terminal `json:"terminals"`
	// Archived is put away by the operator: still here, not in the way.
	Archived bool `json:"archived"`
	// Stopped is stopped by the operator until they start it: drawn in a lane
	// of its own below the active list, quiet, and never moved back by
	// anything but the operator.
	Stopped bool `json:"stopped"`
	// Denials is how many destinations this topic's sandbox has been denied —
	// SBX-14's badge. Read from the hub's durable store, so it survives an
	// away node; zero (and off the wire) for a topic with none. Never
	// auto-cleared: it drops only when the topic does.
	Denials int `json:"denials,omitempty"`
	// Notices is how many open notices the topic carries — the mark on the
	// list. Zero, and off the wire, for a topic with none.
	Notices int `json:"notices,omitempty"`
	// NodeAway is set when this hub is not connected to the machine the work is
	// on. The topic is still the operator's to rename, put away or delete —
	// what is missing is the terminals, which only the machine can say.
	NodeAway bool `json:"nodeAway,omitempty"`
	// Lifecycle is a project-backed topic's durable environment as a fleet row
	// needs it: where it sits and what is being done to it. Read from the hub's
	// own record, so it survives an away node and two clients agree on it, and
	// absent for a topic with no record at all — one from before durable
	// lifecycle. Absence is not a state.
	//
	// The detail route serves the richer facts — the profile, the resolved
	// digest, the failure evidence — for the one topic a dashboard has open.
	// The page does not carry them for every row it draws.
	Lifecycle *LifecycleSummary `json:"lifecycle,omitempty"`
}

// LifecycleSummary is one topic's durable lifecycle, cut to what orders and
// labels a fleet row.
type LifecycleSummary struct {
	State      protocol.LifecycleState `json:"state"`
	Generation uint64                  `json:"generation"`
	// Revision is how a client orders two answers about this topic, and the
	// fence a lifecycle action sends back. Wall clocks do not win.
	Revision  uint64            `json:"revision"`
	Operation *OperationSummary `json:"operation,omitempty"`
}

// OperationSummary is the retained current-or-latest operation, cut the same
// way: what is being done, how far it got, and the step it is on.
type OperationSummary struct {
	ID     string                   `json:"id"`
	Kind   protocol.OperationKind   `json:"kind"`
	Status protocol.OperationStatus `json:"status"`
	Phase  string                   `json:"phase,omitempty"`
}

// recorded is the fleet row's share of a topic's lifecycle, or nothing at all
// when the topic has no record. Absence is not a state: a topic from before
// durable lifecycle has none, and inventing one here would put a state on a
// row nothing has ever reconciled.
func recorded(records map[string]lifecycle.Record, topicID string) *LifecycleSummary {
	record, held := records[topicID]
	if !held {
		return nil
	}

	summary := &LifecycleSummary{
		State:      protocol.LifecycleState(record.State),
		Generation: record.Generation,
		Revision:   record.Revision,
	}
	if record.Op != nil {
		summary.Operation = &OperationSummary{
			ID:     record.Op.ID,
			Kind:   protocol.OperationKind(record.Op.Kind),
			Status: protocol.OperationStatus(record.Op.Status),
			Phase:  record.Op.Phase,
		}
	}

	return summary
}

// UnreachableNode is a node the hub could not get an answer out of just now.
type UnreachableNode struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// EndingWork is a machine that has not yet been told to end work the operator
// deleted, grouped per machine because that is what they can do something
// about.
type EndingWork struct {
	NodeID   string `json:"nodeId"`
	NodeName string `json:"nodeName"`
	// Topics is how many deletions are waiting on this machine.
	Topics int `json:"topics"`
	// GaveUp is set when the hub has stopped asking. The topics are still
	// deleted; what is no longer promised is that the work stopped.
	GaveUp bool `json:"gaveUp"`
	// Trouble is the last thing the machine said, if it said anything. Empty
	// for a machine that has simply not been connected since.
	Trouble string `json:"trouble,omitempty"`
	// triedAt is when Trouble was said, so that the freshest one wins. Not on
	// the wire: what the operator needs is the message.
	triedAt string
}

// Overview is the whole front page.
type Overview struct {
	BrowserRequests []BrowserRequest `json:"browserRequests"`
	Topics          []TopicView      `json:"topics"`
	// Unreachable is never null on the wire: the browser renders a list, and a
	// list is what it gets.
	Unreachable []UnreachableNode `json:"unreachable"`
	// Ending is work an operator deleted that a machine has not been told about
	// yet. Also never null.
	//
	// It is on the page because the deletion does not wait for the machine: the
	// row goes at once, and without this the operator would have no way of
	// knowing that a sandbox is still running somewhere on their behalf — or
	// that the hub has stopped trying to stop it.
	Ending []EndingWork `json:"ending"`
	// NodeNotices is how many open node-level notices each node carries, by
	// node id — the light on the Nodes tab. Never null on the wire.
	NodeNotices map[string]int `json:"nodeNotices"`
	// Configuration is the hub-wide startup mismatch, independent of node scope.
	Configuration *store.ConfigurationStatus `json:"configuration,omitempty"`
}

// overview reads the Hub-owned topics, then marks which nodes can currently
// execute or attach to them.
//
// A topic stays on the list when its node is away, because the list is the
// Hub's durable operator view and the topic is the Hub's. Its terminals do
// not: a terminal is a live process the machine owns. What survives being
// unreachable is what the hub itself decided — the topic, its denial count, its
// lifecycle.
func (a *API) overview(ctx context.Context, now time.Time) (Overview, error) {
	shells, unreachable := a.liveTerminals(ctx)
	enrolled, err := a.Store.ListNodes(ctx)
	if err != nil {
		return Overview{}, fmt.Errorf("read the nodes: %w", err)
	}
	elsewhere := map[string]string{}
	for _, node := range enrolled {
		elsewhere[node.ID] = node.ShownName()
	}
	connected := map[string]bool{}
	for nodeID := range shells {
		connected[nodeID] = true
	}

	known, err := a.Store.Topics(ctx)
	if err != nil {
		// Answering with an empty list would tell the operator they have no
		// work, which is a worse thing to say than nothing.
		return Overview{}, fmt.Errorf("read the topics: %w", err)
	}
	// A view the operator never touched has no row, and its zero value is what
	// the topic gets: not archived.
	//
	// A table that cannot be read is an error rather than an empty map, for the
	// same reason the topics above are: every archived topic would come back,
	// which is a confident wrong answer about what the operator decided.
	silence, err := a.networkSilenceRules(ctx, 0)
	if err != nil {
		return Overview{}, err
	}
	denied, err := a.Store.DeniedTopics(ctx, silence)
	if err != nil {
		// The badge is a promise that a denial an operator did not watch is
		// still pointed at; an unreadable table is an error, not a quiet zero.
		return Overview{}, fmt.Errorf("read the topics' denials: %w", err)
	}

	// One query for the page, like the denials: a notice nobody watched land
	// is the whole reason it is kept.
	noticed, nodeNoticed, err := a.Store.NoticeCounts(ctx)
	if err != nil {
		return Overview{}, fmt.Errorf("read the notices: %w", err)
	}

	// One read of every durable lifecycle for the whole page. A fleet row says
	// where a topic's environment sits without asking the machine it is on,
	// which is what lets an away row keep saying it.
	records, err := a.Store.LifecycleRecords(ctx)
	if err != nil {
		return Overview{}, fmt.Errorf("read the topics' lifecycles: %w", err)
	}

	views, err := a.Store.TopicViews(ctx)
	if err != nil {
		return Overview{}, fmt.Errorf("read what was decided about the topics: %w", err)
	}
	seen := map[string]store.TopicView{}
	for _, view := range views {
		seen[view.NodeID+":"+view.TopicID] = view
	}

	topics := []TopicView{}
	for _, topic := range known {
		// A topic without a name gets the one it would have been made with:
		// its directory's.
		if topic.NameSource == store.NameDefault && topic.Name == "" {
			named := defaultName(topic.Repo, topic.Dir)
			if _, err := a.Store.RenameTopic(ctx, topic.ID, named, store.NameDefault); err != nil {
				a.log().Warn("could not name a topic after its directory",
					"topic", topic.ID, "error", err)
			} else {
				topic.Name = named
			}
		}

		if !connected[topic.NodeID] {
			away, enrolled := elsewhere[topic.NodeID]
			if !enrolled {
				continue
			}
			// No terminals while the node is away: a terminal is a live process
			// the machine owns. The durable facts that survive being
			// unreachable — the topic, its denial count, its lifecycle — stay.
			view := seen[topic.NodeID+":"+topic.ID]
			topics = append(topics, TopicView{
				ProjectID: topic.ProjectID,
				NodeID:    topic.NodeID, NodeName: away, NodeAway: true,
				Topic: protocol.Topic{
					ID: topic.ID, Name: named(topic), Repo: topic.Repo, Dir: topic.Dir,
					CreatedAt: whenever(topic, now),
				},
				Terminals: []protocol.Terminal{},
				Archived:  view.Archived,
				Stopped:   view.Stopped,
				Denials:   denied[topic.ID],
				Notices:   noticed[topic.ID],
				Lifecycle: recorded(records, topic.ID),
			})

			continue
		}

		view := seen[topic.NodeID+":"+topic.ID]
		filed := TopicView{
			ProjectID: topic.ProjectID,
			NodeID:    topic.NodeID,
			NodeName:  elsewhere[topic.NodeID],
			Topic: protocol.Topic{
				ID: topic.ID, Name: topic.Name, Repo: topic.Repo, Dir: topic.Dir,
				CreatedAt: whenever(topic, now),
			},
			Terminals: terminalsIn(shells[topic.NodeID], topic.ID),
			Archived:  view.Archived,
			Stopped:   view.Stopped,
			Denials:   denied[topic.ID],
			Notices:   noticed[topic.ID],
			Lifecycle: recorded(records, topic.ID),
		}

		topics = append(topics, filed)
	}

	sortTopics(topics)
	healthFacts, err := a.Store.SandboxHealthFacts(ctx, records)
	if err != nil {
		return Overview{}, fmt.Errorf("read sandbox health: %w", err)
	}
	google, err := a.Store.GoogleStatus(ctx)
	if err != nil {
		return Overview{}, fmt.Errorf("read sandbox Google health: %w", err)
	}
	for i := range topics {
		if facts, found := healthFacts[topics[i].Topic.ID]; found {
			away := topics[i].NodeAway || slices.ContainsFunc(unreachable, func(n UnreachableNode) bool { return n.ID == topics[i].NodeID })
			health := sandboxhealth.Summarize(facts, away, google.Configured && google.Connected && !google.ReconnectRequired && google.SecretsAvailable)
			topics[i].Health = &health
		}
	}

	ending, err := a.stillEnding(ctx, elsewhere)
	if err != nil {
		return Overview{}, err
	}

	browserRequests, err := a.Store.BrowserRequests(ctx)
	if err != nil {
		return Overview{}, fmt.Errorf("read browser requests: %w", err)
	}
	configuration, err := a.Store.Configuration(ctx)
	if err != nil {
		return Overview{}, fmt.Errorf("read hub configuration: %w", err)
	}
	return Overview{Topics: topics, Unreachable: unreachable, Ending: ending, NodeNotices: nodeNoticed, BrowserRequests: browserRequests, Configuration: configuration}, nil
}

// liveTerminals asks every connected node for its open terminals. A node that
// answers with an error is unreachable for this poll: its topics show no
// terminals, rather than an empty list the hub cannot vouch for.
func (a *API) liveTerminals(ctx context.Context) (map[string][]protocol.Terminal, []UnreachableNode) {
	fleet := a.Nodes.List()
	type answer struct {
		node      nodes.Connected
		terminals []protocol.Terminal
		reason    string
	}
	answers := make(chan answer, len(fleet))
	for _, node := range fleet {
		go func() {
			request, cancel := context.WithTimeout(ctx, nodeTimeout)
			defer cancel()
			listed := answer{node: node}
			if err := a.ask(request, node, "/terminals", &listed.terminals); err != nil {
				listed.reason = "Could not list terminals: " + err.Error()
			}
			answers <- listed
		}()
	}

	shells := make(map[string][]protocol.Terminal, len(fleet))
	unreachable := []UnreachableNode{}
	for range fleet {
		answer := <-answers
		if answer.reason != "" {
			unreachable = append(unreachable, UnreachableNode{
				ID: answer.node.Record.ID, Name: answer.node.Record.ShownName(), Reason: answer.reason,
			})
			continue
		}
		shells[answer.node.Record.ID] = answer.terminals
	}
	sort.Slice(unreachable, func(i, j int) bool {
		if unreachable[i].Name != unreachable[j].Name {
			return unreachable[i].Name < unreachable[j].Name
		}
		return unreachable[i].ID < unreachable[j].ID
	})
	return shells, unreachable
}

// terminalsIn is one topic's share of a node's terminals, never nil.
func terminalsIn(terminals []protocol.Terminal, topicID string) []protocol.Terminal {
	found := []protocol.Terminal{}
	for _, terminal := range terminals {
		if terminal.TopicID == topicID {
			found = append(found, terminal)
		}
	}
	return found
}

// stillEnding is the deletions whose machines have not confirmed them, one
// entry per machine.
//
// A machine the hub has given up on is listed separately from one it is still
// asking, because they are different things to be told: one is "not yet", the
// other is "not ever, and it may still be running".
func (a *API) stillEnding(ctx context.Context, named map[string]string) ([]EndingWork, error) {
	unfinished, err := a.Store.UnfinishedForgets(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the deletion backlog: %w", err)
	}

	order := []string{}
	by := map[string]EndingWork{}
	for _, errand := range unfinished {
		key := errand.NodeID
		if errand.GaveUp {
			key += ":gaveup"
		}

		// Comma-ok, because a node may legitimately have no name — one started
		// with --name="" is a node with an empty name, not a node that does not
		// exist, and testing the string would have dropped every stuck deletion
		// on it without a word.
		name, enrolled := named[errand.NodeID]
		if !enrolled {
			// Its machine was forgotten. The errand cannot be run and cannot be
			// explained, so it is not put on the page.
			continue
		}

		at, seen := by[key]
		if !seen {
			order = append(order, key)
			at = EndingWork{NodeID: errand.NodeID, NodeName: name, GaveUp: errand.GaveUp}
		}
		at.Topics++
		// The freshest thing the machine said, not the oldest. The errands are
		// in the order they were deleted, which is not the order they were last
		// tried in.
		if errand.LastError != "" && errand.LastTriedAt >= at.triedAt {
			at.Trouble = errand.LastError
			at.triedAt = errand.LastTriedAt
		}
		by[key] = at
	}

	ending := []EndingWork{}
	for _, key := range order {
		ending = append(ending, by[key])
	}

	return ending, nil
}

// harnessesOf sends only recognized names from a verified inventory or
// persisted profile. A recorded name does not itself enable an adapter.
func harnessesOf(declared []string) []protocol.Harness {
	var harnesses []protocol.Harness
	for _, name := range declared {
		if harness := protocol.Harness(name); harness.Valid() {
			harnesses = append(harnesses, harness)
		}
	}

	return harnesses
}

// sortTopics orders each lane newest first.
func sortTopics(topics []TopicView) {
	// Active first, then stopped, then archived — the three stretches the
	// sidebar draws.
	lane := func(view TopicView) int {
		switch {
		case view.Archived:
			return 2
		case view.Stopped:
			return 1
		default:
			return 0
		}
	}

	sort.SliceStable(topics, func(i, j int) bool {
		a, b := topics[i], topics[j]
		switch {
		case lane(a) != lane(b):
			return lane(a) < lane(b)
		case !a.Topic.CreatedAt.Equal(b.Topic.CreatedAt):
			return a.Topic.CreatedAt.After(b.Topic.CreatedAt)
		default:
			return a.Topic.ID < b.Topic.ID
		}
	})
}

// ask makes one plain HTTP request to a node over its loopback tunnel port.
func (a *API) ask(ctx context.Context, node nodes.Connected, path string, into any) error {
	request, err := http.NewRequestWithContext(
		ctx, http.MethodGet, node.BaseURL+path, nil,
	)
	if err != nil {
		return err //nolint:wrapcheck // Callers name the operation; preserve the raw error (IDL 0082).
	}
	request.Header.Set("Authorization", "Bearer "+node.Token)

	answer, err := nodes.HTTPClient(a.Client).Do(request)
	if err != nil {
		return err //nolint:wrapcheck // Callers name the operation; preserve the raw error (IDL 0082).
	}
	defer func() { _ = answer.Body.Close() }()

	if answer.StatusCode != http.StatusOK {
		return fmt.Errorf("node returned HTTP %d", answer.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(answer.Body, upstreamMaxBytes))
	if err != nil {
		return fmt.Errorf("read node response: %w", err)
	}

	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("decode node response: %w", err)
	}

	return nil
}

// named is what to show for a topic on a machine that is not answering.
//
// An unnamed topic says so rather than being left blank, which draws as a row
// with nothing on it.
func named(topic store.Topic) string {
	if topic.Name == "" {
		return "untitled"
	}

	return topic.Name
}

// whenever is when a topic began, falling back to now for a stamp that cannot
// be read: an unparseable date is not a reason to leave a topic off the page.
func whenever(topic store.Topic, now time.Time) time.Time {
	started, err := time.Parse(time.RFC3339Nano, topic.CreatedAt)
	if err != nil {
		return now
	}

	return started
}
