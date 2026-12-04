package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/internal/testdb"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// testCipher is a column cipher under a fixed DEK, so store tests exercise the
// real encryption path rather than a nil cipher. The key is a constant: these
// tests never persist across a run, and a fixed key keeps the helper cheap.
func testCipher(t *testing.T) *crypt.Cipher {
	t.Helper()

	dek := make([]byte, crypt.DEKSize)
	for i := range dek {
		dek[i] = byte(i)
	}
	c, err := crypt.NewCipher(dek)
	if err != nil {
		t.Fatalf("build test cipher: %v", err)
	}

	return c
}

// epoch is where every test's clock starts. Fixed, so a test that asserts on a
// timestamp asserts on a value rather than on a window.
var epoch = time.Date(2026, time.July, 29, 12, 0, 0, 0, time.UTC)

func testDescriptor(namespace string) *projectidentity.Descriptor {
	if namespace == "" {
		return nil
	}
	return &projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://github.com", Namespace: namespace}
}

func testProject(t *testing.T, s *Store, namespace string) int64 {
	t.Helper()
	if namespace == "" {
		return 0
	}
	p, err := s.ResolveProject(t.Context(), *testDescriptor(namespace))
	if err != nil {
		t.Fatal(err)
	}
	return p.ProjectID
}

func testMove(t *testing.T, s *Store, namespace string) int64 {
	t.Helper()
	moves, err := s.ProjectMoves(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range moves {
		if m.From == namespace {
			return m.ID
		}
	}
	return 0
}

func testExistingProject(t *testing.T, s *Store, namespace string) int64 {
	t.Helper()
	projects, err := s.Projects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range projects {
		if p.Provider == projectidentity.GitHub && p.Instance == "https://github.com" && p.Namespace == namespace {
			return p.ProjectID
		}
	}
	return 0
}

func openAt(t *testing.T, path string) *Store {
	t.Helper()

	return openWith(t, path, testTransactionConfig())
}

// openWith opens a store with the given transaction helper configuration.
func openWith(t *testing.T, path string, transactions transactionConfig) *Store {
	t.Helper()

	store, err := openWithTransactions(
		t.Context(), path, testCipher(t), time.Now, DefaultFleetApprovalLifetime, transactions,
	)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = store.Close() })

	return store
}

// openTest is Open with the run-twice switch on. Store tests call it, never
// Open, so that every write body in the suite runs twice
// (TestStoreTestsOpenWithTheRunTwiceSwitch).
func openTest(ctx context.Context, path string, cipher *crypt.Cipher, fleetApprovalLifetime time.Duration) (*Store, error) {
	return openTestWithClock(ctx, path, cipher, time.Now, fleetApprovalLifetime)
}

// openTestWithClock is OpenWithClock with the run-twice switch on.
func openTestWithClock(
	ctx context.Context, path string, cipher *crypt.Cipher, now func() time.Time,
	fleetApprovalLifetime time.Duration,
) (*Store, error) {
	return openWithTransactions(ctx, path, cipher, now, fleetApprovalLifetime, testTransactionConfig())
}

// testTransactionConfig runs every write body the store tests reach through
// the helpers twice, rolling the first run back.
func testTransactionConfig() transactionConfig {
	config := defaultTransactionConfig()
	config.repeat = true
	return config
}

// Ordinary store tests start at the current schema. openAt remains the real
// migration path for fresh-open and reopen tests.
var freshDatabase = testdb.Template(func(ctx context.Context, path string) error {
	db, err := openTest(ctx, path, nil, DefaultFleetApprovalLifetime)
	if err != nil {
		return err
	}
	return db.Close()
})

// open gives a store on an independent real file with a clock the test can move.
func open(t *testing.T) (*Store, *time.Time) {
	t.Helper()

	store := openAt(t, freshDatabase(t))
	at := epoch
	store.now = func() time.Time { return at }

	return store, &at
}

