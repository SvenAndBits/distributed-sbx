package api

import (
	"path"
	"strings"
)

// defaultName is what to call a topic nobody has named, from what is known when
// it is made: the repository it is about, or the directory its work starts in.
//
// The repository first, because that is what the operator picked in the dialog
// and the owner in front of it is how GitHub disambiguates rather than anything
// about the work. The directory otherwise — a topic about no project has one,
// and it is the most specific true thing there is at that moment.
func defaultName(repo, dir string) string {
	if _, name, found := strings.Cut(repo, "/"); found && name != "" {
		return name
	}
	if repo != "" {
		return repo
	}

	// Only "." has to be guarded: Base answers that for an empty path and for
	// one that is nothing but slashes, which is what the trim leaves behind.
	if name := path.Base(strings.TrimRight(dir, "/")); name != "." {
		return name
	}

	return "untitled"
}
