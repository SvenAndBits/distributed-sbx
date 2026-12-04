package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// What the hub believes, against what this machine shows.
//
// This is the last thing the doctor cannot do from the machine alone, and it is
// the half that catches the faults nothing local can see. A node whose package
// was upgraded while the daemon kept running the binary it had already opened
// reports its new version to `--version` and its old one to the hub, and every
// file on the machine agrees with itself. A node the hub has forgotten is
// running perfectly and reaching nobody. A hub and a node at different releases
// is an installation that does not work, and neither end says so on its own.
//
// **Everything from here is a memory, and is reported as one.** A hub keeps what
// an unreachable node last said, deliberately — unreachable is not empty — so a
// record can be months old and look exactly like a fresh one. Every finding
// built from it names when the hub last heard from the node, and no finding here
// is stated as the present tense of anything except the hub's own answer.
//
// It needs the operator's password, which is prompted for and never taken from
// an argument. So these checks are a tier: absent a password, the doctor is
// complete without them and says the tier was skipped rather than pretending
// there was nothing to compare.

// Hub is how the doctor reaches a hub, and is empty when it was not asked to.
type Hub struct {
	// URL is the hub's own address — its API, not the node enrollment endpoint.
	// Empty means no hub was reached and the comparison did not run.
	URL string

	// Password is the operator's, read from a terminal or a pipe by the command
	// and never from an argument. It leaves this process only in the body of
	// the login request.
	Password string
}

// hubChecks compare what the hub last heard with what this machine shows.
func hubChecks(ctx context.Context, m Machine, hub Hub, installations []Installation) []Result {
	if hub.URL == "" {
		return nil
	}

	client, err := logIn(ctx, hub)
	if err != nil {
		return []Result{fail(
			Install, "hub.reachable",
			fmt.Sprintf("The hub at %s could not be reached or would not accept the password: %s.", hub.URL, err),
			"the hub answers and accepts the operator's password",
			&Repair{
				What: "start the hub if it is not running, and check this is its address" +
					" and its password; `distributed-hubd password` sets a new one",
				Command:        "sudo distributed-hubd password",
				NeedsPrivilege: true,
			},
		)}
	}

	results := []Result{pass(
		Install, "hub.reachable",
		fmt.Sprintf("The hub at %s answered and accepted the password.", hub.URL),
		"the hub answers and accepts the operator's password",
	)}

	fleet, err := client.nodes(ctx)
	if err != nil {
		results = append(results, fail(Install, "hub.fleet",
			fmt.Sprintf("Could not list the hub's nodes: %s.", err),
			"the hub lists its nodes", nil))

		return withLogout(results, client.close(ctx))
	}

	results = append(results, comparisons(m, fleet, installations)...)

	// Logged out last, and what it says goes into the report rather than being
	// dropped: a logout that failed leaves the month-long session this exists to
	// prevent, and the operator is the only one who can end it.
	return withLogout(results, client.close(ctx))
}

// comparisons are the findings that need both sides.
func comparisons(m Machine, fleet []hubNode, installations []Installation) []Result {
	node := find(installations, Node)
	if !node.Present {
		// A machine with no node has nothing to compare, and the fleet listing
		// is not this machine's business.
		return nil
	}

	nodeID, err := m.enrolledID(node)
	if err != nil {
		// Not "never claimed": a credential that could not be read says
		// nothing about whether the hub knows this node.
		return []Result{fail(Node, "hub.sees-node",
			fmt.Sprintf("The node's credential could not be read, so the hub's record cannot be found: %s.", err),
			"the hub has a record of this machine's node", nil)}
	}
	if nodeID == "" {
		return []Result{warn(Node, "hub.sees-node",
			"The node has never been enrolled, so the hub has no record of it.",
			"the hub has a record of this machine's node", nil)}
	}

	recorded, found := findNode(fleet, nodeID)
	if !found {
		return []Result{fail(
			Node, "hub.sees-node",
			fmt.Sprintf("The hub has no record of this node, %s.", nodeID),
			"the hub has a record of this machine's node",
			&Repair{
				What: "enrol this node again with the line from the hub's Nodes screen; the hub has forgotten it," +
					" so its credential will be refused and it will come back as a new node",
				EndsTerminals: true,
			},
			"a node the hub has forgotten keeps knocking and is refused every time",
		)}
	}

	heard := lastHeard(recorded)

	results := []Result{
		pass(Node, "hub.sees-node",
			fmt.Sprintf("The hub knows this node as %s.", recorded.ID),
			"the hub has a record of this machine's node",
			heard),
		connectedCheck(recorded, heard),
	}

	return append(results, recordedVersionCheck(node, recorded, heard))
}