func TestSaveGithubFailsWithoutADEK(t *testing.T) {
	t.Parallel()

	store, err := openTest(t.Context(), freshDatabase(t), nil, DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatalf("open without a DEK: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.SaveGithub(t.Context(), 0, GithubPAT, "ghp_x", "an-operator", ""); !errors.Is(err, ErrSecretsUnavailable) {
		t.Fatalf("LinkGithub = %v, want ErrSecretsUnavailable", err)
	}
}

func describe(name string) protocol.EnrollRequest {
	return protocol.EnrollRequest{
		Name:        name,
		Platform:    "linux/amd64",
		Version:     "1.0.0",
		ProjectDir:  "/home/agent/projects",
		CanCheckout: true,
		Token:       "node-api-token",
	}
}

// enrol issues a token and takes it, which is what every test that needs a node
// on the books starts with.
func enrol(t *testing.T, store *Store, name string) Enrollment {
	t.Helper()

	ctx := t.Context()

	issued, err := store.CreateEnrollmentToken(ctx, TokenGrant{})
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}

	enrollment, err := store.Enroll(ctx, issued.Token, describe(name))
	if err != nil {
		t.Fatalf("enrol %s: %v", name, err)
	}

	return enrollment
}

// enrolFixtureNode keeps the fixed node identity used by lifecycle fixtures while
// providing the real enrollment metadata required by archive capture attempts.
func enrolFixtureNode(t *testing.T, s *Store, nodeID string) {
	t.Helper()
	enrollment := enrol(t, s, nodeID)
	if _, err := s.writer.ExecContext(t.Context(), "UPDATE nodes SET id = ? WHERE id = ?", nodeID, enrollment.Node.ID); err != nil {
		t.Fatalf("set fixture node identity: %v", err)
	}
}

func TestTimestampsMatchWhatJavaScriptWrote(t *testing.T) {
	t.Parallel()

	// Not a format the Go standard library names: it is what Date.toISOString
	// produces, because that is what is in the columns already.
	if got := Stamp(epoch); got != "2026-07-29T12:00:00.000Z" {
		t.Fatalf("stamp = %q, want %q", got, "2026-07-29T12:00:00.000Z")
	}
}

func TestEnrollmentTokenMintsANode(t *testing.T) {
	t.Parallel()

	store, _ := open(t)
	enrollment := enrol(t, store, "laptop")

	if !strings.HasPrefix(enrollment.Node.ID, nodePrefix) {
		t.Fatalf("node id = %q, want the %q prefix", enrollment.Node.ID, nodePrefix)
	}
	if !strings.HasPrefix(enrollment.Credential, credentialPrefix) {
		t.Fatalf("credential = %q, want the %q prefix", enrollment.Credential, credentialPrefix)
	}
	if enrollment.Node.Name != "laptop" {
		t.Fatalf("name = %q, want %q", enrollment.Node.Name, "laptop")
	}
	if enrollment.Node.EnrolledAt != Stamp(epoch) {
		t.Fatalf("enrolledAt = %q, want %q", enrollment.Node.EnrolledAt, Stamp(epoch))
	}
}

// The plaintext credential is never stored, so a database read cannot hand back
// something a node could reconnect with.
func TestCredentialIsStoredOnlyAsAHash(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	store, _ := open(t)
	enrollment := enrol(t, store, "laptop")

	var stored string
	if err := store.writer.QueryRowContext(
		ctx,
		"SELECT credential_hash FROM nodes WHERE id = ?", enrollment.Node.ID,
	).Scan(&stored); err != nil {
		t.Fatalf("read credential hash: %v", err)
	}

	if stored == enrollment.Credential {
		t.Fatal("the credential is in the database as plaintext")
	}
	if stored != hash(enrollment.Credential) {
		t.Fatalf("credential_hash = %q, want the SHA-256 of the credential", stored)
	}
}

func TestCredentialReconnectsAsTheSameNode(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	store, at := open(t)
	first := enrol(t, store, "laptop")

	*at = epoch.Add(time.Hour)
	description := describe("laptop-renamed")
	description.CanCheckout = false

	second, err := store.Enroll(ctx, first.Credential, description)
	if err != nil {
		t.Fatalf("reconnect: %v", err)
	}

	if second.Node.ID != first.Node.ID {
		t.Fatalf("node id = %q, want the same node %q", second.Node.ID, first.Node.ID)
	}
	if second.Credential != first.Credential {
		t.Fatal("reconnecting issued a new credential")
	}

	// A node re-describes itself on every connection: what it can check out is
	// a property of the running daemon, not of the record.
	if second.Node.Name != "laptop-renamed" {
		t.Fatalf("name = %q, want the name it reported now", second.Node.Name)
	}
	if second.Node.CanCheckout {
		t.Fatal("canCheckout stayed true after the node said it could no longer check out")
	}
	if second.Node.EnrolledAt != first.Node.EnrolledAt {
		t.Fatal("reconnecting moved enrolledAt")
	}
	if second.Node.LastSeenAt != Stamp(epoch.Add(time.Hour)) {
		t.Fatalf("lastSeenAt = %q, want the time of the reconnection", second.Node.LastSeenAt)
	}

	// And it is written, not just returned.
	stored, err := store.Node(ctx, first.Node.ID)
	if err != nil {
		t.Fatalf("read node: %v", err)
	}
	if stored.Name != "laptop-renamed" {
		t.Fatalf("stored name = %q, want %q", stored.Name, "laptop-renamed")
	}
}

