package store

import (
	"slices"
	"testing"
)

func TestSavedProjectsRetainOnlyOperatorStateNotDiscovery(t *testing.T) {
	t.Parallel()
	hub, _ := open(t)
	ctx := t.Context()
	discovered := testProject(t, hub, "acme/discovered")
	iconProject := testProject(t, hub, "acme/icon")
	favoriteProject := testProject(t, hub, "acme/favorite")
	if ids, err := hub.SavedProjectIDs(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("catalog-only identities retained: %v, %v", ids, err)
	}
	if _, err := hub.SetProjectIcon(ctx, iconProject, "data:image/png;base64,AA=="); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.SetProjectFavorite(ctx, favoriteProject); err != nil {
		t.Fatal(err)
	}
	ids, err := hub.SavedProjectIDs(ctx)
	want := []int64{iconProject, favoriteProject}
	slices.Sort(want)
	if err != nil || !slices.Equal(ids, want) || slices.Contains(ids, discovered) {
		t.Fatalf("saved identities = %v, %v; want %v", ids, err, want)
	}
	if err := hub.ClearProjectFavorite(ctx, favoriteProject); err != nil {
		t.Fatal(err)
	}
	ids, err = hub.SavedProjectIDs(ctx)
	if err != nil || slices.Contains(ids, favoriteProject) || !slices.Contains(ids, iconProject) {
		t.Fatalf("retained state after removing favorite = %v, %v", ids, err)
	}
}
