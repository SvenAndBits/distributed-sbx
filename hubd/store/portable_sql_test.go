package store

import (
	"fmt"
	"slices"
	"testing"
)

// The listings below order or select by rowid, which breaks ties between rows
// with the same timestamp in insertion order. Each test inserts rows that share
// their timestamp — the store's clock is frozen — under ids whose sort order is
// the reverse of their insertion order, so only insertion order can explain
// the result.

// insertionOrder is the ids, in the order the tests insert them.
var insertionOrder = []string{"c", "b", "a"}

func seed(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	if _, err := s.writer.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("seed %q: %v", query, err)
	}
}

func idsOf[T any](items []T, id func(T) string) []string {
	ids := []string{}
	for _, item := range items {
		ids = append(ids, id(item))
	}
	return ids
}

func wantOrder(t *testing.T, listing string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %v, want %v", listing, got, want)
	}
}

func TestTopicListingsKeepInsertionOrder(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	node := enrol(t, s, "node").Node.ID
	for _, id := range insertionOrder {
		createUserTopic(t, s, node, id)
	}
	topics, err := s.Topics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantOrder(t, "Topics", idsOf(topics, func(topic Topic) string { return topic.ID }), insertionOrder)

	for _, id := range insertionOrder {
		seed(t, s, "INSERT INTO checkout_reads (topic_id, operation_id, node_id) VALUES (?, ?, ?)", id, "op_"+id, node)
	}
	releases, err := s.PendingCheckoutReadReleases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantOrder(t, "PendingCheckoutReadReleases", idsOf(releases, func(r CheckoutReadRelease) string { return r.OperationID[len("op_"):] }), insertionOrder)
}

func TestForgetBacklogKeepsInsertionOrder(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	for _, id := range insertionOrder {
		seed(t, s, "INSERT INTO forgotten_topics (topic_id, node_id, manifest, created_at) VALUES (?, 'nod_1', '{}', ?)", id, s.stamp())
	}
	pending, err := s.PendingForgets(t.Context(), s.now())
	if err != nil {
		t.Fatal(err)
	}
	wantOrder(t, "PendingForgets", idsOf(pending, func(f Forget) string { return f.TopicID }), insertionOrder)
	unfinished, err := s.UnfinishedForgets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantOrder(t, "UnfinishedForgets", idsOf(unfinished, func(f Forget) string { return f.TopicID }), insertionOrder)
}

func TestNodeAndTokenListingsKeepInsertionOrder(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	var enrolled []string
	for range 3 {
		enrolled = append(enrolled, enrol(t, s, "node").Node.ID)
	}
	nodes, err := s.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantOrder(t, "ListNodes", idsOf(nodes, func(n Node) string { return n.ID }), enrolled)

	// The tokens enrol exhausted above are listed too; these are told apart
	// by their allowance.
	for uses := 7; uses <= 9; uses++ {
		if _, err := s.CreateEnrollmentToken(ctx, TokenGrant{Uses: uses}); err != nil {
			t.Fatal(err)
		}
	}
	tokens, err := s.ListEnrollmentTokens(ctx)
	if err != nil {
		t.Fatal(err)
	}
	allowances := idsOf(tokens[:3], func(token EnrollmentToken) string { return fmt.Sprint(token.UsesAllowed) })
	wantOrder(t, "ListEnrollmentTokens, newest first", allowances, []string{"9", "8", "7"})
}

// The golden registry approval is the guest approval inserted last.
func TestGoldenRegistryApprovalIsTheNewestInserted(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	selection := vaultSelection()
	selection.Registries[0].Guest = true
	for _, id := range []string{"tpc_b", "tpc_a"} {
		vaultTopic(t, s, id)
		replaceVault(t, s, id, 0, selection)
	}
	chosen, err := s.ResolveGoldenRegistryVaultGrant(ctx, "nod_1", testProject(t, s, "owner/vault"), "us-docker.pkg.dev")
	if err != nil {
		t.Fatal(err)
	}
	if chosen.TopicID != "tpc_a" {
		t.Fatalf("golden approval from %s, want tpc_a, whose approval was inserted last", chosen.TopicID)
	}
}

// The store compares nullable columns with IS NOT DISTINCT FROM, which SQLite
// accepts since 3.39 and treats as IS: NULL matches NULL, and a value matches
// only itself.
func TestSQLiteComparesWithIsNotDistinctFrom(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	var nulls, equal, unequal bool
	if err := s.readers.QueryRowContext(t.Context(),
		"SELECT NULL IS NOT DISTINCT FROM ?, 7 IS NOT DISTINCT FROM ?, 7 IS NOT DISTINCT FROM ?", nil, 7, nil,
	).Scan(&nulls, &equal, &unequal); err != nil {
		t.Fatal(err)
	}
	if !nulls || !equal || unequal {
		t.Fatalf("NULL to NULL %v, 7 to 7 %v, 7 to NULL %v; want true, true, false", nulls, equal, unequal)
	}
}