func TestRecordInventoryKeepsSandboxDirectories(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	hub, _ := open(t)
	node := enrol(t, hub, "laptop").Node
	logs := "/var/lib/distributed/.distributed/data/logs"
	diagnostics := "/var/lib/distributed/.distributed/data/instrumentation"

	if err := hub.RecordInventory(ctx, node.ID, true, logs, diagnostics); err != nil {
		t.Fatalf("record inventory: %v", err)
	}
	stored, err := hub.Node(ctx, node.ID)
	if err != nil {
		t.Fatalf("read node: %v", err)
	}
	if stored.SandboxLogRoot != logs {
		t.Fatalf("sandbox log root = %q, want %q", stored.SandboxLogRoot, logs)
	}
	if stored.SandboxDiagnosticsRoot != diagnostics {
		t.Fatalf("sandbox diagnostics root = %q, want %q", stored.SandboxDiagnosticsRoot, diagnostics)
	}
}

func TestEnrollmentIsRefused(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		// secret is what the node presents, given the token just issued.
		secret func(issued IssuedToken) string
		// before moves the clock, or spends the token, first.
		before func(ctx context.Context, t *testing.T, store *Store, at *time.Time, issued IssuedToken)
		// description overrides what the node says about itself.
		description *protocol.EnrollRequest
	}{
		{
			name:   "a secret with no prefix the hub knows",
			secret: func(IssuedToken) string { return "hello" },
		},
		{
			name:   "a token that was never issued",
			secret: func(IssuedToken) string { return tokenPrefix + "00" },
		},
		{
			name:   "a credential that was never issued",
			secret: func(IssuedToken) string { return credentialPrefix + "00" },
		},
		{
			name:   "a token that has expired",
			secret: func(issued IssuedToken) string { return issued.Token },
			before: func(_ context.Context, _ *testing.T, _ *Store, at *time.Time, _ IssuedToken) {
				*at = epoch.Add(DefaultTokenLifetime)
			},
		},
		{
			name:   "a token that is spent",
			secret: func(issued IssuedToken) string { return issued.Token },
			before: func(ctx context.Context, t *testing.T, store *Store, _ *time.Time, issued IssuedToken) {
				t.Helper()
				if _, err := store.Enroll(ctx, issued.Token, describe("first")); err != nil {
					t.Fatalf("spend the token: %v", err)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()

			store, at := open(t)
			issued, err := store.CreateEnrollmentToken(ctx, TokenGrant{})
			if err != nil {
				t.Fatalf("issue token: %v", err)
			}
			if test.before != nil {
				test.before(ctx, t, store, at, issued)
			}

			description := describe("laptop")
			if test.description != nil {
				description = *test.description
			}

			if _, err := store.Enroll(ctx, test.secret(issued), description); !errors.Is(err, ErrEnroll) {
				t.Fatalf("error = %v, want one wrapping ErrEnroll", err)
			}
		})
	}
}

// One token deliberately enrols a fleet: the operator asks for five, and five
// nodes come up with one secret. The sixth does not.
func TestAMultiUseTokenEnrolsExactlyItsAllowance(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	store, _ := open(t)
	issued, err := store.CreateEnrollmentToken(ctx, TokenGrant{Uses: 3})
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}

	for i := range 3 {
		if _, err := store.Enroll(ctx, issued.Token, describe("node")); err != nil {
			t.Fatalf("enrolment %d: %v", i+1, err)
		}
	}

	_, err = store.Enroll(ctx, issued.Token, describe("one too many"))
	if !errors.Is(err, ErrEnroll) {
		t.Fatalf("error = %v, want one wrapping ErrEnroll", err)
	}

	nodes, err := store.ListNodes(ctx)
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	if len(nodes) != 3 {
		t.Fatalf("%d nodes enrolled, want 3", len(nodes))
	}

	tokens, err := store.ListEnrollmentTokens(ctx)
	if err != nil {
		t.Fatalf("list tokens: %v", err)
	}
	if len(tokens) != 1 || tokens[0].Uses != 3 {
		t.Fatalf("token record = %+v, want one showing 3 uses", tokens)
	}
	if tokens[0].LastUsedAt != Stamp(epoch) {
		t.Fatalf("lastUsedAt = %q, want %q", tokens[0].LastUsedAt, Stamp(epoch))
	}
}