// connectedCheck is whether the hub can reach this machine right now.
//
// The one finding on this side that is not a memory: `connected` is the hub's
// live tunnel registry rather than a row it wrote down.
func connectedCheck(recorded hubNode, heard string) Result {
	const check = "hub.connected"
	const rule = "the hub can reach this machine"

	if recorded.Connected {
		return pass(
			Node, check,
			fmt.Sprintf("The hub is connected to this node, %s.", recorded.ID),
			rule,
			// Carried on this branch too. The first half of that sentence is the
			// hub's record, and a reader has no way to tell which half of a
			// sentence is a memory unless every one of them says.
			heard,
		)
	}

	return fail(
		Node, check,
		fmt.Sprintf("The hub is not connected to this node, %s.", recorded.ID),
		rule,
		&Repair{
			What: "read the node's own log for the attempts behind this;" +
				" this end only knows that it cannot reach the machine",
			Command: "journalctl -u distributed-node -n 50",
		},
		heard,
	)
}

// recordedVersionCheck is the version the hub was told against the version this
// machine has.
//
// This is the finding that exists nowhere else. A node describes itself at
// enrollment and on every reconnection, so the hub's record is the version of
// the binary the *running daemon* was started from — while `--version` on this
// machine reports the binary on disk. A package upgraded under a daemon that
// was never restarted makes those two differ, and every file on the machine
// agrees with itself.
func recordedVersionCheck(node Installation, recorded hubNode, heard string) Result {
	const check = "hub.node.version"
	const rule = "the running daemon is the version installed on this machine"

	switch {
	case node.Version == "" || recorded.Version == "":
		return warn(Node, check,
			"One of the two versions is unknown, so there is nothing to compare.",
			rule, nil, heard)

	case node.Version == recorded.Version:
		return pass(Node, check,
			fmt.Sprintf("The node told the hub it runs %s, which is what is installed.", recorded.Version),
			rule, heard)
	}

	return fail(
		Node, check,
		fmt.Sprintf("Version %s is installed, but the node told the hub it runs %s.", node.Version, recorded.Version),
		rule,
		&Repair{
			What: "restart the daemon so it runs the binary that is installed;" +
				" it is still running the one it started from",
			Command:        restartLine(node),
			NeedsPrivilege: node.Service != nil && node.Service.Active == setup.System,
			EndsTerminals:  true,
			Remedy:         restartRemedy(node),
		},
		heard,
		"a package upgraded under a running daemon leaves every file on this machine agreeing with itself",
	)
}

// lastHeard is the sentence every memory-derived finding carries.
func lastHeard(recorded hubNode) string {
	if recorded.LastSeenAt == "" {
		return "the hub has never recorded hearing from this node"
	}

	when, err := time.Parse(time.RFC3339, recorded.LastSeenAt)
	if err != nil {
		return "the hub last heard from this node at " + recorded.LastSeenAt
	}

	return fmt.Sprintf("the hub last heard from this node at %s", when.Format(time.RFC3339))
}

// hubNode is what the hub says about one node.
//
// The hub's own `NodeView` embeds its store record, which this package would
// otherwise have to import wholesale to name four fields of. Declared here
// against the same JSON so the doctor reads the hub's answer without taking on
// the hub's storage layer — and a test compares the two shapes so they cannot
// drift apart in silence.
type hubNode struct {
	ID         string `json:"id"`
	Version    string `json:"version"`
	LastSeenAt string `json:"lastSeenAt"`
	Connected  bool   `json:"connected"`
}

// enrolledID is the node id this machine's credential holds.
//
// Empty with no error is a node that has never been claimed, which is a state
// rather than a fault. An error is a credential that could not be read, which
// is a different thing and must not be reported as the first: the ordinary
// cause is a system daemon's file under a home the operator cannot open.
func (m Machine) enrolledID(node Installation) (string, error) {
	service := node.Service
	if service == nil || service.Active == "" {
		return "", nil
	}
	if service.EnvTrouble != "" {
		return "", errors.New(service.EnvTrouble)
	}

	path := service.Env["DISTRIBUTED_CREDENTIALS"]
	if path == "" {
		path = m.defaultCredentials(service.Active)
	}

	credentials, err := hublink.LoadCredentials(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}

	return credentials.NodeID, nil
}

// find is one component's installation.
func find(installations []Installation, component Component) Installation {
	for _, installation := range installations {
		if installation.Component == component {
			return installation
		}
	}

	return Installation{Component: component}
}

// findNode is one node in the hub's fleet.
func findNode(fleet []hubNode, id string) (hubNode, bool) {
	for _, node := range fleet {
		if node.ID == id {
			return node, true
		}
	}

	return hubNode{}, false
}

// session is a logged-in connection to a hub.
//
// A bearer token rather than a cookie, which is what the hub says a non-browser
// caller carries and what this repository's other non-browser client already
// does. It also makes logging out fall out naturally, which matters more than
// the transport: an operator session lives for a month, and a diagnostic
// somebody is encouraged to run repeatedly must not leave a month-long
// fleet-opening credential behind on every run.
type session struct {
	client *http.Client
	url    string
	token  string
}

