package store

import (
	"testing"
	"time"
)

// The operator's name travels with the node and survives what the machine says
// about itself, and clearing it puts the machine's own name back.
func TestANodeKeepsTheOperatorsNameAcrossAReconnect(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	hub, at := open(t)
	first := enrol(t, hub, "build-box-07.eu-west-1.internal")

	if first.Node.ShownName() != "build-box-07.eu-west-1.internal" {
		t.Fatalf("shown name = %q, want the machine's own", first.Node.ShownName())
	}

	renamed, err := hub.RenameNode(ctx, first.Node.ID, "bench")
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	if !renamed {
		t.Fatal("renaming an enrolled node reported no change")
	}

	// The machine re-describes itself on every connection, reporting the same
	// hostname; the operator's name is the hub's and is not overwritten by it.
	*at = epoch.Add(time.Hour)
	second, err := hub.Enroll(ctx, first.Credential, describe("build-box-07.eu-west-1.internal"))
	if err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	if second.Node.Name != "build-box-07.eu-west-1.internal" {
		t.Fatalf("machine name = %q, want the hostname it reported", second.Node.Name)
	}
	if second.Node.DisplayName != "bench" || second.Node.ShownName() != "bench" {
		t.Fatalf("display name = %q, shown = %q, want %q", second.Node.DisplayName, second.Node.ShownName(), "bench")
	}

	// An empty name is the operator taking theirs back, not a name of nothing.
	if _, err := hub.RenameNode(ctx, first.Node.ID, ""); err != nil {
		t.Fatalf("clear the name: %v", err)
	}
	stored, err := hub.Node(ctx, first.Node.ID)
	if err != nil {
		t.Fatalf("read node: %v", err)
	}
	if stored.DisplayName != "" || stored.ShownName() != "build-box-07.eu-west-1.internal" {
		t.Fatalf("after clearing: display = %q, shown = %q", stored.DisplayName, stored.ShownName())
	}
}

// A machine the hub has never heard of has nothing to rename, and saying so is
// the caller's to do rather than a failure to swallow.
func TestRenamingAnUnknownNodeChangesNothing(t *testing.T) {
	t.Parallel()

	hub, _ := open(t)

	renamed, err := hub.RenameNode(t.Context(), "node_missing", "bench")
	if err != nil {
		t.Fatalf("rename an unknown node: %v", err)
	}
	if renamed {
		t.Fatal("renaming an unknown node reported a change")
	}
}

// The picture: set, listed, cleared, and kept to its own machine.
func TestANodesIconIsSetListedAndCleared(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	hub, _ := open(t)
	first := enrol(t, hub, "laptop")
	second := enrol(t, hub, "desktop")

	if icons, err := hub.NodeIcons(ctx); err != nil || len(icons) != 0 {
		t.Fatalf("icons before any were set = %+v, %v", icons, err)
	}

	const picture = "data:image/svg+xml;base64,PHN2Zy8+"
	stored, err := hub.SetNodeIcon(ctx, first.Node.ID, picture)
	if err != nil {
		t.Fatalf("set icon: %v", err)
	}
	if stored.NodeID != first.Node.ID || stored.Icon != picture || stored.UpdatedAt == "" {
		t.Fatalf("stored = %+v", stored)
	}

	if _, err := hub.SetNodeIcon(ctx, second.Node.ID, picture); err != nil {
		t.Fatalf("set the second icon: %v", err)
	}

	// Both are listed, one row each.
	icons, err := hub.NodeIcons(ctx)
	if err != nil {
		t.Fatalf("list icons: %v", err)
	}
	byNode := func(icons []NodeIcon) map[string]string {
		held := map[string]string{}
		for _, icon := range icons {
			held[icon.NodeID] = icon.Icon
		}

		return held
	}
	if len(icons) != 2 || byNode(icons)[first.Node.ID] != picture || byNode(icons)[second.Node.ID] != picture {
		t.Fatalf("listed = %+v", icons)
	}

	// Setting again replaces rather than adding a row.
	replacement := "data:image/svg+xml;base64,PHN2ZyB4bWxucz0iIi8+"
	if _, err := hub.SetNodeIcon(ctx, first.Node.ID, replacement); err != nil {
		t.Fatalf("replace icon: %v", err)
	}
	if icons, err = hub.NodeIcons(ctx); err != nil || len(icons) != 2 || byNode(icons)[first.Node.ID] != replacement {
		t.Fatalf("after replacing = %+v, %v", icons, err)
	}

	if err := hub.ClearNodeIcon(ctx, first.Node.ID); err != nil {
		t.Fatalf("clear icon: %v", err)
	}
	if icons, err = hub.NodeIcons(ctx); err != nil || len(icons) != 1 || icons[0].NodeID != second.Node.ID {
		t.Fatalf("after clearing = %+v, %v", icons, err)
	}

	// Clearing one it does not have is what a second tab does, not an error.
	if err := hub.ClearNodeIcon(ctx, first.Node.ID); err != nil {
		t.Fatalf("clear a cleared icon: %v", err)
	}
}

// An icon belongs to a machine's row, so forgetting the machine takes it — and
// a picture cannot be written against one the hub does not have.
func TestForgettingANodeTakesItsIcon(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	hub, _ := open(t)
	node := enrol(t, hub, "laptop")

	if _, err := hub.SetNodeIcon(ctx, node.Node.ID, "data:image/svg+xml;base64,PHN2Zy8+"); err != nil {
		t.Fatalf("set icon: %v", err)
	}

	if _, err := hub.ForgetNode(ctx, node.Node.ID); err != nil {
		t.Fatalf("forget: %v", err)
	}
	if icons, err := hub.NodeIcons(ctx); err != nil || len(icons) != 0 {
		t.Fatalf("icons after forgetting = %+v, %v", icons, err)
	}

	// The row is a foreign key, so a picture cannot be written against a node
	// the hub no longer has.
	if _, err := hub.SetNodeIcon(ctx, node.Node.ID, "data:image/svg+xml;base64,PHN2Zy8+"); err == nil {
		t.Fatal("an icon was written against a node the hub does not have")
	}
}