func TestATokenIsNeverIssuedOutsideItsBounds(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name  string
		grant TokenGrant
	}{
		{name: "a negative lifetime", grant: TokenGrant{Lifetime: -time.Hour}},
		{name: "a lifetime past the ceiling", grant: TokenGrant{Lifetime: 8 * 24 * time.Hour}},
		{name: "a sub-millisecond lifetime", grant: TokenGrant{Lifetime: time.Microsecond}},
		{name: "negative uses", grant: TokenGrant{Uses: -1}},
		{name: "uses past the ceiling", grant: TokenGrant{Uses: maxTokenUses + 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()

			store, _ := open(t)
			// Refused rather than clamped: an operator who asks for a thousand
			// uses and silently gets a hundred has been told nothing.
			if _, err := store.CreateEnrollmentToken(ctx, test.grant); !errors.Is(err, ErrInvalidGrant) {
				t.Fatalf("error = %v, want one wrapping ErrInvalidGrant", err)
			}
		})
	}
}

func TestListNodesIsOldestFirst(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	store, at := open(t)

	enrol(t, store, "first")
	*at = epoch.Add(time.Minute)
	enrol(t, store, "second")
	*at = epoch.Add(2 * time.Minute)
	enrol(t, store, "third")

	nodes, err := store.ListNodes(ctx)
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}

	names := []string{}
	for _, node := range nodes {
		names = append(names, node.Name)
	}
	if !slices.Equal(names, []string{"first", "second", "third"}) {
		t.Fatalf("order = %v, want oldest first", names)
	}
}

func TestMarkSeen(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	store, at := open(t)
	enrollment := enrol(t, store, "laptop")

	*at = epoch.Add(24 * time.Hour)
	if err := store.MarkSeen(ctx, enrollment.Node.ID); err != nil {
		t.Fatalf("mark seen: %v", err)
	}

	node, err := store.Node(ctx, enrollment.Node.ID)
	if err != nil {
		t.Fatalf("read node: %v", err)
	}
	if node.LastSeenAt != Stamp(epoch.Add(24*time.Hour)) {
		t.Fatalf("lastSeenAt = %q, want the time it was marked", node.LastSeenAt)
	}
}

func TestNodeIsNilWhenTheHubHasNeverHeardOfIt(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	store, _ := open(t)

	node, err := store.Node(ctx, "nod_nobody")
	if err != nil {
		t.Fatalf("read node: %v", err)
	}
	if node != nil {
		t.Fatalf("node = %+v, want nil", node)
	}
}

func TestForgetNodeTakesItsCredentialAndItsTopics(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	store, _ := open(t)
	enrollment := enrol(t, store, "laptop")

	if _, err := createTestTopic(ctx, store, Topic{
		ID: "top_1", NodeID: enrollment.Node.ID, Name: "work on that machine",
	}); err != nil {
		t.Fatalf("create topic: %v", err)
	}

	archived := true
	if _, err := store.SetTopicView(
		ctx,
		enrollment.Node.ID, "top_1", TopicViewPatch{Archived: &archived},
	); err != nil {
		t.Fatalf("archive topic: %v", err)
	}

	forgotten, err := store.ForgetNode(ctx, enrollment.Node.ID)
	if err != nil {
		t.Fatalf("forget node: %v", err)
	}
	if !forgotten {
		t.Fatal("forgetting an enrolled node reported that there was nothing to forget")
	}

	// The daemon on that machine can no longer reconnect.
	_, err = store.Enroll(ctx, enrollment.Credential, describe("laptop"))
	if !errors.Is(err, ErrEnroll) {
		t.Fatalf("error = %v, want a forgotten node to be refused", err)
	}

	views, err := store.TopicViews(ctx)
	if err != nil {
		t.Fatalf("list topic views: %v", err)
	}
	if len(views) != 0 {
		t.Fatalf("views = %v, want the forgotten node's views gone with it", views)
	}

	// And its topics. A node that enrols again is a new node with a new id, so
	// a topic left behind here is one on a machine that does not exist: the
	// overview would never show it, because it only lists topics whose node
	// answered, and nothing could ever delete it either. It would just pile up.
	topics, err := store.Topics(ctx)
	if err != nil {
		t.Fatalf("list topics: %v", err)
	}
	if len(topics) != 0 {
		t.Fatalf("topics = %+v, want the forgotten node's work gone with it", topics)
	}
}

