package vm

import (
	"reflect"
	"testing"
)

// The guest's Docker config is the image's and the project's; what this release
// writes into it is one entry per approved host — the approval outranking
// whatever helper that host had — and it takes back exactly what it wrote and
// nothing else.
func TestDockerCredentialHelpersAreOursAloneToAddAndRemove(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		document map[string]any
		hosts    []string
		want     map[string]any
	}{
		{
			name:     "empty document",
			document: map[string]any{},
			hosts:    []string{"europe-docker.pkg.dev", "us-docker.pkg.dev"},
			want: map[string]any{"credHelpers": map[string]any{
				"europe-docker.pkg.dev": "distributed",
				"us-docker.pkg.dev":     "distributed",
			}},
		},
		{
			name: "somebody else's entries and settings are kept",
			document: map[string]any{
				"auths":       map[string]any{"ghcr.io": map[string]any{}},
				"credsStore":  "osxkeychain",
				"credHelpers": map[string]any{"gcr.io": "gcloud"},
			},
			hosts: []string{"europe-docker.pkg.dev"},
			want: map[string]any{
				"auths":      map[string]any{"ghcr.io": map[string]any{}},
				"credsStore": "osxkeychain",
				"credHelpers": map[string]any{
					"gcr.io":                "gcloud",
					"europe-docker.pkg.dev": "distributed",
				},
			},
		},
		{
			name: "a withdrawn approval takes its own entry away",
			document: map[string]any{"credHelpers": map[string]any{
				"europe-docker.pkg.dev": "distributed",
				"us-docker.pkg.dev":     "distributed",
				"gcr.io":                "gcloud",
			}},
			hosts: []string{"us-docker.pkg.dev"},
			want: map[string]any{"credHelpers": map[string]any{
				"us-docker.pkg.dev": "distributed",
				"gcr.io":            "gcloud",
			}},
		},
		{
			name: "an approval replaces a foreign helper on that host",
			document: map[string]any{"credHelpers": map[string]any{
				"europe-docker.pkg.dev": "gcloud",
				"gcr.io":                "gcloud",
			}},
			hosts: []string{"europe-docker.pkg.dev"},
			want: map[string]any{"credHelpers": map[string]any{
				"europe-docker.pkg.dev": "distributed",
				"gcr.io":                "gcloud",
			}},
		},
		{
			name: "nothing approved leaves no mark",
			document: map[string]any{
				"auths":       map[string]any{},
				"credHelpers": map[string]any{"europe-docker.pkg.dev": "distributed"},
			},
			hosts: nil,
			want:  map[string]any{"auths": map[string]any{}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mergeDockerCredentialHelpers(tc.document, tc.hosts)
			if !reflect.DeepEqual(tc.document, tc.want) {
				t.Fatalf("document = %v, want %v", tc.document, tc.want)
			}
		})
	}
}

// Where the entries go is half the ruling: the home of whichever user the image
// runs as, resolved in the guest, and never root's own config.
func TestDockerConfigIsTheImageUsersOwn(t *testing.T) {
	t.Parallel()

	if dockerConfigPath != "~/.docker/config.json" {
		t.Fatalf("docker config path = %q, want the image user's own home", dockerConfigPath)
	}
}

// The CLI asks for Docker Hub under a name of its own choosing, not the one
// the approval is written under, so an approved Hub mapping configures them all.
func TestDockerHubApprovalConfiguresEveryNameTheCLIAsksFor(t *testing.T) {
	t.Parallel()

	document := map[string]any{}
	mergeDockerCredentialHelpers(document, []string{"index.docker.io"})
	want := map[string]any{"credHelpers": map[string]any{
		"docker.io":               dockerCredentialHelper,
		"index.docker.io":         dockerCredentialHelper,
		"registry-1.docker.io":    dockerCredentialHelper,
		"registry.hub.docker.com": dockerCredentialHelper,
	}}
	if !reflect.DeepEqual(document, want) {
		t.Fatalf("document = %v, want %v", document, want)
	}
	// Withdrawn, every one of them goes.
	mergeDockerCredentialHelpers(document, nil)
	if !reflect.DeepEqual(document, map[string]any{}) {
		t.Fatalf("withdrawn document = %v", document)
	}
}
