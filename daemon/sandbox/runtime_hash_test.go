package sandbox

import (
	"fmt"
	"os"
	"strconv"
	"testing"

	"go.yaml.in/yaml/v4"
)

func TestRuntimeConfigHashPreservesExpressions(t *testing.T) {
	for _, tc := range []struct{ name, first, second string }{
		{"constant image", "image: example.com/image:v1", "image: example.com/image:v2"},
		{"explicit constant image", "image: {$const: example.com/image:v1}", "image: {$const: example.com/image:v2}"},
		{"computed image", "image: {$concat: ['image:', {$hashFiles: {files: [one], length: 12}}]}", "image: {$concat: ['image:', {$hashFiles: {files: [two], length: 12}}]}"},
		{"constant build arg", "build: {dockerfile: Dockerfile, args: {VERSION: v1}}", "build: {dockerfile: Dockerfile, args: {VERSION: v2}}"},
		{"computed build arg", "build: {dockerfile: Dockerfile, args: {VERSION: {$hashFiles: {files: [one]}}}}", "build: {dockerfile: Dockerfile, args: {VERSION: {$hashFiles: {files: [two]}}}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := RuntimeConfigHash([]byte(tc.first))
			if err != nil {
				t.Fatal(err)
			}
			b, err := RuntimeConfigHash([]byte(tc.second))
			if err != nil {
				t.Fatal(err)
			}
			if a == b {
				t.Fatal("runtime value erased from fingerprint")
			}
			quiet, err := RuntimeConfigHash([]byte(tc.first + "\nnetwork: {silence: [.example.com]}\n"))
			if err != nil || quiet != a {
				t.Fatalf("silence changed fingerprint: %v", err)
			}
		})
	}
}