func TestTopicStoppingAndArchivingClearEachOther(t *testing.T) {
	t.Parallel()

	store, _ := open(t)
	ctx := t.Context()
	nodeID := enrol(t, store, "laptop").Node.ID
	if _, err := createTestTopic(ctx, store, Topic{ID: "top_stop", NodeID: nodeID}); err != nil {
		t.Fatalf("create topic: %v", err)
	}
	yes, no := true, false
	view, err := store.SetTopicView(ctx, nodeID, "top_stop", TopicViewPatch{Stopped: &yes})
	if err != nil || !view.Stopped || view.Archived {
		t.Fatalf("stopped view = %+v, err %v", view, err)
	}
	view, err = store.SetTopicView(ctx, nodeID, "top_stop", TopicViewPatch{Archived: &yes})
	if err != nil || !view.Archived || view.Stopped {
		t.Fatalf("archived view = %+v, err %v", view, err)
	}
	view, err = store.SetTopicView(ctx, nodeID, "top_stop", TopicViewPatch{Stopped: &yes})
	if err != nil || view.Archived || !view.Stopped {
		t.Fatalf("stopped again view = %+v, err %v", view, err)
	}
	view, err = store.SetTopicView(ctx, nodeID, "top_stop", TopicViewPatch{Stopped: &no})
	if err != nil || view.Stopped || view.Archived || !view.Reactivated {
		t.Fatalf("started view = %+v, err %v", view, err)
	}
	stored, err := store.TopicView(ctx, nodeID, "top_stop")
	if err != nil || stored.Stopped || stored.Archived {
		t.Fatalf("stored view = %+v, err %v", stored, err)
	}
}

// Forgetting a node takes its errands with it.
//
// There is nobody left to ask and nobody left to tell: the machine this hub
// knew is not one it can reach under any name now. Nothing has to be kept
// afterwards, because a report carrying a topic this hub does not know is
// ignored — the hub owns topics, and it does not take a machine's word for what
// its own list should contain.
func TestForgettingANodeTakesItsErrandsWithIt(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)
	node := enrol(t, store, "laptop").Node.ID

	if _, err := createTestTopic(ctx, store, Topic{
		ID: "top_1", NodeID: node, Name: "charge policy",
	}); err != nil {
		t.Fatalf("create topic: %v", err)
	}
	if _, err := store.ForgetTopic(ctx, "top_1", node); err != nil {
		t.Fatalf("forget topic: %v", err)
	}

	if _, err := store.ForgetNode(ctx, node); err != nil {
		t.Fatalf("forget node: %v", err)
	}

	unfinished, err := store.UnfinishedForgets(ctx)
	if err != nil {
		t.Fatalf("read the backlog: %v", err)
	}
	if len(unfinished) != 0 {
		t.Fatalf("backlog = %+v, want nothing about a machine that is gone", unfinished)
	}
}

