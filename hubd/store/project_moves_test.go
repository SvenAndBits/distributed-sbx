package store

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	oldName = "Oldco/build-runners"
	newName = "newco/build-runners"
	repoID  = int64(774120331)
)

// moveTopic records a topic about repo on nodeID.
func moveTopic(t *testing.T, s *Store, id, nodeID, repo string) {
	t.Helper()

	if _, err := createTestTopic(t.Context(), s, Topic{
		ID: id, NodeID: nodeID, Name: id, ProjectID: testProject(t, s, repo), Repo: repo, Dir: "/work/build-runners", NameSource: NameUser,
	}); err != nil {
		t.Fatalf("create topic %s: %v", id, err)
	}
}

func topicRepo(t *testing.T, s *Store, id string) string {
	t.Helper()

	topic, found, err := s.FindTopic(t.Context(), id)
	if err != nil || !found {
		t.Fatalf("find topic %s: found %v, err %v", id, found, err)
	}

	return topic.Repo
}

func projectNames(t *testing.T, s *Store) map[string]int64 {
	t.Helper()

	projects, err := s.Projects(t.Context())
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	names := map[string]int64{}
	for _, p := range projects {
		names[p.Namespace] = 0
		if p.UpstreamID != nil {
			names[p.Namespace] = *p.UpstreamID
		}
	}

	return names
}

// A repository moved to a name no project has yet: the project row takes the
// new name and GitHub's id, and everything under it comes along untouched.
func TestMovingAProjectRenamesItsRow(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, _ := open(t)
	node := enrol(t, s, "laptop").Node.ID
	moveTopic(t, s, "tpc_old", node, oldName)
	testProject(t, s, "upstream/other")
	if _, err := s.SetProjectFavorite(ctx, testProject(t, s, oldName)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, oldName), newName, repoID); err != nil {
		t.Fatal(err)
	}
	moves, err := s.ProjectMoves(ctx)
	if err != nil || len(moves) != 1 || moves[0].MovedAt != "" || moves[0].Refused() {
		t.Fatalf("found moves = %+v, err %v", moves, err)
	}

	moved, err := s.MoveProject(ctx, testMove(t, s, oldName), []string{node}, nil)
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if moved.MovedAt == "" || len(moved.Nodes) != 1 || moved.Nodes[0].Outcome != "" {
		t.Fatalf("moved = %+v", moved)
	}

	if names := projectNames(t, s); !reflect.DeepEqual(names, map[string]int64{newName: repoID, "upstream/other": 0}) {
		t.Fatalf("projects = %v", names)
	}
	if repo := topicRepo(t, s, "tpc_old"); repo != newName {
		t.Fatalf("the old topic is about %q", repo)
	}
	favorites, err := s.ProjectFavorites(ctx)
	if err != nil || len(favorites) != 1 || favorites[0].Repo != newName {
		t.Fatalf("favorites = %+v, err %v", favorites, err)
	}
	// The node's part is owed until it answers, and answering finishes it.
	owed, err := s.OwedProjectMoves(ctx, node)
	if err != nil || len(owed) != 1 || owed[0].From != oldName {
		t.Fatalf("owed = %+v, err %v", owed, err)
	}
	if err := s.RecordProjectMoveNode(ctx, testMove(t, s, oldName), node, MoveOriginMoved); err != nil {
		t.Fatal(err)
	}
	if moves, err := s.ProjectMoves(ctx); err != nil || len(moves) != 0 {
		t.Fatalf("a finished move is still shown: %+v, err %v", moves, err)
	}
	var rows int
	if err := s.writer.QueryRowContext(ctx, "SELECT COUNT(*) FROM project_moves").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a finished move is still kept: %d rows, err %v", rows, err)
	}
}

