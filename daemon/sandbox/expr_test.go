package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

func decodeExpression(t *testing.T, document string) *Expression {
	t.Helper()
	var e Expression
	if err := yaml.Unmarshal([]byte(document), &e); err != nil {
		t.Fatalf("decode %q: %v", document, err)
	}
	if err := e.Validate(); err != nil {
		t.Fatalf("validate %q: %v", document, err)
	}
	return &e
}

// checkoutWith is a real git repository holding the given tracked files —
// the shape Evaluate reads, because trackedFiles shells out to git.
func checkoutWith(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "--quiet"},
		{"add", "."},
	} {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func TestExpressionConstants(t *testing.T) {
	for name, document := range map[string]string{
		"scalar": `"ghcr.io/acme/dev:latest"`,
		"const":  `{$const: "ghcr.io/acme/dev:latest"}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := decodeExpression(t, document)
			got, err := e.Evaluate(t.Context(), t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if got != "ghcr.io/acme/dev:latest" {
				t.Fatalf("got %q", got)
			}
			if e.Const() != "ghcr.io/acme/dev:latest" {
				t.Fatalf("Const() = %q", e.Const())
			}
		})
	}
}

func TestExpressionConcatHashFiles(t *testing.T) {
	dir := checkoutWith(t, map[string]string{
		"devbox.json":     `{"packages":[]}`,
		"devbox.lock":     `lockfile`,
		"flakes/a/flake":  "flake a",
		"flakes/b/flake":  "flake b",
		"unrelated.txt":   "not hashed",
		"ci/image/recipe": "FROM scratch",
	})

	e := decodeExpression(t, `
$concat:
  - "registry.example/devbox:cfg-"
  - $hashFiles:
      files: [devbox.json, devbox.lock, "flakes/**", "ci/image/**"]
      length: 12
  - "-1000"
`)
	got, err := e.Evaluate(t.Context(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	// The recipe's promise, computed the way a CI job would: byte-sorted
	// paths, concatenated contents, sha256, truncated hex.
	sorted := []string{"ci/image/recipe", "devbox.json", "devbox.lock", "flakes/a/flake", "flakes/b/flake"}
	digest := sha256.New()
	for _, rel := range sorted {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		digest.Write(raw)
	}
	want := "registry.example/devbox:cfg-" + hex.EncodeToString(digest.Sum(nil))[:12] + "-1000"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	if e.Const() != "" {
		t.Fatalf("a computing expression reports Const() = %q", e.Const())
	}
}

func TestHashFilesDefaultsToTheFullDigest(t *testing.T) {
	dir := checkoutWith(t, map[string]string{"a.txt": "content"})
	e := decodeExpression(t, `{$hashFiles: {files: [a.txt]}}`)
	got, err := e.Evaluate(t.Context(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("content"))
	if got != hex.EncodeToString(sum[:]) {
		t.Fatalf("got %q", got)
	}
}

func TestHashFilesSkipsUntrackedAndSymlinks(t *testing.T) {
	dir := checkoutWith(t, map[string]string{"tracked.txt": "yes"})
	// Untracked: present in the tree, not in the index — the recipe reads
	// what the project's CI read, which is tracked files.
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A tracked symlink is filtered: a hash that read through it would
	// describe something outside the tree.
	if err := os.Symlink("tracked.txt", filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	add := exec.CommandContext(t.Context(), "git", "-C", dir, "add", "link.txt")
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}

	e := decodeExpression(t, `{$hashFiles: {files: ["*.txt"]}}`)
	got, err := e.Evaluate(t.Context(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("yes"))
	if got != hex.EncodeToString(sum[:]) {
		t.Fatalf("untracked or symlinked content reached the digest: %q", got)
	}
}

// The golden digest pins the whole recipe at once: C collation ("B.txt"
// before "a.txt", which locale and case-insensitive orders both flip), no
// separator between contents, sha256, lowercase hex. A refactor that changes
// any of it computes a reference no CI job ever built — and fails here.
func TestHashFilesGoldenDigestPinsTheRecipe(t *testing.T) {
	dir := checkoutWith(t, map[string]string{
		"B.txt": "two",
		"a.txt": "one",
	})
	e := decodeExpression(t, `{$hashFiles: {files: ["*.txt"]}}`)
	got, err := e.Evaluate(t.Context(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	// sha256("two" + "one"), precomputed.
	if got != "91d338938929ec38e320ba558b6bd8538eae972dce12da64362dd351467c874d" {
		t.Fatalf("the recipe drifted: %q", got)
	}
}

func TestHashFilesRefusesAnEmptyMatch(t *testing.T) {
	dir := checkoutWith(t, map[string]string{"present.txt": "x"})
	e := decodeExpression(t, `{$hashFiles: {files: ["missing/**"]}}`)
	_, err := e.Evaluate(t.Context(), dir, nil)
	if err == nil || !strings.Contains(err.Error(), "no tracked files match") {
		t.Fatalf("an empty match must fail, got %v", err)
	}
}

func TestHashFilesAsksRefuseAboutEveryFile(t *testing.T) {
	dir := checkoutWith(t, map[string]string{
		"ok.txt":     "fine",
		"secret.env": "TOKEN=very",
	})
	e := decodeExpression(t, `{$hashFiles: {files: ["*"]}}`)
	_, err := e.Evaluate(t.Context(), dir, func(rel string) error {
		if rel == "secret.env" {
			return fmt.Errorf("it is a secrets source")
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "secret.env") {
		t.Fatalf("a refused file must fail the evaluation, got %v", err)
	}
}

func TestExpressionDecodeRejects(t *testing.T) {
	deep := strings.Repeat("{$concat: [", 12) + `"x"` + strings.Repeat("]}", 12)
	for name, tc := range map[string]struct {
		document string
		want     string
	}{
		"unknown operator": {`{$upper: "x"}`, "not an expression operator"},
		"two keys":         {`{$const: "a", $concat: ["b"]}`, "exactly one $-operator key"},
		"concat scalar":    {`{$concat: "not a list"}`, "not a list"},
		"const mapping":    {`{$const: {nested: true}}`, "not a string"},
		"sequence":         {`["a", "b"]`, "a string or a single $-operator mapping"},
		"hashFiles extras": {`{$hashFiles: {files: [a], algo: md5}}`, "field algo not found"},
		"too deep":         {deep, "nests deeper"},
		"null":             {`{$concat: [~]}`, "null is not an expression"},
		"aliased item":     {`{$concat: [&a "x", *a]}`, "a YAML alias is not an expression"},
	} {
		t.Run(name, func(t *testing.T) {
			var e Expression
			err := yaml.Unmarshal([]byte(tc.document), &e)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestExpressionValidateRejects(t *testing.T) {
	for name, tc := range map[string]struct {
		document string
		want     string
	}{
		"empty concat":        {`{$concat: []}`, "the list is empty"},
		"no files":            {`{$hashFiles: {files: []}}`, "no files"},
		"absolute glob":       {`{$hashFiles: {files: ["/etc/passwd"]}}`, "absolute"},
		"escaping glob":       {`{$hashFiles: {files: ["../other/**"]}}`, ".. segment"},
		"length too long":     {`{$hashFiles: {files: [a], length: 65}}`, "outside"},
		"length not positive": {`{$hashFiles: {files: [a], length: -1}}`, "outside"},
		"nested failure":      {`{$concat: [{$hashFiles: {files: []}}]}`, "$concat[0]"},
	} {
		t.Run(name, func(t *testing.T) {
			var e Expression
			if err := yaml.Unmarshal([]byte(tc.document), &e); err != nil {
				t.Fatalf("decode: %v", err)
			}
			err := e.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestZeroExpression(t *testing.T) {
	var e Expression
	if !e.IsZero() {
		t.Fatal("an undecoded expression must be zero")
	}
	if err := e.Validate(); err == nil {
		t.Fatal("validating an empty expression must fail")
	}
	if _, err := e.Evaluate(t.Context(), t.TempDir(), nil); err == nil {
		t.Fatal("evaluating an empty expression must fail")
	}
	decoded := decodeExpression(t, `"x"`)
	if decoded.IsZero() {
		t.Fatal("a decoded expression must not be zero")
	}
}
