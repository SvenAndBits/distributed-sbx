package api_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const (
	movedFrom = "Oldco/build-runners"
	movedTo   = "newco/build-runners"
	movedID   = 774120331
	// ssoGuarded sorts before movedFrom, so it is asked about first.
	ssoGuarded = "Acme/sso-guarded"
)

// movedGithub is a GitHub after a transfer: the account's list has the
// repository under its new name only, and asking for the old name is
// redirected to the repository by id, the way GitHub answers it. The one
// token it accepts is ghp_good.
func movedGithub(t *testing.T, listed ...map[string]any) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	authorised := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer ghp_good" {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		return true
	}
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if !authorised(w, r) {
			return
		}
		// A classic token with the repo scope: it can do everything, on
		// whatever the repository is called.
		w.Header().Set("X-Oauth-Scopes", "repo")
		write(t, w, map[string]string{"login": "the-new-login"})
	})
	mux.HandleFunc("GET /user/repos", func(w http.ResponseWriter, r *http.Request) {
		if !authorised(w, r) {
			return
		}
		write(t, w, listed)
	})
	mux.HandleFunc("GET /repos/{owner}/{name}", func(w http.ResponseWriter, r *http.Request) {
		if !authorised(w, r) {
			return
		}
		switch r.PathValue("owner") + "/" + r.PathValue("name") {
		case movedFrom:
			http.Redirect(w, r, "/repositories/"+strconv.Itoa(movedID), http.StatusMovedPermanently)
		case movedTo:
			write(t, w, map[string]any{"id": movedID, "full_name": movedTo, "ssh_url": "git@github.com:" + movedTo + ".git", "clone_url": "https://github.com/" + movedTo + ".git"})
		case ssoGuarded:
			// An organisation that wants SAML sign-in refuses this one
			// repository, and nothing else.
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	})
	mux.HandleFunc("GET /repositories/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !authorised(w, r) {
			return
		}
		if r.PathValue("id") != strconv.Itoa(movedID) {
			http.NotFound(w, r)
			return
		}
		write(t, w, map[string]any{"id": movedID, "full_name": movedTo, "ssh_url": "git@github.com:" + movedTo + ".git", "clone_url": "https://github.com/" + movedTo + ".git"})
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server
}

// movingNode is a node that takes its part of a move, and says what else it
// was asked, in order. outcome is what it answers, moved when empty.
type movingNode struct {
	mu      sync.Mutex
	asked   []string
	moved   []protocol.ProjectMoveCommand
	outcome protocol.ProjectMoveOutcome
}

func (n *movingNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	n.asked = append(n.asked, r.Method+" "+r.URL.Path)
	n.mu.Unlock()

	if sandboxFileFixture(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/project-moves":
		var command protocol.ProjectMoveCommand
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		n.mu.Lock()
		n.moved = append(n.moved, command)
		outcome := n.outcome
		n.mu.Unlock()
		if outcome == "" {
			outcome = protocol.ProjectMoveMoved
		}
		_ = json.NewEncoder(w).Encode(protocol.ProjectMoveResult{Outcome: outcome})
	case "/topic-lifecycle-inventory":
		_ = json.NewEncoder(w).Encode(protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{}})
	default:
		_, _ = w.Write([]byte("[]"))
	}
}

func (n *movingNode) commands() []protocol.ProjectMoveCommand {
	n.mu.Lock()
	defer n.mu.Unlock()

	return slices.Clone(n.moved)
}

func (n *movingNode) requests() []string {
	n.mu.Lock()
	defer n.mu.Unlock()

	return slices.Clone(n.asked)
}

func projectMoves(h *hub) []api.ProjectMoveView {
	h.t.Helper()

	var answer api.ProjectMovesResponse
	h.call(http.MethodGet, "/api/project-moves", nil, http.StatusOK, &answer)

	return answer.Moves
}

func movedTopic(h *hub, id, nodeID, repo string) {
	h.t.Helper()

	if _, err := createTestTopic(h.t.Context(), h.store, store.Topic{
		ID: id, NodeID: nodeID, Name: id, ProjectID: h.projectID(h.t, repo), Repo: repo, Dir: "/work/build-runners", NameSource: store.NameUser,
	}); err != nil {
		h.t.Fatalf("create topic %s: %v", id, err)
	}
}