func TestTheDeletionBacklogIsRetriedAndThenAbandoned(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)
	node := enrol(t, store, "laptop").Node.ID

	if _, err := createTestTopic(ctx, store, Topic{ID: "top_1", NodeID: node}); err != nil {
		t.Fatalf("create topic: %v", err)
	}
	if _, err := store.ForgetTopic(ctx, "top_1", node); err != nil {
		t.Fatalf("forget topic: %v", err)
	}

	now := time.Now()

	pending, err := store.PendingForgets(ctx, now)
	if err != nil {
		t.Fatalf("read the backlog: %v", err)
	}
	if len(pending) != 1 || pending[0].TopicID != "top_1" || pending[0].NodeID != node {
		t.Fatalf("backlog = %+v, want the errand for that machine", pending)
	}

	// Asked, and then left alone for a while. The drain runs whenever anybody
	// looks at the hub, which is every couple of seconds, and a machine does
	// not need to be asked about a deletion at that pace.
	failed, err := store.FailForget(ctx, "top_1", "node returned HTTP 500", now)
	if err != nil {
		t.Fatalf("record a failure: %v", err)
	}
	if failed.Attempts != 1 || failed.LastError == "" || failed.GaveUp {
		t.Fatalf("errand = %+v, want one failed attempt and no giving up", failed)
	}

	soon, err := store.PendingForgets(ctx, now.Add(-time.Second))
	if err != nil {
		t.Fatalf("read the backlog: %v", err)
	}
	if len(soon) != 0 {
		t.Errorf("backlog = %+v, want the machine left alone for a moment", soon)
	}

	later, err := store.PendingForgets(ctx, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("read the backlog: %v", err)
	}
	if len(later) != 1 {
		t.Errorf("backlog = %+v, want it due again", later)
	}

	// A machine that does as it is told leaves nothing behind: the errand was
	// the whole of the row, and it is done.
	if err := store.SettleForget(ctx, "top_1"); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if _, err := store.Forget(ctx, "top_1"); err == nil {
		t.Error("the errand is still there after the machine ended the work")
	}

	// And a failure that arrives after that does not bring it back. Both are in
	// flight at once whenever a delete and a drain overlap, and asking a machine
	// that has already done as it was told is the sort of thing that never stops
	// once it starts.
	if _, err := store.FailForget(ctx, "top_1", "node returned HTTP 500", now); err == nil {
		t.Error("a late failure recreated an errand that was done")
	}
	if again, err := store.PendingForgets(ctx, now.Add(time.Hour)); err != nil ||
		len(again) != 0 {
		t.Fatalf("backlog = %+v, %v: a finished errand came back", again, err)
	}

	// A second one, which the machine never does.
	if _, err := createTestTopic(ctx, store, Topic{ID: "top_2", NodeID: node}); err != nil {
		t.Fatalf("create topic: %v", err)
	}
	if _, err := store.ForgetTopic(ctx, "top_2", node); err != nil {
		t.Fatalf("forget topic: %v", err)
	}
	partial := &protocol.CleanupAck{
		TopicID: "top_2", OperationID: "clup_top_2", Generation: 3,
		VMs: protocol.CleanupResult{
			Outcome: protocol.CleanupFailed, Code: "remove_failed", Message: "the VM is busy",
			Leftovers: []string{"distributed-topic-top_2-g3"},
		},
	}
	if _, err := store.FailCleanup(ctx, "top_2", "the VM is busy", partial, now); err != nil {
		t.Fatalf("record partial cleanup: %v", err)
	}
	if err := store.AbandonForget(ctx, "top_2"); err != nil {
		t.Fatalf("abandon: %v", err)
	}
	if err := store.AbandonForget(ctx, "top_2"); err != nil {
		t.Fatalf("repeat abandon: %v", err)
	}
	var alertCount int
	if err := store.writer.QueryRowContext(
		ctx, "SELECT COUNT(*) FROM node_alerts WHERE node_id = ? AND topic_id = ?", node, "top_2",
	).Scan(&alertCount); err != nil || alertCount != 1 {
		t.Fatalf("persistent cleanup alerts = %d, err %v", alertCount, err)
	}
	var encodedLeftovers, alertError, triedAt, acknowledgedAt string
	var alertAttempts int
	if err := store.writer.QueryRowContext(ctx, `
		SELECT leftovers, last_error, last_tried_at, attempts, acknowledged_at
		FROM node_alerts WHERE node_id = ? AND topic_id = ?`, node, "top_2").Scan(
		&encodedLeftovers, &alertError, &triedAt, &alertAttempts, &acknowledgedAt,
	); err != nil {
		t.Fatalf("read persistent cleanup alert: %v", err)
	}
	var alertLeftovers protocol.TopicResources
	if err := json.Unmarshal([]byte(encodedLeftovers), &alertLeftovers); err != nil {
		t.Fatalf("decode cleanup alert leftovers: %v", err)
	}
	if !slices.Equal(alertLeftovers.VMs, partial.VMs.Leftovers) || alertError == "" || triedAt == "" ||
		alertAttempts != 1 || acknowledgedAt != "" {
		t.Fatalf("cleanup alert = leftovers %+v error %q tried %q attempts %d acknowledged %q",
			alertLeftovers, alertError, triedAt, alertAttempts, acknowledgedAt)
	}

	// Giving up keeps the row, because the operator has not been told yet: the
	// work may well still be running on that machine. The one that was done is
	// gone, because there is nothing left to say about it.
	unfinished, err := store.UnfinishedForgets(ctx)
	if err != nil {
		t.Fatalf("read the unfinished deletions: %v", err)
	}
	if len(unfinished) != 1 || unfinished[0].TopicID != "top_2" || !unfinished[0].GaveUp {
		t.Fatalf("unfinished = %+v, want only the one the hub gave up on", unfinished)
	}

	// And it is not asked about again, whatever the machine does later.
	if again, err := store.PendingForgets(ctx, now.Add(time.Hour)); err != nil || len(again) != 0 {
		t.Fatalf("backlog = %+v, %v: the hub is still asking", again, err)
	}
	seen, err := store.AcknowledgeForgets(ctx, node)
	if err != nil || seen != 1 {
		t.Fatalf("acknowledge cleanup alert: seen %d err %v", seen, err)
	}
	if err := store.writer.QueryRowContext(
		ctx, "SELECT acknowledged_at FROM node_alerts WHERE node_id = ? AND topic_id = ?", node, "top_2",
	).Scan(&acknowledgedAt); err != nil || acknowledgedAt == "" {
		t.Fatalf("persistent alert acknowledgement = %q, err %v", acknowledgedAt, err)
	}
}