// Exercise every scalar value in the complete real sample, including nested
// expressions and integrations, rather than listing just exported Go fields.
func TestRuntimeConfigHashIncludesEverySampleValue(t *testing.T) {
	raw, err := os.ReadFile("testdata/sample.sandbox.yaml")
	if err != nil {
		t.Fatal(err)
	}
	want, err := RuntimeConfigHash(raw)
	if err != nil {
		t.Fatal(err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	var visit func(*yaml.Node, string, []int)
	visit = func(n *yaml.Node, path string, indices []int) {
		if n.Kind == yaml.MappingNode {
			for i := 0; i < len(n.Content); i += 2 {
				visit(n.Content[i+1], path+"."+n.Content[i].Value, append(indices, i+1))
			}
			return
		}
		if n.Kind != yaml.ScalarNode {
			for i, child := range n.Content {
				visit(child, fmt.Sprintf("%s[%d]", path, i), append(indices, i))
			}
			return
		}
		t.Run(path, func(t *testing.T) {
			// YAML v4 normalizes node tags while marshaling. Give each mutation
			// its own document so normalization cannot affect later cases.
			var changedDocument yaml.Node
			if err := yaml.Unmarshal(raw, &changedDocument); err != nil {
				t.Fatal(err)
			}
			n := &changedDocument
			for _, index := range indices {
				n = n.Content[index]
			}
			original := n.Value
			switch n.ShortTag() {
			case "!!bool":
				n.Value = strconv.FormatBool(original != "true")
			case "!!int":
				number, err := strconv.Atoi(original)
				if err != nil {
					t.Fatal(err)
				}
				n.Value = strconv.Itoa(number + 1)
			case "!!str":
				n.Value += "-changed"
			default:
				t.Fatalf("unhandled sample scalar tag %s", n.ShortTag())
			}
			changed, err := yaml.Marshal(&changedDocument)
			if err != nil {
				t.Fatal(err)
			}
			got, err := RuntimeConfigHash(changed)
			if err != nil {
				t.Fatal(err)
			}
			if got == want {
				t.Fatal("configuration value omitted from fingerprint")
			}
		})
	}
	visit(&document, "", nil)
}

func TestRuntimeConfigHashSilenceOnlyAndStrictDecode(t *testing.T) {
	empty, err := RuntimeConfigHash(nil)
	if err != nil {
		t.Fatal(err)
	}
	quiet, err := RuntimeConfigHash([]byte("network: {silence: [.example.com]}"))
	if err != nil || quiet != empty {
		t.Fatalf("silence-only config: %v", err)
	}
	for _, raw := range []string{"network: [", "unknown: value", "cpus: not-a-number", "image: {$unknown: value}"} {
		if hash, err := RuntimeConfigHash([]byte(raw)); err == nil || hash != "" {
			t.Fatalf("invalid config fingerprint %q: %q %v", raw, hash, err)
		}
	}
}

func TestRuntimeConfigHashPreservesConsumerStringSpelling(t *testing.T) {
	for _, spellings := range [][2]string{{"01", "1"}, {"0x10", "16"}, {"1.0", "1.00"}, {"true", "TRUE"}} {
		t.Run(spellings[0]+"-"+spellings[1], func(t *testing.T) {
			var hashes [2]string
			for i, value := range spellings {
				raw := []byte("env:\n  vars:\n    VERSION: " + value + "\n")
				config, err := Decode(raw)
				if err != nil {
					t.Fatal(err)
				}
				if config.Env.Vars["VERSION"] != value {
					t.Fatalf("consumer string = %q, want %q", config.Env.Vars["VERSION"], value)
				}
				hashes[i], err = RuntimeConfigHash(raw)
				if err != nil {
					t.Fatal(err)
				}
				quiet, err := RuntimeConfigHash(append(raw, []byte("network: {silence: [.example.com]}\n")...))
				if err != nil || quiet != hashes[i] {
					t.Fatalf("silence changed fingerprint: %v", err)
				}
			}
			if hashes[0] == hashes[1] {
				t.Fatal("different runtime strings collapsed into one fingerprint")
			}
		})
	}
}

func TestRuntimeConfigHashIgnoresYAMLPresentation(t *testing.T) {
	first, err := RuntimeConfigHash([]byte("env:\n  vars: {VERSION: &version 01, OTHER: *version}\nnetwork: {allow: [example.com]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := RuntimeConfigHash([]byte("# presentation only\nnetwork:\n  silence: [.quiet.example.com]\n  allow: [\"example.com\"]\nenv:\n  vars:\n    OTHER: 01\n    VERSION: 01\n"))
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("comments, mapping order, scalar style or anchors changed the fingerprint")
	}
}

func TestRuntimeConfigHashUsesEffectiveMergedSilence(t *testing.T) {
	base := "env: {vars: {VERSION: ok}}\nnetwork: {allow: [api.example.com]}\n"
	want, err := RuntimeConfigHash([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	for name, document := range map[string]string{
		"root merge":                    "env: {vars: {VERSION: ok}}\n<<: {network: {allow: [api.example.com], silence: [first.example.com]}}\n",
		"root merge changed silence":    "env: {vars: {VERSION: ok}}\n<<: {network: {allow: [api.example.com], silence: [second.example.com]}}\n",
		"root merge sequence":           "<<: [{network: {allow: [api.example.com], silence: [first.example.com]}}, {env: {vars: {VERSION: ok}}}]\n",
		"network merge":                 "env: {vars: {VERSION: ok}}\nnetwork:\n  allow: [api.example.com]\n  <<: {silence: [first.example.com]}\n",
		"network merge changed silence": "env: {vars: {VERSION: ok}}\nnetwork:\n  allow: [api.example.com]\n  <<: {silence: [second.example.com]}\n",
		"network override":              "env: {vars: {VERSION: ok}}\nnetwork:\n  silence: [explicit.example.com]\n  <<: {allow: [api.example.com], silence: [ignored.example.com]}\n",
	} {
		t.Run(name, func(t *testing.T) {
			config, err := Decode([]byte(document))
			if err != nil || len(config.Network.Silence) != 1 {
				t.Fatalf("merge was not accepted: %+v %v", config, err)
			}
			got, err := RuntimeConfigHash([]byte(document))
			if err != nil || got != want {
				t.Fatalf("merged silence changed runtime fingerprint: %s %v", document, err)
			}
		})
	}
	changed := "env: {vars: {VERSION: ok}}\nnetwork: {<<: {allow: [changed.example.com], silence: [first.example.com]}}\n"
	if got, err := RuntimeConfigHash([]byte(changed)); err != nil || got == want {
		t.Fatalf("substantive merged value was lost: %v", err)
	}
}

func TestRuntimeConfigHashIgnoresOverriddenRecursiveAlias(t *testing.T) {
	baseline := "env:\n  vars:\n    VERSION: ok\n"
	withIgnoredCycle := "env:\n  vars:\n    VERSION: ok\n    <<:\n      VERSION: &ignored [*ignored]\n"
	config, err := Decode([]byte(withIgnoredCycle))
	if err != nil || config.Env.Vars["VERSION"] != "ok" {
		t.Fatalf("production decoder did not ignore overridden value: %+v %v", config, err)
	}
	want, err := RuntimeConfigHash([]byte(baseline))
	if err != nil {
		t.Fatal(err)
	}
	got, err := RuntimeConfigHash([]byte(withIgnoredCycle))
	if err != nil || got != want {
		t.Fatalf("unused recursive value affected the fingerprint: %v", err)
	}
}

func TestRuntimeConfigHashNormalizesOnlyEquivalentEmptyCollections(t *testing.T) {
	want, err := RuntimeConfigHash(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, document := range []string{
		"{}", "network: {}", "network: {silence: []}", "network: {silence: [example.com]}",
		"env: {vars: {}, files: []}", "secrets: {allow: {}, sources: [], services: []}",
		"integrations: {profiles: {}, registries: [], secrets: []}", "build: null", "setup: []", "host: {expose: []}",
		"harnesses: []",
	} {
		if got, err := RuntimeConfigHash([]byte(document)); err != nil || got != want {
			t.Fatalf("equivalent empty config %s changed fingerprint: %v", document, err)
		}
	}
	for _, document := range []string{"image: ''", "build: {}", "cpus: 0", "memory: 0", "env: {vars: {VERSION: ''}}"} {
		if got, err := RuntimeConfigHash([]byte(document)); err != nil || got == want {
			t.Fatalf("meaningful presence in %s was erased: %v", document, err)
		}
	}
}

// Fingerprints recorded before harnesses meant what a project image carries
// stay valid: a configuration that declares harnesses, and a canonical stamp
// with an empty list, hash as they did. The values were taken from the
// previous RuntimeConfigHash.
func TestRuntimeConfigHashKeepsRecordedFingerprints(t *testing.T) {
	t.Parallel()

	for document, want := range map[string]string{
		"image: ghcr.io/acme/dev:1\nharnesses: [claude-code, opencode]\n":       "v1:4652b8ca294a7fbe4a7221fcc7a85c751714a0913207f455df1b388ecfeb3d3d",
		"build: {dockerfile: .distributed/Dockerfile}\nharnesses: [opencode]\n": "v1:e6e6f10b3a802cf0795e9620e07ba782c0140fd98fb27ff85c3cc35d40a92c5a",
		"network: {allow: [api.example.com]}\nharnesses: []\n":                  "v1:590a24f16036c9eccc5f9bbfeb6efa4fab2283fb8f9a72900f9770990ba55cab",
	} {
		got, err := RuntimeConfigHash([]byte(document))
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("RuntimeConfigHash(%q) = %s, want %s", document, got, want)
		}
	}
}
