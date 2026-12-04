package projectidentity_test

import (
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func TestBuilderKey(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		instance, namespace string
		id                  int64
		want                string
	}{
		{"https://github.com", "acme/api", 101, "github.com-101-api"},
		{"https://github.com", "other/api", 202, "github.com-202-api"},
		{"https://gitlab.com", "group/api", 4711, "gitlab.com-4711-api"},
		{"https://git.corp:8443/gitlab", "group/sub/api", 4711, "git.corp_8443_gitlab-4711-api"},
		{"https://github.com", "acme/renamed", 101, "github.com-101-renamed"},
	} {
		t.Run(test.want, func(t *testing.T) {
			project := projectidentity.Descriptor{Instance: test.instance, Namespace: test.namespace, UpstreamID: &test.id}
			got, err := project.BuilderKey()
			if err != nil || got != test.want {
				t.Fatalf("BuilderKey() = %q, %v; want %q", got, err, test.want)
			}
		})
	}
}

func TestBuilderKeyRequiresUpstreamID(t *testing.T) {
	t.Parallel()
	project := projectidentity.Descriptor{Instance: "https://github.com", Namespace: "acme/api"}
	key, err := project.BuilderKey()
	if key != "" || err == nil || !strings.Contains(err.Error(), "acme/api") || !strings.Contains(err.Error(), "upstream project ID") {
		t.Fatalf("BuilderKey() = %q, %v; want refusal naming the project and missing ID", key, err)
	}
}