func cleanupMatrixFailure(name string, manifest protocol.TopicResources) *protocol.CleanupAck {
	failed := func(identities []string) protocol.CleanupResult {
		return protocol.CleanupResult{
			Outcome: protocol.CleanupFailed, Code: "remove_failed", Message: "injected cleanup failure",
			Leftovers: slices.Clone(identities),
		}
	}
	switch name {
	case "vms":
		return &protocol.CleanupAck{VMs: failed(manifest.VMs)}
	case "snapshots":
		return &protocol.CleanupAck{Snapshots: failed(manifest.Snapshots)}
	case "prepared":
		return &protocol.CleanupAck{Prepared: failed(manifest.Prepared)}
	case "output":
		return &protocol.CleanupAck{Output: failed(manifest.Output)}
	case "signing":
		return &protocol.CleanupAck{Signing: failed(manifest.Signing)}
	case "sentinels":
		return &protocol.CleanupAck{Sentinels: failed(manifest.Sentinels)}
	case "minted":
		return &protocol.CleanupAck{Minted: failed(manifest.Minted)}
	case "docker working":
		return &protocol.CleanupAck{DockerWorking: failed(manifest.DockerWorking)}
	case "docker volumes":
		return &protocol.CleanupAck{DockerVolumes: failed(manifest.DockerVolumes)}
	case "manager unavailable":
		return &protocol.CleanupAck{VMs: failed(manifest.VMs), Snapshots: failed(manifest.Snapshots)}
	default:
		return nil
	}
}

func cleanupMatrixLeftovers(name string, manifest protocol.TopicResources) protocol.TopicResources {
	switch name {
	case "vms":
		return protocol.TopicResources{VMs: manifest.VMs}
	case "snapshots":
		return protocol.TopicResources{Snapshots: manifest.Snapshots}
	case "prepared":
		return protocol.TopicResources{Prepared: manifest.Prepared}
	case "output":
		return protocol.TopicResources{Output: manifest.Output}
	case "signing":
		return protocol.TopicResources{Signing: manifest.Signing}
	case "sentinels":
		return protocol.TopicResources{Sentinels: manifest.Sentinels}
	case "minted":
		return protocol.TopicResources{Minted: manifest.Minted}
	case "docker working":
		return protocol.TopicResources{DockerWorking: manifest.DockerWorking}
	case "docker volumes":
		return protocol.TopicResources{DockerVolumes: manifest.DockerVolumes}
	case "manager unavailable":
		return protocol.TopicResources{VMs: manifest.VMs, Snapshots: manifest.Snapshots}
	default:
		return manifest
	}
}

