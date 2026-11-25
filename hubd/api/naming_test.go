package api

import "testing"

// What a topic is called before anything has run in it. A topic is made before
// it has anywhere to run, so this is what is knowable at that moment.
func TestWhatANewTopicIsCalled(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		what string
		repo string
		dir  string
		want string
	}{{
		what: "the repository, without the owner",
		repo: "acme/payments-api", dir: "/srv/work/payments-api",
		// The owner is how GitHub disambiguates, not something about the work.
		want: "payments-api",
	}, {
		what: "the directory, for a topic about no project",
		dir:  "/home/operator/scratch",
		want: "scratch",
	}, {
		what: "a trailing slash is not a name",
		dir:  "/home/operator/scratch/",
		want: "scratch",
	}, {
		what: "and somewhere with no name at all says so",
		dir:  "/",
		want: "untitled",
	}, {
		what: "as does nowhere",
		want: "untitled",
	}} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()

			if got := defaultName(c.repo, c.dir); got != c.want {
				t.Errorf("defaultName(%q, %q) = %q, want %q", c.repo, c.dir, got, c.want)
			}
		})
	}
}