// The operator's case: a project whose id the hub never learned, transferred
// before this hub could. The listing has only the new name, and GitHub answers
// the old one with the repository it is now. Move renames the project, points
// the connected node's checkout at the new name at once and the away node's
// when it comes back, before its topics are reconciled, and checks the stored
// token against the new name.
func TestAMovedRepositoryIsFoundAndMoved(t *testing.T) {
	t.Parallel()

	gitHub := movedGithub(t, map[string]any{"id": movedID, "full_name": movedTo})
	h := newHub(t, gitHub.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)

	here := &movingNode{}
	online := h.online("mac-1", here)
	awayRecord := h.enroll("mbp-m3")
	movedTopic(h, "tpc_here", online.record.ID, movedFrom)
	movedTopic(h, "tpc_away", awayRecord.ID, movedFrom)
	if _, err := h.store.SetProjectCredential(t.Context(), "ghp_good", store.ProjectCredentialMeta{
		ProjectID: h.projectID(t, movedFrom), Repo: movedFrom, Login: "the-old-login", Last4: "good", Kind: store.ProjectTokenFineGrained, Read: true, Valid: true,
	}); err != nil {
		t.Fatal(err)
	}

	if moves := projectMoves(h); len(moves) != 0 {
		t.Fatalf("a move before GitHub was asked: %+v", moves)
	}
	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, nil)
	moves := projectMoves(h)
	if len(moves) != 1 || moves[0].From != movedFrom || moves[0].To != movedTo ||
		moves[0].UpstreamID != movedID || moves[0].Refused || moves[0].MovedAt != "" {
		t.Fatalf("moves = %+v", moves)
	}

	var after api.ProjectMovesResponse
	movePath := fmt.Sprintf("/api/project-moves/%d", moves[0].ProjectID)
	h.call(http.MethodPost, movePath, nil, http.StatusOK, &after)
	if len(after.Moves) != 1 || after.Moves[0].MovedAt == "" {
		t.Fatalf("after Move = %+v", after.Moves)
	}
	parts := map[string]string{}
	for _, part := range after.Moves[0].Nodes {
		parts[part.NodeID] = part.Outcome
	}
	if want := map[string]string{online.record.ID: "moved", awayRecord.ID: ""}; !maps.Equal(parts, want) {
		t.Fatalf("parts = %v, want %v", parts, want)
	}
	if commands := here.commands(); len(commands) != 1 || commands[0].FromProject.Namespace != movedFrom || commands[0].ToProject.Namespace != movedTo || commands[0].ToProject.Provider != "github" || commands[0].ToProject.Instance != "https://github.com" || commands[0].Source != (protocol.RepositorySource{SSHCloneURL: "git@github.com:" + movedTo + ".git", HTTPSCloneURL: "https://github.com/" + movedTo + ".git"}) {
		t.Fatalf("the node was asked %+v", here.commands())
	}
	for _, id := range []string{"tpc_here", "tpc_away"} {
		topic, _, err := h.store.FindTopic(t.Context(), id)
		if err != nil || topic.Repo != movedTo {
			t.Fatalf("topic %s is about %q, err %v", id, topic.Repo, err)
		}
	}

	var token api.ProjectCredentialStatus
	h.call(http.MethodGet, h.projectPath("/api/project-credentials/", movedTo), nil, http.StatusOK, &token)
	if !token.Present || !token.Valid || token.Login != "the-new-login" || !token.PR {
		t.Fatalf("the token after the move = %+v", token)
	}

	// The away node comes back. Its part goes first, then its topics.
	away := &movingNode{}
	connected := h.connect(awayRecord, away)
	select {
	case <-h.api.NodeConnected(connected.connected(), alreadyRegistered()):
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	asked := away.requests()
	if len(asked) < 2 || asked[0] != "POST /project-moves" || !slices.Contains(asked[1:], "POST /topic-lifecycle-inventory") {
		t.Fatalf("the reconnected node was asked %v", asked)
	}
	if moves := projectMoves(h); len(moves) != 0 {
		t.Fatalf("the move is still shown after every node took its part: %+v", moves)
	}
	var none api.ProjectMovesResponse
	h.call(http.MethodPost, movePath, nil, http.StatusNotFound, &none)
}

// A project the hub already knows GitHub's id for, listed under another name:
// that is the move, found from the list alone.
func TestAMoveIsFoundByGithubsID(t *testing.T) {
	t.Parallel()

	gitHub := movedGithub(t, map[string]any{"id": movedID, "full_name": movedTo})
	h := newHub(t, gitHub.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
	node := h.enroll("mac-1")
	movedTopic(h, "tpc_old", node.ID, "Oldco/renamed-away")
	if err := h.store.RecordUpstreamID(t.Context(), h.projectID(t, "Oldco/renamed-away"), movedID); err != nil {
		t.Fatal(err)
	}

	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, nil)
	moves := projectMoves(h)
	if len(moves) != 1 || moves[0].From != "Oldco/renamed-away" || moves[0].To != movedTo {
		t.Fatalf("moves = %+v", moves)
	}
}