func TestCleanupFailureMatrixPersistsTypedNodeAlerts(t *testing.T) {
	for _, name := range []string{
		"vms", "snapshots", "prepared", "output", "signing", "sentinels", "minted",
		"docker working", "docker volumes",
		"unknown inventory", "manager unavailable", "acknowledgement identity",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			database, _ := open(t)
			nodeID := enrol(t, database, "matrix node").Node.ID
			if _, err := database.CreateTopicLifecycle(ctx, Topic{
				ID: "top_matrix", NodeID: nodeID, ProjectID: testProject(t, database, "acme/widgets"), Repo: "acme/widgets", Dir: "/srv/work",
			}, "op_prepare", ExecutionProfile{}); err != nil {
				t.Fatalf("create sandbox lifecycle: %v", err)
			}
			if _, err := database.ForgetTopic(ctx, "top_matrix", nodeID); err != nil {
				t.Fatalf("forget topic: %v", err)
			}
			forget, err := database.Forget(ctx, "top_matrix")
			if err != nil {
				t.Fatalf("read cleanup manifest: %v", err)
			}
			now := time.Now()
			result := cleanupMatrixFailure(name, forget.Manifest)
			if result == nil {
				if _, err := database.FailForget(ctx, "top_matrix", "invalid cleanup acknowledgement", now); err != nil {
					t.Fatalf("record untrusted failure: %v", err)
				}
			} else if _, err := database.FailCleanup(
				ctx, "top_matrix", "cleanup category failed", result, now,
			); err != nil {
				t.Fatalf("record typed failure: %v", err)
			}
			pending, err := database.Forget(ctx, "top_matrix")
			if err != nil || pending.Attempts != 1 || pending.GaveUp {
				t.Fatalf("pending cleanup = %+v, err %v", pending, err)
			}
			if err := database.AbandonForget(ctx, "top_matrix"); err != nil {
				t.Fatalf("abandon cleanup: %v", err)
			}

			var kind, encoded string
			if err := database.writer.QueryRowContext(
				ctx, `
				SELECT kind, leftovers FROM node_alerts WHERE node_id = ? AND topic_id = ?`,
				nodeID, "top_matrix",
			).Scan(&kind, &encoded); err != nil {
				t.Fatalf("read persistent alert: %v", err)
			}
			var leftovers protocol.TopicResources
			if err := json.Unmarshal([]byte(encoded), &leftovers); err != nil {
				t.Fatalf("decode persistent alert: %v", err)
			}
			want := cleanupMatrixLeftovers(name, forget.Manifest)
			if kind != "cleanup_leftovers" || !reflect.DeepEqual(leftovers, want) {
				t.Fatalf("persistent alert = kind %q leftovers %+v, want %+v", kind, leftovers, want)
			}
		})
	}
}

// Two callers cannot run one errand. The deletion asks the machine on its way
// out and the drain asks for everything left, and they overlap whenever a page
// is polling — which is always.
func TestAnErrandIsRunByWhoeverClaimsItFirst(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store, _ := open(t)
	node := enrol(t, store, "laptop").Node.ID

	if _, err := createTestTopic(ctx, store, Topic{ID: "top_1", NodeID: node}); err != nil {
		t.Fatalf("create topic: %v", err)
	}
	if _, err := store.ForgetTopic(ctx, "top_1", node); err != nil {
		t.Fatalf("forget topic: %v", err)
	}

	now := time.Now()
	due := now.Add(-time.Minute)

	first, err := store.ClaimForget(ctx, "top_1", now, due)
	if err != nil || !first {
		t.Fatalf("claim = %v, %v: a fresh errand is nobody's", first, err)
	}

	second, err := store.ClaimForget(ctx, "top_1", now, due)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if second {
		t.Fatal("two callers hold the same errand, and one machine is asked twice")
	}

	// And once it is settled, nobody holds it again.
	if err := store.SettleForget(ctx, "top_1"); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if held, err := store.ClaimForget(ctx, "top_1", now.Add(time.Hour), now); err != nil || held {
		t.Fatalf("claim = %v, %v: a settled errand was taken again", held, err)
	}
}

func createUserTopic(t *testing.T, hub *Store, nodeID, id string) {
	t.Helper()
	if _, err := createTestTopic(t.Context(), hub, Topic{
		ID: id, NodeID: nodeID, Name: id, NameSource: NameUser,
	}); err != nil {
		t.Fatalf("create topic %s: %v", id, err)
	}
}

// createTestTopic records a topic the way every topic is recorded — with its
// lifecycle and initial prepare operation — and answers the stored row.
func createTestTopic(ctx context.Context, s *Store, topic Topic) (Topic, error) {
	created, err := s.CreateTopicLifecycle(ctx, topic, NewID("opn"), ExecutionProfile{})
	if err != nil {
		return Topic{}, err
	}
	found, _, err := s.FindTopic(ctx, created.TopicID)
	return found, err
}

// createTopicRow records a bare topic row without a lifecycle, for tests whose
// subject needs only the topic.
func createTopicRow(t *testing.T, s *Store, topic Topic) {
	t.Helper()
	createVault, _, err := topicCreationVault(topic)
	if err != nil {
		t.Fatal(err)
	}
	if topic.CreatedAt == "" {
		topic.CreatedAt = s.stamp()
	}
	if err := s.write(t.Context(), "createTopicRow", func(tx *sql.Tx) error {
		_, err := insertTopic(t.Context(), tx, topic, createVault)
		return err
	}); err != nil {
		t.Fatalf("seed topic %s: %v", topic.ID, err)
	}
}
