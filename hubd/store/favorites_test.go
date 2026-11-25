package store

import (
	"testing"
	"time"
)

// The whole of the fact: marked, listed, unmarked.
func TestAProjectIsFavouritedAndThenUnfavourited(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	hub, _ := open(t)

	marked, err := hub.SetProjectFavorite(ctx, testProject(t, hub, "Oldco/distributed"))
	if err != nil {
		t.Fatalf("favourite: %v", err)
	}
	if marked.Repo != "Oldco/distributed" || marked.CreatedAt == "" {
		t.Fatalf("marked = %+v", marked)
	}

	if _, err := hub.SetProjectFavorite(ctx, testProject(t, hub, "Oldco/demo")); err != nil {
		t.Fatalf("favourite a second project: %v", err)
	}

	listed, err := hub.ProjectFavorites(ctx)
	if err != nil {
		t.Fatalf("list favourites: %v", err)
	}
	// By name, so the order is the hub's and not the order they were clicked.
	if len(listed) != 2 || listed[0].Repo != "Oldco/demo" || listed[1].Repo != "Oldco/distributed" {
		t.Fatalf("listed = %+v", listed)
	}

	if err := hub.ClearProjectFavorite(ctx, testProject(t, hub, "Oldco/demo")); err != nil {
		t.Fatalf("unfavourite: %v", err)
	}

	if listed, err = hub.ProjectFavorites(ctx); err != nil {
		t.Fatalf("list favourites after clear: %v", err)
	}
	if len(listed) != 1 || listed[0].Repo != "Oldco/distributed" {
		t.Fatalf("listed after clear = %+v", listed)
	}
}

// A second tab clicking the same star does not move the project: the mark it
// already has is what comes back, timestamp and all.
func TestFavouritingTwiceKeepsTheFirstMark(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	hub, at := open(t)

	first, err := hub.SetProjectFavorite(ctx, testProject(t, hub, "Oldco/distributed"))
	if err != nil {
		t.Fatalf("favourite: %v", err)
	}
	if first.CreatedAt != Stamp(*at) {
		t.Fatalf("first mark = %+v, want stamped now", first)
	}

	// Moved on, so a second mark that re-stamped the row would be visible.
	*at = at.Add(time.Hour)

	again, err := hub.SetProjectFavorite(ctx, testProject(t, hub, "Oldco/distributed"))
	if err != nil {
		t.Fatalf("favourite again: %v", err)
	}
	if again != first {
		t.Fatalf("second mark = %+v, want %+v", again, first)
	}

	listed, err := hub.ProjectFavorites(ctx)
	if err != nil {
		t.Fatalf("list favourites: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("listed = %+v, want one row", listed)
	}
}

// Unmarking one that was never marked is what a second tab does.
func TestUnfavouritingSomethingThatIsNotAFavouriteIsFine(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	hub, _ := open(t)

	if err := hub.ClearProjectFavorite(ctx, testProject(t, hub, "Oldco/distributed")); err != nil {
		t.Fatalf("unfavourite an unmarked project: %v", err)
	}
}