// A topic was already started under the new name, so the new name is a
// project of its own. The move merges the old one into it: where both hold a
// setting the new one's wins, and everything else comes across.
func TestMovingOntoAnExistingProjectMergesAndTheNewNameWins(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, _ := open(t)
	node := enrol(t, s, "laptop").Node.ID
	other := enrol(t, s, "desktop").Node.ID
	moveTopic(t, s, "tpc_old", node, oldName)
	moveTopic(t, s, "tpc_new", node, newName)
	for repo, document := range map[string]string{oldName: "network: {allow: [old.example.com]}", newName: "network: {allow: [new.example.com]}"} {
		if _, err := s.PutProjectConfig(ctx, testProject(t, s, repo), ProjectConfig{YAML: document, Dockerfile: "draft for " + repo}); err != nil {
			t.Fatal(err)
		}
	}

	// Both hold an icon and a remembered node: the new name's win.
	for repo, icon := range map[string]string{oldName: "data:old", newName: "data:new"} {
		if _, err := s.SetProjectIcon(ctx, testProject(t, s, repo), icon); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RememberProjectNode(ctx, testProject(t, s, oldName), other); err != nil {
		t.Fatal(err)
	}
	if err := s.RememberProjectNode(ctx, testProject(t, s, newName), node); err != nil {
		t.Fatal(err)
	}
	// Both hold a clone token: the new name's wins.
	for repo, login := range map[string]string{oldName: "old-login", newName: "new-login"} {
		if _, err := s.SetProjectCredential(ctx, "ghp_"+login, ProjectCredentialMeta{ProjectID: testProject(t, s, repo), Repo: repo, Login: login, Valid: true}); err != nil {
			t.Fatal(err)
		}
	}
	// Only the old one is a favourite: it comes across.
	if _, err := s.SetProjectFavorite(ctx, testProject(t, s, oldName)); err != nil {
		t.Fatal(err)
	}

	// The new name's project has no GitHub id yet, which is not a refusal.
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, oldName), newName, repoID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MoveProject(ctx, testMove(t, s, oldName), []string{node, other}, nil); err != nil {
		t.Fatalf("move: %v", err)
	}

	if names := projectNames(t, s); !reflect.DeepEqual(names, map[string]int64{newName: repoID}) {
		t.Fatalf("projects = %v", names)
	}
	config, err := s.ProjectConfig(ctx, testProject(t, s, newName))
	if err != nil || config.YAML != "network: {allow: [new.example.com]}" || config.Dockerfile != "draft for "+newName {
		t.Fatalf("survivor configuration = %+v, %v", config, err)
	}
	for _, id := range []string{"tpc_old", "tpc_new"} {
		if repo := topicRepo(t, s, id); repo != newName {
			t.Fatalf("topic %s is about %q", id, repo)
		}
	}
	icons, err := s.ProjectIcons(ctx)
	if err != nil || len(icons) != 1 || icons[0].Repo != newName || icons[0].Icon != "data:new" {
		t.Fatalf("icons = %+v, err %v", icons, err)
	}
	remembered, err := s.ProjectNodes(ctx)
	if err != nil || len(remembered) != 1 || remembered[0].Repo != newName || remembered[0].NodeID != node {
		t.Fatalf("remembered nodes = %+v, err %v", remembered, err)
	}
	favorites, err := s.ProjectFavorites(ctx)
	if err != nil || len(favorites) != 1 || favorites[0].Repo != newName {
		t.Fatalf("favorites = %+v, err %v", favorites, err)
	}
	token, present, err := s.ProjectCredentialToken(ctx, testProject(t, s, newName))
	if err != nil || !present || token != "ghp_new-login" {
		t.Fatalf("the clone token after the merge = %q, present %v, err %v", token, present, err)
	}
}

func TestProjectMoveTransfersConfigWhenSurvivorHasNone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, _ := open(t)
	node := enrol(t, s, "laptop").Node.ID
	moveTopic(t, s, "tpc_old", node, oldName)
	moveTopic(t, s, "tpc_new", node, newName)
	before, err := s.PutProjectConfig(ctx, testProject(t, s, oldName), ProjectConfig{YAML: "network: {allow: [old.example.com]}", Dockerfile: "retained draft"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, oldName), newName, repoID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MoveProject(ctx, testMove(t, s, oldName), nil, nil); err != nil {
		t.Fatal(err)
	}
	after, err := s.ProjectConfig(ctx, testProject(t, s, newName))
	if err != nil || after != before {
		t.Fatalf("transferred config = %+v, want %+v: %v", after, before, err)
	}
}

// A known different destination repository is not an authorized Move target.
func TestAMoveOntoADifferentRepositoryIsRefused(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, _ := open(t)
	node := enrol(t, s, "laptop").Node.ID
	moveTopic(t, s, "tpc_old", node, oldName)
	moveTopic(t, s, "tpc_new", node, newName)
	oldLocalID, newLocalID := testExistingProject(t, s, oldName), testExistingProject(t, s, newName)
	const otherID = int64(902118554)
	if err := s.RecordUpstreamID(ctx, testExistingProject(t, s, newName), otherID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, oldName), newName, repoID); err != nil {
		t.Fatal(err)
	}

	moves, err := s.ProjectMoves(ctx)
	if err != nil || len(moves) != 1 || !moves[0].Refused() || moves[0].TargetUpstreamID != otherID {
		t.Fatalf("moves = %+v, err %v", moves, err)
	}
	if _, err := s.MoveProject(ctx, testMove(t, s, oldName), []string{node}, nil); !errors.Is(err, ErrProjectMoveRefused) {
		t.Fatalf("move = %v", err)
	}
	if repo := topicRepo(t, s, "tpc_old"); repo != oldName {
		t.Fatalf("refused move changed old topic namespace: %q", repo)
	}
	old, err := s.Project(ctx, oldLocalID)
	if err != nil || old.Namespace != oldName || old.UpstreamID != nil {
		t.Fatalf("refused move changed source identity=%+v err=%v", old, err)
	}
	target, err := s.Project(ctx, newLocalID)
	if err != nil || target.Namespace != newName || target.UpstreamID == nil || *target.UpstreamID != otherID {
		t.Fatalf("refused move changed target identity=%+v err=%v", target, err)
	}
	for topic, id := range map[string]int64{"tpc_old": oldLocalID, "tpc_new": newLocalID} {
		p, found, err := s.FindTopic(ctx, topic)
		if err != nil || !found || p.ProjectID != id {
			t.Fatalf("topic %s rebound: %+v err=%v", topic, p, err)
		}
	}
}