// logIn opens one, or says why it could not.
//
// The password goes in a request body and nowhere else. It is never a query
// parameter, never a header this would log, and never an argument — see
// setup.AskSecret for why the last of those matters most.
func logIn(ctx context.Context, hub Hub) (*session, error) {
	base, err := url.Parse(hub.URL)
	if err != nil {
		return nil, fmt.Errorf("%s is not a URL: %w", hub.URL, err)
	}

	open := &session{
		client: &http.Client{Timeout: hubTimeout},
		url:    strings.TrimSuffix(base.String(), "/"),
	}

	// Hello first, unauthenticated, so that "the hub is not there" and "the
	// password is wrong" are different sentences rather than one. A test asserts
	// both halves, because a single message covering the two would pass a test
	// that only looked for the word.
	if err := open.get(ctx, "/api/hub/hello", nil); err != nil {
		return nil, fmt.Errorf("the hub did not answer: %w", err)
	}

	var opened struct {
		Token string `json:"token"`
	}
	if err := open.post(ctx, "/api/auth/password", "",
		map[string]string{"password": hub.Password}, &opened); err != nil {
		return nil, fmt.Errorf("the hub refused the password: %w", err)
	}
	if opened.Token == "" {
		return nil, errors.New("the hub accepted the password and issued no token")
	}

	open.token = opened.Token

	return open, nil
}

// close ends the operator session this opened.
//
// On its own context, as the node's enrolment does, and for the same reason:
// the point of logging out is that it happens even when whatever the session
// was opened for did not.
func (s *session) close(ctx context.Context) []string {
	if err := s.post(context.WithoutCancel(ctx), "/api/auth/logout", s.token, struct{}{}, nil); err != nil {
		// Reported rather than dropped. A logout that failed leaves exactly the
		// month-long fleet-opening session this exists to prevent, and the
		// operator is the only one who can go and end it.
		return []string{"this run could not log out of the hub again, so its session is still open: " + err.Error()}
	}

	return nil
}

// nodes is the hub's fleet.
func (s *session) nodes(ctx context.Context) ([]hubNode, error) {
	var fleet []hubNode
	if err := s.get(ctx, "/api/nodes", &fleet); err != nil {
		return nil, err
	}

	return fleet, nil
}

func (s *session) get(ctx context.Context, path string, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url+path, nil)
	if err != nil {
		return fmt.Errorf("ask %s: %w", path, err)
	}
	s.authorize(request)

	return s.do(request, into)
}

func (s *session) post(ctx context.Context, path, token string, body, into any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("prepare %s: %w", path, err)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url+path, bytes.NewReader(encoded))
	if err != nil {
		return fmt.Errorf("ask %s: %w", path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}

	return s.do(request, into)
}

// authorize presents the session, once there is one. The login itself carries
// none, which is why this is not folded into do.
func (s *session) authorize(request *http.Request) {
	if s.token != "" {
		request.Header.Set("Authorization", "Bearer "+s.token)
	}
}

func (s *session) do(request *http.Request, into any) error {
	response, err := s.client.Do(request)
	if err != nil {
		return fmt.Errorf("%s: %w", request.URL.Path, err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("%s answered %s", request.URL.Path, response.Status)
	}

	if into == nil {
		return nil
	}

	if err := json.NewDecoder(io.LimitReader(response.Body, hubLimit)).Decode(into); err != nil {
		return fmt.Errorf("read the answer from %s: %w", request.URL.Path, err)
	}

	return nil
}

const (
	// hubTimeout bounds one exchange with a hub, which may be across a network.
	hubTimeout = 15 * time.Second

	// hubLimit is how much of an answer is read. A fleet listing of a few
	// hundred machines is well inside this.
	hubLimit = 8 << 20
)

// withLogout attaches whatever the logout had to say to the reachability
// finding, which is the one this tier's session belongs to.
func withLogout(results []Result, trouble []string) []Result {
	if len(trouble) == 0 {
		return results
	}

	for i := range results {
		if results[i].Check == "hub.reachable" {
			results[i].Evidence = append(results[i].Evidence, trouble...)

			break
		}
	}

	return results
}

// restartLine is the restart an operator would type for this node, in the
// scope it runs in — or both scopes when the scope is not known, which is a
// node on a machine with no systemd.
func restartLine(node Installation) string {
	if node.Service == nil || node.Service.Active == "" {
		return "systemctl restart distributed-node   # or, for yourself: systemctl --user restart distributed-node"
	}

	return fmt.Sprintf("%ssystemctl%s restart distributed-node",
		sudoFor(node.Service.Active), userFlag(node.Service.Active))
}

// restartRemedy is restartLine's repair for fix, which only exists when the
// scope is known: with no scope there is no unit to restart, and guessing one
// is what this package does not do.
func restartRemedy(node Installation) Remedy {
	if node.Service == nil || node.Service.Active == "" {
		return ""
	}

	return RestartNode
}