// The new name is already a project GitHub has another id for: the move is
// shown refused, with both ids, and Move changes nothing.
func TestAMoveOntoAnotherRepositoryIsRefused(t *testing.T) {
	t.Parallel()

	gitHub := movedGithub(t, map[string]any{"id": movedID, "full_name": movedTo})
	h := newHub(t, gitHub.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
	node := h.enroll("mac-1")
	movedTopic(h, "tpc_old", node.ID, movedFrom)
	movedTopic(h, "tpc_other", node.ID, movedTo)
	const otherID = 902118554
	if err := h.store.RecordUpstreamID(t.Context(), h.projectID(t, movedTo), otherID); err != nil {
		t.Fatal(err)
	}

	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, nil)
	moves := projectMoves(h)
	if len(moves) != 1 || !moves[0].Refused || moves[0].UpstreamID != movedID || moves[0].TargetUpstreamID != otherID {
		t.Fatalf("moves = %+v", moves)
	}
	h.call(http.MethodPost, h.projectPath("/api/project-moves/", movedFrom), nil, http.StatusConflict, nil)
	topic, _, err := h.store.FindTopic(t.Context(), "tpc_old")
	if err != nil || topic.Repo != movedFrom {
		t.Fatalf("the refused move moved the topic to %q, err %v", topic.Repo, err)
	}
}

// A listed project the hub had no id for learns it, and is not a move.
func TestAListedProjectLearnsItsGithubID(t *testing.T) {
	t.Parallel()

	gitHub := movedGithub(t, map[string]any{"id": movedID, "full_name": movedTo})
	h := newHub(t, gitHub.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
	node := h.enroll("mac-1")
	movedTopic(h, "tpc_new", node.ID, movedTo)

	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, nil)
	projects, err := h.store.Projects(t.Context())
	if err != nil || len(projects) != 1 || projects[0].UpstreamID == nil || *projects[0].UpstreamID != movedID {
		t.Fatalf("projects = %+v, err %v", projects, err)
	}
	if moves := projectMoves(h); len(moves) != 0 {
		t.Fatalf("moves = %+v", moves)
	}
}

// A project's name listed with another id belongs to another repository now;
// the project's own repository, found by its id, is where it moved.
func TestANameTakenByAnotherRepositoryIsAMove(t *testing.T) {
	t.Parallel()

	gitHub := movedGithub(
		t,
		map[string]any{"id": movedID, "full_name": movedTo},
		map[string]any{"id": 1, "full_name": movedFrom},
	)
	h := newHub(t, gitHub.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
	node := h.enroll("mac-1")
	movedTopic(h, "tpc_old", node.ID, movedFrom)
	if err := h.store.RecordUpstreamID(t.Context(), h.projectID(t, movedFrom), movedID); err != nil {
		t.Fatal(err)
	}

	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, nil)
	moves := projectMoves(h)
	if len(moves) != 1 || moves[0].From != movedFrom || moves[0].To != movedTo {
		t.Fatalf("moves = %+v", moves)
	}
}

// A move the operator has not made is withdrawn once GitHub lists the old
// name as its own repository again.
func TestAFoundMoveIsWithdrawnWhenTheNameIsItsOwnAgain(t *testing.T) {
	t.Parallel()

	gitHub := movedGithub(t, map[string]any{"id": movedID, "full_name": movedFrom})
	h := newHub(t, gitHub.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
	node := h.enroll("mac-1")
	movedTopic(h, "tpc_old", node.ID, movedFrom)
	if err := h.store.RecordProjectMove(t.Context(), h.projectID(t, movedFrom), movedTo, movedID); err != nil {
		t.Fatal(err)
	}
	if moves := projectMoves(h); len(moves) != 1 {
		t.Fatalf("the precondition: moves = %+v", moves)
	}

	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, nil)
	if moves := projectMoves(h); len(moves) != 0 {
		t.Fatalf("moves = %+v", moves)
	}
}