// GitHub's id is written once, to the one project that holds it: a second
// project named for the same repository is a move, not a second holder.
func TestAGithubIDBelongsToOneProject(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, _ := open(t)
	node := enrol(t, s, "laptop").Node.ID
	moveTopic(t, s, "tpc_old", node, oldName)
	moveTopic(t, s, "tpc_new", node, newName)

	if err := s.RecordUpstreamID(ctx, testExistingProject(t, s, oldName), repoID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordUpstreamID(ctx, testExistingProject(t, s, newName), repoID); !errors.Is(err, ErrProjectIdentityConflict) {
		t.Fatalf("duplicate upstream identity: %v", err)
	}
	// And a second answer never replaces the first.
	if err := s.RecordUpstreamID(ctx, testExistingProject(t, s, oldName), 1); !errors.Is(err, ErrProjectIdentityConflict) {
		t.Fatalf("upstream identity rebind: %v", err)
	}
	if names := projectNames(t, s); !reflect.DeepEqual(names, map[string]int64{oldName: repoID, newName: 0}) {
		t.Fatalf("projects = %v", names)
	}
}

// The operator said Move while one node was away. Its part is owed across a
// restart of the hub, and pressing Move again changes nothing already made.
// Forgetting the node finishes the move.
func TestAnOwedPartSurvivesAndAForgottenNodeFinishesIt(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	path := freshDatabase(t)
	s := openAt(t, path)
	node := enrol(t, s, "laptop").Node.ID
	away := enrol(t, s, "away").Node.ID
	moveTopic(t, s, "tpc_old", node, oldName)
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, oldName), newName, repoID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MoveProject(ctx, testMove(t, s, oldName), []string{node, away}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProjectMoveNode(ctx, testMove(t, s, oldName), node, MoveOriginAbsent); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = openAt(t, path)
	owed, err := s.OwedProjectMoves(ctx, away)
	if err != nil || len(owed) != 1 {
		t.Fatalf("owed after a restart = %+v, err %v", owed, err)
	}
	again, err := s.MoveProject(ctx, testMove(t, s, oldName), []string{node, away}, nil)
	if err != nil {
		t.Fatalf("move again: %v", err)
	}
	outcomes := map[string]string{}
	for _, part := range again.Nodes {
		outcomes[part.NodeID] = part.Outcome
	}
	if !reflect.DeepEqual(outcomes, map[string]string{node: MoveOriginAbsent, away: ""}) {
		t.Fatalf("parts after a second Move = %v", outcomes)
	}

	if _, err := s.ForgetNode(ctx, away); err != nil {
		t.Fatal(err)
	}
	if moves, err := s.ProjectMoves(ctx); err != nil || len(moves) != 0 {
		t.Fatalf("moves after forgetting the owing node = %+v, err %v", moves, err)
	}
}

// A found move whose old project has gone is nothing to move, and one that was
// never found cannot be made.
func TestOnlyAFoundMoveOfAKeptProjectIsMade(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, _ := open(t)
	if _, err := s.MoveProject(ctx, testMove(t, s, oldName), nil, nil); !errors.Is(err, ErrUnknownProjectMove) {
		t.Fatalf("move of nothing = %v", err)
	}
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, oldName), newName, repoID); err != nil {
		t.Fatal(err)
	}
	if moves, err := s.ProjectMoves(ctx); err != nil || len(moves) != 0 {
		t.Fatalf("moves of no project = %+v, err %v", moves, err)
	}
	if _, err := s.MoveProject(ctx, testMove(t, s, oldName), nil, nil); !errors.Is(err, ErrUnknownProjectMove) {
		t.Fatalf("move of a gone project = %v", err)
	}
}

