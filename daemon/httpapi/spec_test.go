package httpapi

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// specPath is the document this package's guest API is described by. It sits
// at the root of the repository because it is written for whoever is building
// against a node, not for whoever is changing one.
const specPath = "../../api.node.yaml"

// spec is as much of OpenAPI as this test has an opinion about.
type spec struct {
	Paths map[string]map[string]yaml.Node `yaml:"paths"`
}

// TestTheSpecDescribesTheGuestAPI is the whole of what keeps api.node.yaml
// true.
//
// A route added to vaultRoutes or mcpRoutes and not to the document fails here, and so
// does one described in the document that the daemon does not serve. There is
// no third option and nothing to keep in step by hand: the table in api.go is
// the source, and the document is checked against it.
//
// It says nothing about the hub's routes on purpose. Those are the other API,
// deliberately undocumented here, and a spec that grew one would be a spec
// describing a credential no client of it holds.
func TestTheSpecDescribesTheGuestAPI(t *testing.T) {
	t.Parallel()

	described := operations(t, readSpec(t))

	var served []string
	for pattern := range (&Server{}).vaultRoutes() {
		served = append(served, pattern)
	}
	for pattern := range (&Server{}).mcpRoutes() {
		served = append(served, pattern)
	}
	slices.Sort(served)

	if !slices.Equal(served, described) {
		t.Errorf("api.node.yaml and the guest API disagree.\n"+
			"served:    %v\ndescribed: %v\n\n"+
			"Add the route to api.node.yaml, or take it out of there — the two are one contract.",
			served, described)
	}
}

// TestTheSpecResolvesItsOwnReferences catches the typo this document is most
// likely to acquire: a schema renamed in one place and pointed at from three.
//
// A dangling reference fails in the Go suite with the contract path named
// directly.
func TestTheSpecResolvesItsOwnReferences(t *testing.T) {
	t.Parallel()

	var root yaml.Node
	if err := yaml.Unmarshal(readSpec(t), &root); err != nil {
		t.Fatalf("parse %s: %v", specPath, err)
	}

	for _, ref := range references(&root) {
		if !strings.HasPrefix(ref, "#/") {
			t.Errorf("%s: %q points outside this document", specPath, ref)

			continue
		}

		if node := resolve(&root, strings.Split(strings.TrimPrefix(ref, "#/"), "/")); node == nil {
			t.Errorf("%s: %q resolves to nothing", specPath, ref)
		}
	}
}

func readSpec(t *testing.T) []byte {
	t.Helper()

	raw, err := os.ReadFile(filepath.Clean(specPath))
	if err != nil {
		t.Fatalf("read %s: %v", specPath, err)
	}

	return raw
}

// operations is every method and path the document describes, in the shape
// Go's ServeMux writes a pattern in.
func operations(t *testing.T, raw []byte) []string {
	t.Helper()

	var doc spec
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", specPath, err)
	}

	described := []string{}
	for path, methods := range doc.Paths {
		for method := range methods {
			described = append(described, strings.ToUpper(method)+" "+path)
		}
	}
	slices.Sort(described)

	return described
}

// references is every $ref value in the document, wherever it appears.
func references(node *yaml.Node) []string {
	found := []string{}

	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == "$ref" {
				found = append(found, node.Content[i+1].Value)
			}
		}
	}

	for _, child := range node.Content {
		found = append(found, references(child)...)
	}

	return found
}

// resolve walks a JSON-pointer path through the document, and returns nil when
// it does not lead anywhere.
func resolve(node *yaml.Node, path []string) *yaml.Node {
	if node.Kind == yaml.DocumentNode && len(node.Content) == 1 {
		node = node.Content[0]
	}

	if len(path) == 0 {
		return node
	}

	if node.Kind != yaml.MappingNode {
		return nil
	}

	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == path[0] {
			return resolve(node.Content[i+1], path[1:])
		}
	}

	return nil
}