// A project GitHub does not list is asked about by its id when the hub knows
// it, so a moved repository beyond the first page is still found. The new
// name's project that a new-name topic made, which could not learn the id
// its holder already had, is where the holder moved.
func TestAnUnlistedProjectIsFoundByItsID(t *testing.T) {
	t.Parallel()

	gitHub := movedGithub(t)
	h := newHub(t, gitHub.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
	node := h.enroll("mac-1")
	movedTopic(h, "tpc_old", node.ID, movedFrom)
	movedTopic(h, "tpc_new", node.ID, movedTo)
	if err := h.store.RecordUpstreamID(t.Context(), h.projectID(t, movedFrom), movedID); err != nil {
		t.Fatal(err)
	}

	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, nil)
	moves := projectMoves(h)
	if len(moves) != 1 || moves[0].From != movedFrom || moves[0].To != movedTo || moves[0].Refused {
		t.Fatalf("moves = %+v", moves)
	}
}

// A project whose name differs from GitHub's only in case is the same
// repository: it learns the id and raises no move.
func TestACaseOnlyDifferenceIsNoMove(t *testing.T) {
	t.Parallel()

	gitHub := movedGithub(t, map[string]any{"id": movedID, "full_name": movedTo})
	h := newHub(t, gitHub.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
	node := h.enroll("mac-1")
	// Both topics address one saved identity whose display case differs from
	// GitHub's canonical answer, not two separately unresolved project rows.
	projectID := h.projectID(t, strings.ToUpper(movedTo[:1])+movedTo[1:])
	for _, id := range []string{"tpc_lower", "tpc_upper"} {
		if _, err := createTestTopic(t.Context(), h.store, store.Topic{ID: id, NodeID: node.ID, ProjectID: projectID, Dir: "/srv/work/" + id}); err != nil {
			t.Fatal(err)
		}
	}

	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, nil)
	if moves := projectMoves(h); len(moves) != 0 {
		t.Fatalf("moves = %+v", moves)
	}
}

// A node that left its checkout alone is asked again when the operator presses
// Move, and one that answers moved then finishes the move.
func TestMoveAsksAKeptNodeAgain(t *testing.T) {
	t.Parallel()

	gitHub := movedGithub(t, map[string]any{"id": movedID, "full_name": movedTo})
	h := newHub(t, gitHub.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
	node := &movingNode{outcome: protocol.ProjectMoveKept}
	online := h.online("mac-1", node)
	movedTopic(h, "tpc_old", online.record.ID, movedFrom)
	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, nil)

	var after api.ProjectMovesResponse
	movePath := h.projectPath("/api/project-moves/", movedFrom)
	h.call(http.MethodPost, movePath, nil, http.StatusOK, &after)
	if len(after.Moves) != 1 || after.Moves[0].Nodes[0].Outcome != "kept" {
		t.Fatalf("after the first Move = %+v", after.Moves)
	}

	node.mu.Lock()
	node.outcome = protocol.ProjectMoveMoved
	node.mu.Unlock()
	h.call(http.MethodPost, movePath, nil, http.StatusOK, &after)
	if len(node.commands()) != 2 {
		t.Fatalf("the node was asked %d times", len(node.commands()))
	}
	if len(after.Moves) != 0 {
		t.Fatalf("after the second Move = %+v", after.Moves)
	}
}

// A repository GitHub refuses on its own — an organisation that wants SAML
// sign-in — is skipped, and the projects after it are still asked about.
func TestARefusedLookupSkipsOnlyItsProject(t *testing.T) {
	t.Parallel()

	gitHub := movedGithub(t)
	h := newHub(t, gitHub.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
	node := h.enroll("mac-1")
	movedTopic(h, "tpc_sso", node.ID, ssoGuarded)
	movedTopic(h, "tpc_old", node.ID, movedFrom)

	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, nil)
	moves := projectMoves(h)
	if len(moves) != 1 || moves[0].From != movedFrom {
		t.Fatalf("moves = %+v", moves)
	}
}