// A repository moved twice while a node was away: the node is owed both moves
// in the order they were made, so each starts from the name the last left.
func TestOwedMovesComeInTheOrderTheyWereMade(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, at := open(t)
	away := enrol(t, s, "away").Node.ID
	moveTopic(t, s, "tpc_z", away, "zeta/x")
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, "zeta/x"), "alpha/x", repoID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MoveProject(ctx, testMove(t, s, "zeta/x"), []string{away}, nil); err != nil {
		t.Fatal(err)
	}
	*at = at.Add(time.Minute)
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, "alpha/x"), "beta/x", repoID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MoveProject(ctx, testMove(t, s, "alpha/x"), []string{away}, nil); err != nil {
		t.Fatal(err)
	}

	owed, err := s.OwedProjectMoves(ctx, away)
	if err != nil || len(owed) != 2 || owed[0].From != "zeta/x" || owed[1].From != "alpha/x" {
		t.Fatalf("owed = %+v, err %v", owed, err)
	}
}

// A third project already holding GitHub's id is refused, not failed, whether
// the new name is a project yet or not.
func TestAMoveWhileAThirdProjectHoldsTheIDIsRefused(t *testing.T) {
	t.Parallel()

	for _, merging := range []bool{false, true} {
		ctx := t.Context()
		s, _ := open(t)
		node := enrol(t, s, "laptop").Node.ID
		moveTopic(t, s, "tpc_a", node, "acme/a")
		moveTopic(t, s, "tpc_c", node, "acme/c")
		if merging {
			moveTopic(t, s, "tpc_b", node, "acme/b")
		}
		if err := s.RecordUpstreamID(ctx, testExistingProject(t, s, "acme/c"), repoID); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordProjectMove(ctx, testExistingProject(t, s, "acme/a"), "acme/b", repoID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.MoveProject(ctx, testMove(t, s, "acme/a"), []string{node}, nil); !errors.Is(err, ErrProjectMoveRefused) {
			t.Fatalf("merging %v: move = %v, want held", merging, err)
		}
		if repo := topicRepo(t, s, "tpc_a"); repo != "acme/a" {
			t.Fatalf("merging %v: the refused move moved the topic to %q", merging, repo)
		}
	}
}

// A node that left its checkout of the old repository alone keeps the move on
// screen, and is asked again, until it answers moved.
func TestAKeptPartKeepsTheMoveOpen(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, _ := open(t)
	node := enrol(t, s, "laptop").Node.ID
	moveTopic(t, s, "tpc_old", node, oldName)
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, oldName), newName, repoID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MoveProject(ctx, testMove(t, s, oldName), []string{node}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProjectMoveNode(ctx, testMove(t, s, oldName), node, MoveOriginKept); err != nil {
		t.Fatal(err)
	}
	moves, err := s.ProjectMoves(ctx)
	if err != nil || len(moves) != 1 || moves[0].Nodes[0].Outcome != MoveOriginKept {
		t.Fatalf("moves with a kept part = %+v, err %v", moves, err)
	}
	if owed, err := s.OwedProjectMoves(ctx, node); err != nil || len(owed) != 1 {
		t.Fatalf("owed = %+v, err %v", owed, err)
	}
	if err := s.RecordProjectMoveNode(ctx, testMove(t, s, oldName), node, MoveOriginMoved); err != nil {
		t.Fatal(err)
	}
	if moves, err := s.ProjectMoves(ctx); err != nil || len(moves) != 0 {
		t.Fatalf("moves after the node moved = %+v, err %v", moves, err)
	}
}

// A move is only recorded for a name that is still a project — one finished
// meanwhile does not come back — and never for a difference in case alone.
func TestAMoveIsRecordedOnlyForAKeptProjectAndARealRename(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, _ := open(t)
	node := enrol(t, s, "laptop").Node.ID
	moveTopic(t, s, "tpc_old", node, oldName)
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, oldName), newName, repoID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MoveProject(ctx, testMove(t, s, oldName), nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, oldName), newName, repoID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, newName), strings.ToUpper(newName), repoID); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := s.writer.QueryRowContext(ctx, "SELECT COUNT(*) FROM project_moves").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("project_moves holds %d rows, err %v", rows, err)
	}
}

// A project already under the new name in another case is the one the move
// lands on, in its own spelling: no second project beside it.
func TestAMoveLandsOnTheNewNameInAnyCase(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, _ := open(t)
	node := enrol(t, s, "laptop").Node.ID
	const variant = "newco/Build-Runners"
	moveTopic(t, s, "tpc_old", node, oldName)
	moveTopic(t, s, "tpc_variant", node, variant)
	if err := s.RecordProjectMove(ctx, testExistingProject(t, s, oldName), newName, repoID); err != nil {
		t.Fatal(err)
	}
	moved, err := s.MoveProject(ctx, testMove(t, s, oldName), []string{node}, nil)
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if moved.To != variant {
		t.Fatalf("moved to %q", moved.To)
	}
	if names := projectNames(t, s); !reflect.DeepEqual(names, map[string]int64{variant: repoID}) {
		t.Fatalf("projects = %v", names)
	}
	if repo := topicRepo(t, s, "tpc_old"); repo != variant {
		t.Fatalf("the old topic is about %q", repo)
	}
}
