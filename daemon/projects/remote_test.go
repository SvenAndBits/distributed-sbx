package projects_test

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
)

func TestRepoOf(t *testing.T) {
	t.Parallel()

	cases := []struct {
		remote string
		want   string
		ok     bool
	}{
		{"git@github.com:acme/payments-api.git", "acme/payments-api", true},
		{"https://github.com/acme/payments-api.git", "acme/payments-api", true},
		{"https://github.com/acme/payments-api", "acme/payments-api", true},
		{"ssh://git@github.example.com/acme/payments-api.git", "acme/payments-api", true},
		{"", "", false},
		{"/srv/git/local.git", "", false},
		{"https://github.com/acme", "", false},
	}
	for _, tc := range cases {
		got, ok := projects.RepoOf(tc.remote)
		if got != tc.want || ok != tc.ok {
			t.Errorf("RepoOf(%q) = %q, %v; want %q, %v", tc.remote, got, ok, tc.want, tc.ok)
		}
	}
}
