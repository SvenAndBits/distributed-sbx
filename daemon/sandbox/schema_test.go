package sandbox

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// The schemas are what an editor validates against and the Go types are what
// the node parses with. Two hand-maintained views of one shape, so a test says
// they agree: same keys, everywhere, and no object that takes keys the strict
// decoder would refuse.

func TestSandboxSchemaMatchesTypes(t *testing.T) {
	schema := loadSchema(t, "sandbox.schema.json")
	walkSchema(t, "sandbox.yaml", reflect.TypeFor[Config](), schema, schema)
}

func TestServicesSchemaMatchesTypes(t *testing.T) {
	schema := loadSchema(t, "services.schema.json")
	walkSchema(t, "services.default.yaml", reflect.TypeFor[Catalog](), schema, schema)
}

// TestSchemaAcceptsTheSample checks the implementation sample in the other
// direction: every key an editor would validate is a key the decoder took.
func TestSchemaAcceptsTheSample(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata", "sample.sandbox.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(body, testCatalog(t)); err != nil {
		t.Fatalf("the decoder must take the sample: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc) == 0 {
		t.Fatal("precondition: the sample must have keys to check")
	}

	schema := loadSchema(t, "sandbox.schema.json")
	walkDocument(t, "sandbox.yaml", doc, schema, schema)
}

// TestSchemaHostPatternMatchesTheCheck holds the one constraint both views
// state in their own language: the schema's pattern and checkHost must agree on
// every entry, or an editor blesses a config the node refuses.
func TestSchemaHostPatternMatchesTheCheck(t *testing.T) {
	sandboxDefs := loadSchema(t, "sandbox.schema.json")["$defs"].(map[string]any)
	serviceRoot := loadSchema(t, "services.schema.json")
	serviceDefs := serviceRoot["$defs"].(map[string]any)
	serviceInject := serviceDefs["inject"].(map[string]any)
	serviceItem := serviceInject["items"].(map[string]any)
	serviceProperties := serviceItem["properties"].(map[string]any)
	service := serviceDefs["service"].(map[string]any)
	serviceNetwork := service["properties"].(map[string]any)["network"].(map[string]any)
	serviceAllow := serviceNetwork["properties"].(map[string]any)["allow"].(map[string]any)
	schemas := []struct {
		name string
		host map[string]any
	}{
		{"project", sandboxDefs["host"].(map[string]any)},
		{"catalog injection", resolve(t, serviceRoot, serviceProperties["domain"].(map[string]any))},
		{"catalog network", resolve(t, serviceRoot, serviceAllow["items"].(map[string]any))},
	}

	entries := []string{
		"registry.npmjs.org", ".docker.io", "api.staging.acme.dev", "localhost",
		// The runtime's destination-group keywords, and a bare label carrying a
		// port: both are the shape the single-label rule turns on, and the port
		// one is the pattern's other branch after the same alternation.
		"host", "public", "link-local", "localhost:8443",
		".acme.dev:8443", "acme.dev:1", "acme.dev:65535",
		".dev", "acme.dev:0", "acme.dev:65536", "acme.dev:99999", "acme.dev:",
		"https://registry.npmjs.org", "acme..dev", "-acme.dev", "acme.dev/path",
		"192.0.2.1", "192.0.2.1:443", ".192.0.2.1", "0.0.0.0", "255.255.255.255",
		"999.999.999.999", "127.1", "01.02.03.04", "[2001:db8::1]",
		"", " ", ".", "ACME.dev",
	}
	for _, schema := range schemas {
		allow, err := regexp.Compile(schema.host["pattern"].(string))
		if err != nil {
			t.Fatalf("%s host pattern: %v", schema.name, err)
		}
		deny, err := regexp.Compile(schema.host["not"].(map[string]any)["pattern"].(string))
		if err != nil {
			t.Fatalf("%s denied-host pattern: %v", schema.name, err)
		}
		for _, entry := range entries {
			t.Run(schema.name+"/"+entry, func(t *testing.T) {
				bySchema := allow.MatchString(entry) && !deny.MatchString(entry)
				byCheck := checkHost(entry) == nil
				if bySchema != byCheck {
					t.Errorf("schema accepts=%v, checkHost accepts=%v", bySchema, byCheck)
				}
			})
		}
	}
}

func TestServicesSchemaTokenEndpointIPRulesMatchTheCheck(t *testing.T) {
	defs := loadSchema(t, "services.schema.json")["$defs"].(map[string]any)
	service := defs["service"].(map[string]any)
	serviceProperties := service["properties"].(map[string]any)
	oauth := serviceProperties["oauth"].(map[string]any)
	oauthProperties := oauth["properties"].(map[string]any)
	root := loadSchema(t, "services.schema.json")
	endpoint := resolve(t, root, oauthProperties["tokenEndpoint"].(map[string]any))
	// The device pair is described by the same $def, so an endpoint rule that
	// drifted for one of the three would drift for all of them. Assert they are
	// the one node rather than repeating the table three times.
	device := oauthProperties["device"].(map[string]any)["properties"].(map[string]any)
	for _, name := range []string{"codeEndpoint", "pollEndpoint"} {
		if got := resolve(t, root, device[name].(map[string]any)); !reflect.DeepEqual(got, endpoint) {
			t.Fatalf("device.%s is not described by the token endpoint's rules", name)
		}
	}
	allow, err := regexp.Compile(endpoint["pattern"].(string))
	if err != nil {
		t.Fatalf("token endpoint pattern: %v", err)
	}
	denied := endpoint["not"].(map[string]any)["anyOf"].([]any)
	deny := make([]*regexp.Regexp, 0, len(denied))
	for _, one := range denied {
		re, err := regexp.Compile(one.(map[string]any)["pattern"].(string))
		if err != nil {
			t.Fatalf("denied token endpoint pattern: %v", err)
		}
		deny = append(deny, re)
	}

	for _, entry := range []string{
		"https://auth.acme.dev/token",
		"https://auth.acme.dev:8443/token",
		// Userinfo on a hostname, which is the case the IP-literal entries
		// below cannot stand in for: they are refused for being IP literals
		// whatever precedes them.
		"https://user@auth.acme.dev/token",
		"https://user:secret@auth.acme.dev:8443/token",
		"https://192.0.2.1/token",
		"https://192.0.2.1:8443/token",
		"https://192.0.2.1?grant=true",
		"https://user@192.0.2.1/token",
		"https://@192.0.2.1/token",
		"https://[2001:db8::1]/token",
		"https://user@[2001:db8::1]:8443/token",
		"https://@[2001:db8::1]/token",
	} {
		t.Run(entry, func(t *testing.T) {
			bySchema := allow.MatchString(entry)
			for _, re := range deny {
				bySchema = bySchema && !re.MatchString(entry)
			}
			byCheck := (&OAuthService{
				TokenEndpoint: entry,
				Inject:        []Inject{{Domain: "api.acme.dev", Scheme: SchemeBearer}},
				Fields:        Fields{Access: "access", Refresh: "refresh"},
				Source: &GrantFile{
					Path: "~/.acme/credentials.json", Object: "oauth",
					Access: "access", Refresh: "refresh",
				},
			}).validate(Network{}) == nil
			if bySchema != byCheck {
				t.Errorf("schema accepts=%v, OAuth validation accepts=%v", bySchema, byCheck)
			}
		})
	}
}

func loadSchema(t *testing.T, name string) map[string]any {
	t.Helper()
	body, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(body, &schema); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return schema
}

// resolve follows a $ref into the schema's $defs.
func resolve(t *testing.T, root, node map[string]any) map[string]any {
	t.Helper()
	ref, ok := node["$ref"].(string)
	if !ok {
		return node
	}
	name := strings.TrimPrefix(ref, "#/$defs/")
	defs, ok := root["$defs"].(map[string]any)
	if !ok {
		t.Fatalf("%s: no $defs to resolve it in", ref)
	}
	target, ok := defs[name].(map[string]any)
	if !ok {
		t.Fatalf("%s: dangling", ref)
	}
	return target
}

// walkSchema asserts that a Go type and a schema node describe the same keys.
func walkSchema(t *testing.T, at string, typ reflect.Type, node, root map[string]any) {
	t.Helper()
	node = resolve(t, root, node)

	// Expression decodes itself (UnmarshalYAML) and its schema is the
	// recursive oneOf under $defs/expression — neither side is a struct this
	// key-by-key walk can compare, so it is a leaf here. The expression's own
	// two views agree by the decoder's tests and the $def they mirror.
	if typ == reflect.TypeFor[Expression]() {
		if _, ok := node["oneOf"]; !ok {
			t.Errorf("%s: an expression field must reference the expression $def", at)
		}
		return
	}
	// ComposeFiles decodes a scalar or array; compare both schema branches
	// rather than treating its slice representation as the whole document shape.
	if typ == reflect.TypeFor[ComposeFiles]() {
		branches, ok := node["oneOf"].([]any)
		if !ok || len(branches) != 2 {
			t.Fatalf("%s: Compose files require scalar and list schema branches", at)
		}
		walkSchema(t, at, reflect.TypeFor[string](), branches[0].(map[string]any), root)
		walkSchema(t, at, reflect.TypeFor[[]string](), branches[1].(map[string]any), root)
		return
	}

	switch typ.Kind() {
	case reflect.Pointer:
		walkSchema(t, at, typ.Elem(), node, root)
	case reflect.Slice:
		items, ok := node["items"].(map[string]any)
		if !ok {
			t.Errorf("%s: the schema does not describe the items of an array", at)
			return
		}
		walkSchema(t, at+"[]", typ.Elem(), items, root)
	case reflect.Map:
		values, ok := node["additionalProperties"].(map[string]any)
		if !ok {
			t.Errorf("%s: the schema does not describe the values of a map", at)
			return
		}
		walkSchema(t, at+"[*]", typ.Elem(), values, root)
	case reflect.Struct:
		if node["additionalProperties"] != false {
			t.Errorf("%s: schema allows unknown keys, the decoder does not", at)
		}
		props, ok := node["properties"].(map[string]any)
		if !ok {
			t.Errorf("%s: the schema has no properties for a struct", at)
			return
		}
		fields := map[string]reflect.Type{}
		for i := range typ.NumField() {
			f := typ.Field(i)
			tag, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if tag == "" {
				t.Fatalf("%s: field %s has no yaml tag", at, f.Name)
			}
			// `-` is not a missing tag: it says this field is not part of the
			// document at all. The decoder excludes it from its known fields —
			// TestNoDocumentWritesAComputedField proves that — so the schema
			// must not describe it either, and comparing it against the schema's
			// properties would report a difference that is the design.
			if tag == "-" {
				continue
			}
			fields[tag] = f.Type
		}
		if want, got := keys(fields), keys(props); !reflect.DeepEqual(want, got) {
			t.Errorf("%s: Go has %v, the schema has %v", at, want, got)
			return
		}
		for name, ft := range fields {
			walkSchema(t, at+"."+name, ft, props[name].(map[string]any), root)
		}
	default:
		// A leaf: string, int, bool. The schema's own type keyword is the
		// editor's business; the decoder is what enforces it here.
	}
}

// walkDocument asserts every key of a decoded YAML document is a key the schema
// describes.
func walkDocument(t *testing.T, at string, value any, node, root map[string]any) {
	t.Helper()
	node = resolve(t, root, node)

	// A pure oneOf (the expression $def): descend into the first branch that
	// describes every key the mapping carries — the branch a validator would
	// match. A scalar against a oneOf is a leaf, like any other scalar here.
	// A node with properties of its own (the services schema pairs them with
	// a oneOf that only picks required keys) walks the ordinary way below.
	if branches, ok := node["oneOf"].([]any); ok && node["properties"] == nil {
		// The Compose file union has an array branch as well as a scalar.
		if _, isList := value.([]any); isList {
			for _, raw := range branches {
				branch := resolve(t, root, raw.(map[string]any))
				if branch["type"] == "array" {
					walkDocument(t, at, value, branch, root)
					return
				}
			}
			t.Fatalf("%s: no oneOf branch describes an array", at)
		}
		mapping, isMapping := value.(map[string]any)
		if !isMapping {
			return
		}
		for _, raw := range branches {
			branch := resolve(t, root, raw.(map[string]any))
			props, _ := branch["properties"].(map[string]any)
			covered := true
			for name := range mapping {
				if props[name] == nil {
					covered = false
					break
				}
			}
			if covered && len(props) > 0 {
				walkDocument(t, at, value, branch, root)
				return
			}
		}
		t.Errorf("%s: no oneOf branch describes keys %v", at, keys(mapping))
		return
	}

	switch v := value.(type) {
	case map[string]any:
		props, _ := node["properties"].(map[string]any)
		values, _ := node["additionalProperties"].(map[string]any)
		for name, child := range v {
			switch {
			case props[name] != nil:
				walkDocument(t, at+"."+name, child, props[name].(map[string]any), root)
			case values != nil:
				walkDocument(t, at+"."+name, child, values, root)
			default:
				t.Errorf("%s: the schema does not describe key %q", at, name)
			}
		}
	case []any:
		items, ok := node["items"].(map[string]any)
		if !ok {
			t.Errorf("%s: the schema does not describe the items of an array", at)
			return
		}
		for _, child := range v {
			walkDocument(t, at+"[]", child, items, root)
		}
	}
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// The schema's harness enum is the list this package validates against — an
// editor and the node must red-flag the same names.
func TestSchemaHarnessEnumMatchesTheShippedList(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("sandbox.schema.json")
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	var schema struct {
		Properties struct {
			Harnesses struct {
				Items struct {
					Enum []string `json:"enum"`
				} `json:"items"`
			} `json:"harnesses"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("decode schema: %v", err)
	}
	if !slices.Equal(schema.Properties.Harnesses.Items.Enum, shippedHarnessNames()) {
		t.Fatalf("schema enum = %v, this package validates against %v",
			schema.Properties.Harnesses.Items.Enum, shippedHarnessNames())
	}
}

// TestServicesSchemaMintPathMatchesTheCheck: the schema an operator's editor
// reads and the validator the node runs have to refuse the same paths. They
// nearly did not — the pattern said `\s`, which is five characters to Go's RE2
// and rather more to a browser, so a path carrying a form feed or a no-break
// space was refused by one and accepted by the other depending on which engine
// read it. The rule is now an alternation of character classes describing an
// already-normalised origin-form path, and this is what holds the two to it.
func TestServicesSchemaMintPathMatchesTheCheck(t *testing.T) {
	defs := loadSchema(t, "services.schema.json")["$defs"].(map[string]any)
	service := defs["service"].(map[string]any)
	oauth := service["properties"].(map[string]any)["oauth"].(map[string]any)
	mint := oauth["properties"].(map[string]any)["mint"].(map[string]any)
	path := mint["items"].(map[string]any)["properties"].(map[string]any)["path"].(map[string]any)
	source := path["pattern"].(string)
	pattern, err := regexp.Compile(source)
	if err != nil {
		t.Fatalf("mint path pattern: %v", err)
	}
	// The table below is read by Go's RE2 on both sides, so it can prove the two
	// rules agree and cannot prove the schema means the same thing to the engine
	// an operator's editor uses. What it can do is hold the pattern to the
	// constructs both engines read alike, which is a short list — everything
	// else is refused here rather than discovered by an operator whose editor
	// disagrees with their node.
	//
	// `\s`, `\w` and `\p{...}` name different sets in RE2 and in ECMA-262, so
	// the only escape allowed is `\x` with exactly two hex digits: `\x41` is `A`
	// in both, while RE2's `\x{41}` is `A` and ECMA-262 reads it as a literal
	// `x` repeated 41 times — the one divergence here that is silent rather than
	// an error. A POSIX class carries no backslash at all, and `(?i)`, `(?s)`
	// and `(?P<name>…)` are RE2 spellings ECMA-262 refuses outright, so both are
	// checked for separately.
	for i := 0; i < len(source); i++ {
		if source[i] != '\\' {
			continue
		}
		if i+3 >= len(source) || source[i+1] != 'x' ||
			!isHexDigit(source[i+2]) || !isHexDigit(source[i+3]) {
			t.Errorf("mint path pattern has an escape at byte %d that is not \\x followed by two hex digits; this schema is read by editors as well as by Go, and nothing else means the same thing to both", i)
			break
		}
		i += 3
	}
	if strings.Contains(source, "[:") {
		t.Error("mint path pattern uses a POSIX class; RE2 compiles one and ECMA-262 reads it as a literal set, so the two would silently disagree")
	}
	for _, group := range []string{"(?i", "(?s", "(?m", "(?U", "(?P"} {
		if strings.Contains(source, group) {
			t.Errorf("mint path pattern uses %s…); RE2 compiles it and ECMA-262 refuses it, so an operator's editor cannot read this schema at all", group)
		}
	}

	// The whitespace family is the point: every one of these is `\s` to some
	// regex engine and not to another, so each has to be decided by the class
	// rather than by which engine is reading.
	for _, entry := range []string{
		"/api/oauth/claude_cli/create_api_key", "/", "/v1/keys",
		"/a\tb", "/a b", "/a\nb", "/a\rb", "/a\fb", "/a\vb", "/a\x00b", "/a\x7fb",
		"/a b", "/a b", "/a　b",
		"v1/keys", "", "/v1/keys?create=1", "/a?b",
		// The runtime refuses a request target it would have to normalise, so a
		// configured path in any of these shapes could never be matched.
		"/a//b", "//", "/.", "/..", "/a/./b", "/a/../b", "/./", "/../",
		"/a%2Fb", "/a;b", "/a#b",
		// And the shapes that only look like those: a dot inside a segment, a
		// three-dot segment, a trailing slash, a dotfile path.
		"/a.b", "/...", "/a/b/", "/.well-known/x", "/..a", "/a..", "/a/",
	} {
		t.Run(fmt.Sprintf("%q", entry), func(t *testing.T) {
			bySchema := pattern.MatchString(entry)
			// The path is the only field under test, so everything around it is
			// what the shipped entry uses and cannot be what refuses.
			byCheck := MintEndpoint{
				Host: "api.acme.dev", Path: entry, Field: "raw_key",
			}.validate(&OAuthService{
				TokenEndpoint: "https://auth.acme.dev/oauth/token",
				Inject:        []Inject{{Domain: "api.acme.dev", Scheme: SchemeBearer}},
			}, Network{}) == nil
			if bySchema != byCheck {
				t.Errorf("schema accepts=%v, mint validation accepts=%v", bySchema, byCheck)
			}
		})
	}
}

func isHexDigit(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}

// TestServicesSchemaMintHostMatchesTheCheck: the same guard for the host, which
// gained its rule one commit before the path gained a test for it and had none
// of its own. The stake is the one the whole mint validation is about — an entry
// an editor blesses and the node refuses, or worse the other way round, is an
// endpoint whose failure nobody can explain.
func TestServicesSchemaMintHostMatchesTheCheck(t *testing.T) {
	root := loadSchema(t, "services.schema.json")
	host := resolve(t, root, map[string]any{"$ref": "#/$defs/mintHost"})
	allow, err := regexp.Compile(host["pattern"].(string))
	if err != nil {
		t.Fatalf("mint host pattern: %v", err)
	}
	deny, err := regexp.Compile(host["not"].(map[string]any)["pattern"].(string))
	if err != nil {
		t.Fatalf("denied mint host pattern: %v", err)
	}

	for _, entry := range []string{
		"api.anthropic.com", "acme.dev", "ACME.dev", "a", "a-b.acme.dev",
		// A port, a suffix, a URL, an IP literal: each a destination somewhere
		// else in this catalog and none of them a host an SNI can equal.
		"api.acme.dev:443", ".acme.dev", "https://api.acme.dev", "api.acme.dev/v1",
		"192.0.2.1", "01.02.03.04", "[2001:db8::1]", "user@api.acme.dev",
		// The fold the runtime does not do: a KELVIN SIGN is `k` to Go's
		// EqualFold and itself to eq_ignore_ascii_case.
		"\u212Api.acme.dev", "acmé.dev",
		"", " ", ".", "acme..dev", "-acme.dev", "acme.dev-", "acme.dev.",
	} {
		t.Run(fmt.Sprintf("%q", entry), func(t *testing.T) {
			bySchema := allow.MatchString(entry) && !deny.MatchString(entry)
			// The host is the only field under test; everything around it is
			// what makes the entry otherwise valid and reachable.
			byCheck := MintEndpoint{
				Host: entry, Path: "/v1/keys", Field: "raw_key",
			}.validate(&OAuthService{
				TokenEndpoint: "https://auth.acme.dev/oauth/token",
				Inject:        []Inject{{Domain: entry, Scheme: SchemeBearer}},
			}, Network{Allow: []string{entry}}) == nil
			if bySchema != byCheck {
				t.Errorf("schema accepts=%v, mint validation accepts=%v", bySchema, byCheck)
			}
		})
	}
}

// SBX-04.6: every documented setting that is a checkout-relative path is
// declared as one, so the schema an operator's editor reads refuses what the
// node refuses.
//
// `dockerfile` was a bare string. An editor accepted `/etc/passwd` and
// `../elsewhere/Dockerfile`; the node rejected both at load. A schema that says
// yes to what the product says no to is worse than none — it is the file that
// tells an operator their config is fine.
func TestEveryCheckoutRelativePathFieldIsDeclaredAsOne(t *testing.T) {
	root := loadSchema(t, "sandbox.schema.json")
	properties := root["properties"].(map[string]any)
	host := properties["host"].(map[string]any)["properties"].(map[string]any)
	secrets := properties["secrets"].(map[string]any)["properties"].(map[string]any)
	env := properties["env"].(map[string]any)["properties"].(map[string]any)
	files := env["files"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)

	build := properties["build"].(map[string]any)["properties"].(map[string]any)
	hashFiles := root["$defs"].(map[string]any)["expression"].(map[string]any)["oneOf"].([]any)[3].(map[string]any)["properties"].(map[string]any)["$hashFiles"].(map[string]any)["properties"].(map[string]any)

	const relativePath = "#/$defs/relativePath"
	for name, schema := range map[string]map[string]any{
		"build.dockerfile":   build["dockerfile"].(map[string]any),
		"$hashFiles.files[]": hashFiles["files"].(map[string]any)["items"].(map[string]any),
		"host.expose":        host["expose"].(map[string]any)["items"].(map[string]any),
		"env.files[].path":   files["path"].(map[string]any),
		"secrets.sources[]":  secrets["sources"].(map[string]any)["items"].(map[string]any),
	} {
		if schema["$ref"] != relativePath {
			t.Errorf("%s is %v, want a %s: the node checks it as one", name, schema, relativePath)
		}
	}

	// And the definition refuses what checkRelPath refuses, across the shapes
	// below — every way a path can be absolute, escape, wander and come back,
	// or be nothing at all. It is a table, not a proof over all strings; what
	// it buys is that the two rules cannot drift apart on any shape anybody has
	// thought of, which is how the whitespace cases were found.
	//
	// The pattern is held to the constructs RE2 and ECMA-262 read alike, the
	// way the services schema's are: `\x` with exactly two hex digits and
	// nothing else, because this file is read by an operator's editor as well
	// as by Go, and `\s`, `\w`, `\p{…}` and a POSIX class each name a
	// different set to the two engines.
	def := root["$defs"].(map[string]any)["relativePath"].(map[string]any)
	patterns := []*regexp.Regexp{}
	for _, one := range def["not"].(map[string]any)["anyOf"].([]any) {
		pattern, err := regexp.Compile(one.(map[string]any)["pattern"].(string))
		if err != nil {
			t.Fatalf("relativePath pattern: %v", err)
		}
		patterns = append(patterns, pattern)
	}
	minLength := int(def["minLength"].(float64))
	for _, pattern := range def["not"].(map[string]any)["anyOf"].([]any) {
		source := pattern.(map[string]any)["pattern"].(string)
		for i := 0; i < len(source); i++ {
			if source[i] != '\\' {
				continue
			}
			if i+3 >= len(source) || !isHexDigit(source[i+2]) || !isHexDigit(source[i+3]) {
				// `\.` is the one other escape here, and it means the same to
				// both engines; anything else has to be `\x` and two hex digits.
				if i+1 < len(source) && source[i+1] == '.' {
					i++
					continue
				}
				t.Errorf("relativePath pattern %q has an escape at byte %d that is neither \\. nor \\x with two hex digits; this schema is read by editors as well as by Go", source, i)
				break
			}
			i += 3
		}
		if strings.Contains(source, "[:") {
			t.Errorf("relativePath pattern %q uses a POSIX class; RE2 compiles one and ECMA-262 reads it as a literal set", source)
		}
	}

	for _, entry := range []string{
		"Dockerfile", "docker/dev.Dockerfile", ".env", "config/local.env", "a..b", "..a", "a/..b",
		"", "   ", "\t", "\v", "\r\n", "/etc/passwd", "~/secrets", "../elsewhere", "a/../b", "a/..",
		"../", "..",
		// Unicode spaces are ordinary characters to both rules: a class naming
		// them is not something RE2 and a browser's engine read alike, so
		// neither side tries.
		"\u00a0", "\u0085", "\u3000",
	} {
		t.Run(fmt.Sprintf("%q", entry), func(t *testing.T) {
			bySchema := len(entry) >= minLength
			for _, pattern := range patterns {
				if pattern.MatchString(entry) {
					bySchema = false
				}
			}
			byCheck := checkRelPath(entry) == nil
			if bySchema != byCheck {
				t.Errorf("schema accepts=%v, checkRelPath accepts=%v", bySchema, byCheck)
			}
		})
	}
}