// Try again on a refused move asks GitHub now. While the answer still refuses
// it, it stays refused; once GitHub says the repository is somewhere nothing
// else holds, it is an ordinary move.
func TestTryAgainAsksGithubAboutARefusedMove(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	now := movedTo
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, _ *http.Request) {
		write(t, w, map[string]string{"login": "an-operator"})
	})
	mux.HandleFunc("GET /user/repos", func(w http.ResponseWriter, _ *http.Request) {
		write(t, w, []any{})
	})
	mux.HandleFunc("GET /repos/{owner}/{name}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.PathValue("owner")+"/"+r.PathValue("name") == movedFrom {
			write(t, w, map[string]any{"id": movedID, "full_name": now})
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("GET /repositories/{id}", http.NotFound)
	gitHub := httptest.NewServer(mux)
	t.Cleanup(gitHub.Close)

	h := newHub(t, gitHub.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
	node := h.enroll("mac-1")
	movedTopic(h, "tpc_old", node.ID, movedFrom)
	movedTopic(h, "tpc_other", node.ID, movedTo)
	if err := h.store.RecordUpstreamID(t.Context(), h.projectID(t, movedTo), 902118554); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, nil)
	if moves := projectMoves(h); len(moves) != 1 || !moves[0].Refused {
		t.Fatalf("the precondition: moves = %+v", moves)
	}

	var again api.ProjectMovesResponse
	h.call(http.MethodPost, h.projectPath("/api/project-move-checks/", movedFrom), nil, http.StatusOK, &again)
	if len(again.Moves) != 1 || !again.Moves[0].Refused {
		t.Fatalf("a refusal that still holds = %+v", again.Moves)
	}

	mu.Lock()
	now = "newco/build-runners-2"
	mu.Unlock()
	h.call(http.MethodPost, h.projectPath("/api/project-move-checks/", movedFrom), nil, http.StatusOK, &again)
	if len(again.Moves) != 1 || again.Moves[0].Refused || again.Moves[0].To != "newco/build-runners-2" {
		t.Fatalf("a refusal that no longer holds = %+v", again.Moves)
	}
}

func TestTryAgainKeepsMoveEvidenceFromDisjointGithubConnections(t *testing.T) {
	t.Parallel()
	const targetID = 902118554
	const sourceNow = "newco/source-renamed"
	const targetNow = "newco/target-renamed"
	for _, targetVisible := range []bool{true, false} {
		name := "disjoint access"
		if !targetVisible {
			name = "target inaccessible"
		}
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			requests := map[string]int{}
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				mu.Lock()
				requests[token+" "+r.URL.Path]++
				mu.Unlock()
				var repository struct {
					ID   int64  `json:"id"`
					Name string `json:"full_name"`
				}
				switch {
				case token == "source" && r.URL.Path == "/repositories/"+strconv.FormatInt(movedID, 10):
					repository.ID, repository.Name = movedID, sourceNow
				case targetVisible && token == "target" && r.URL.Path == "/repositories/"+strconv.FormatInt(targetID, 10):
					repository.ID, repository.Name = targetID, targetNow
				default:
					http.NotFound(w, r)
					return
				}
				write(t, w, repository)
			}))
			t.Cleanup(github.Close)
			h := newHub(t, github.URL)
			for _, token := range []string{"source", "target"} {
				if _, err := h.store.SaveGithub(t.Context(), 0, store.GithubPAT, token, token, ""); err != nil {
					t.Fatal(err)
				}
			}
			node := h.enroll("disjoint-lookups")
			movedTopic(h, "tpc_source", node.ID, movedFrom)
			movedTopic(h, "tpc_target", node.ID, movedTo)
			for project, id := range map[string]int64{movedFrom: movedID, movedTo: targetID} {
				if err := h.store.RecordUpstreamID(t.Context(), h.projectID(t, project), id); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.store.RecordProjectMove(t.Context(), h.projectID(t, movedFrom), movedTo, movedID); err != nil {
				t.Fatal(err)
			}
			if before := projectMoves(h); len(before) != 1 || !before[0].Refused {
				t.Fatalf("expected an initially refused move: %+v", before)
			}
			var again api.ProjectMovesResponse
			h.call(http.MethodPost, h.projectPath("/api/project-move-checks/", movedFrom), nil, http.StatusOK, &again)
			want := map[string]string{movedFrom: sourceNow}
			if targetVisible {
				want[movedTo] = targetNow
			}
			if len(again.Moves) != len(want) {
				t.Fatalf("moves: %+v, want %v", again.Moves, want)
			}
			for _, move := range again.Moves {
				if move.Refused || move.To != want[move.From] {
					t.Fatalf("lost positive move evidence: %+v", move)
				}
			}
			identities, err := h.store.Projects(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(identities) != 2 {
				t.Fatalf("project identities changed: %+v", identities)
			}
			for _, identity := range identities {
				if identity.UpstreamID == nil || *identity.UpstreamID != map[string]int64{movedFrom: movedID, movedTo: targetID}[identity.Namespace] {
					t.Fatalf("lookup changed stored identity: %+v", identity)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if requests["source /repositories/"+strconv.FormatInt(movedID, 10)] != 1 || requests["target /repositories/"+strconv.FormatInt(targetID, 10)] != 1 {
				t.Fatalf("did not ask disjoint credentials: %v", requests)
			}
		})
	}
}
