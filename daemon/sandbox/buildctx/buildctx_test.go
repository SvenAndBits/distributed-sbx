package buildctx

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// checkout builds a real directory tree from a map of relative path → content.
// A value of "->target" makes a symlink; a trailing slash makes a directory.
func checkout(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if strings.HasSuffix(rel, "/") {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", rel, err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if target, isLink := strings.CutPrefix(content, "->"); isLink {
			if err := os.Symlink(target, p); err != nil {
				t.Fatalf("symlink %s: %v", rel, err)
			}
			continue
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return root
}

// entries reads back what the tar carries: name → content ("" for dirs and
// links).
func entries(t *testing.T, raw *bytes.Buffer) map[string]string {
	t.Helper()
	got := map[string]string{}
	reader := tar.NewReader(raw)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read the context: %v", err)
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read %s: %v", header.Name, err)
		}
		got[header.Name] = string(content)
	}
	return got
}

// The whole promise in one pass: ignore rules apply, forced denials hold and
// cannot be re-included, .git never enters, and the Dockerfile does.
func TestAssembleFiltersExactlyAsPromised(t *testing.T) {
	t.Parallel()

	root := checkout(t, map[string]string{
		".dockerignore":         "node_modules\n*.log\n!keep.log\n.env\n",
		"Dockerfile":            "FROM scratch\n",
		"main.go":               "package main\n",
		"node_modules/dep/x.js": "ignored",
		"debug.log":             "ignored",
		"keep.log":              "re-included by the project",
		".git/config":           "never",
		".env":                  "forced out, and the ignore agrees",
		"secrets/prod.env":      "forced out by secrets.sources",
		"src/creds-helper.sh":   "forced out by the helper rule",
		"docs/readme.md":        "kept",
	})

	var out bytes.Buffer
	summary, err := Assemble(root, "Dockerfile", nil, Exclusions{
		Files: []string{"secrets/prod.env", "src/creds-helper.sh", ".env"},
	}, &out)
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}

	got := entries(t, &out)
	for _, want := range []string{"Dockerfile", "main.go", "keep.log", "docs/readme.md", ".dockerignore"} {
		if _, ok := got[want]; !ok {
			t.Errorf("the context is missing %s: %v", want, keysOf(got))
		}
	}
	for name := range got {
		for _, never := range []string{"node_modules", ".git", "debug.log", ".env", "prod.env", "creds-helper"} {
			if strings.Contains(name, never) {
				t.Errorf("the context carries the excluded %s", name)
			}
		}
	}
	if summary.Files == 0 || summary.Bytes == 0 {
		t.Fatalf("summary = %+v", summary)
	}
}

// A project ignore rule cannot re-include a forced denial: `!` wins against
// .dockerignore, never against the denial list.
func TestForcedDenialsCannotBeReincluded(t *testing.T) {
	t.Parallel()

	root := checkout(t, map[string]string{
		".dockerignore": "!.env\n!.git\n",
		"Dockerfile":    "FROM scratch\n",
		".env":          "still out",
		".git/config":   "still out",
	})

	var out bytes.Buffer
	if _, err := Assemble(root, "Dockerfile", nil, Exclusions{Files: []string{".env"}}, &out); err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	got := entries(t, &out)
	if _, ok := got[".env"]; ok {
		t.Fatal("a project rule re-included a forced denial")
	}
	for name := range got {
		if strings.HasPrefix(name, ".git") {
			t.Fatalf(".git entered the context as %s", name)
		}
	}
}

// A symlink is carried as a link with its literal target, wherever it points:
// outside the checkout, at denied content, at nothing at all. None of these
// aliases content into the context — the tar holds the target text, not the
// target — so none rejects the build, exactly as Docker carries them.
func TestSymlinksAreCarriedAsLinks(t *testing.T) {
	t.Parallel()

	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	root := checkout(t, map[string]string{
		"Dockerfile":   "FROM scratch\n",
		"secret.env":   "denied",
		"lib/real.txt": "content",
		"escape":       "->" + outside,
		"alias":        "->secret.env",
		"shortcut":     "->lib/real.txt",
		"dangling":     "->never/exists",
	})
	var out bytes.Buffer
	if _, err := Assemble(root, "Dockerfile", nil, Exclusions{Files: []string{"secret.env"}}, &out); err != nil {
		t.Fatalf("links: %v", err)
	}
	got := links(t, &out)
	if _, ok := got["secret.env"]; ok {
		t.Fatal("the denied file entered the context")
	}
	for name, target := range map[string]string{
		"escape":   outside,
		"alias":    "secret.env",
		"shortcut": "lib/real.txt",
		"dangling": "never/exists",
	} {
		if got[name] != target {
			t.Fatalf("%s -> %q, want a link to %q", name, got[name], target)
		}
	}
}

// links reads the context's symlink entries: name to link target. Every
// other entry is present with an empty target, so absence is telling.
func links(t *testing.T, raw *bytes.Buffer) map[string]string {
	t.Helper()
	got := map[string]string{}
	reader := tar.NewReader(raw)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read the context: %v", err)
		}
		if header.Typeflag == tar.TypeSymlink {
			got[header.Name] = header.Linkname
		} else {
			got[header.Name] = ""
		}
	}
	return got
}

// A hard link of a denied file rejects the build wherever the alias sits.
func TestHardLinkAliasesRejectTheBuild(t *testing.T) {
	t.Parallel()

	root := checkout(t, map[string]string{
		"Dockerfile": "FROM scratch\n",
		"secret.env": "denied",
	})
	if err := os.Link(filepath.Join(root, "secret.env"), filepath.Join(root, "innocent.txt")); err != nil {
		t.Fatalf("hard link: %v", err)
	}

	var out bytes.Buffer
	if _, err := Assemble(root, "Dockerfile", nil, Exclusions{Files: []string{"secret.env"}}, &out); err == nil ||
		!strings.Contains(err.Error(), "another name for the denied") {
		t.Fatalf("err = %v", err)
	}
}

// The Dockerfile has to survive the filtering as a regular file: excluded,
// denied, missing or a symlink all refuse.
func TestTheDockerfileMustBeAnIncludedRegularFile(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		files      map[string]string
		dockerfile string
		forced     Exclusions
	}{
		"missing": {
			files:      map[string]string{"main.go": "x"},
			dockerfile: "Dockerfile",
		},
		"excluded by the project": {
			files:      map[string]string{".dockerignore": "Dockerfile\n", "Dockerfile": "FROM scratch\n"},
			dockerfile: "Dockerfile",
		},
		"denied": {
			files:      map[string]string{"Dockerfile": "FROM scratch\n"},
			dockerfile: "Dockerfile",
			forced:     Exclusions{Files: []string{"Dockerfile"}},
		},
		"a symlink": {
			files:      map[string]string{"real": "FROM scratch\n", "Dockerfile": "->real"},
			dockerfile: "Dockerfile",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			if _, err := Assemble(checkout(t, c.files), c.dockerfile, nil, c.forced, &out); err == nil ||
				!strings.Contains(err.Error(), "not an included regular file") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// A malformed ignore rule fails the assembly rather than half-filtering.
func TestAMalformedIgnoreRuleFails(t *testing.T) {
	t.Parallel()

	root := checkout(t, map[string]string{
		".dockerignore": "[\n",
		"Dockerfile":    "FROM scratch\n",
	})
	var out bytes.Buffer
	if _, err := Assemble(root, "Dockerfile", nil, Exclusions{}, &out); err == nil ||
		!strings.Contains(err.Error(), ".dockerignore") {
		t.Fatalf("err = %v", err)
	}
}

func keysOf(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// The post-exclusion context is bounded: a checkout that does not fit fails
// before the oversized file is ever copied.
func TestTheContextIsBounded(t *testing.T) {
	t.Parallel()

	root := checkout(t, map[string]string{"Dockerfile": "FROM scratch\n"})
	huge, err := os.Create(filepath.Join(root, "dataset.bin"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// Sparse: the apparent size is what the bound counts, and the check runs
	// before the copy, so no gigabyte is ever read.
	if err := huge.Truncate(MaxContextBytes + 1); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if err := huge.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	var out bytes.Buffer
	if _, err := Assemble(root, "Dockerfile", nil, Exclusions{}, &out); err == nil ||
		!strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("err = %v", err)
	}
}

// A denied directory denies its subtree — and its files' identities: a hard
// link out of a denied directory is caught by the stat-only inode walk.
func TestADeniedDirectoryDeniesItsSubtreeAndItsAliases(t *testing.T) {
	t.Parallel()

	root := checkout(t, map[string]string{
		"Dockerfile":         "FROM scratch\n",
		"private/keys/id_ed": "denied subtree",
		"private/notes.txt":  "denied subtree",
		"kept.txt":           "kept",
	})
	if err := os.Link(filepath.Join(root, "private", "keys", "id_ed"),
		filepath.Join(root, "leaked.txt")); err != nil {
		t.Fatalf("hard link: %v", err)
	}

	var out bytes.Buffer
	if _, err := Assemble(root, "Dockerfile", nil, Exclusions{Dirs: []string{"private"}}, &out); err == nil ||
		!strings.Contains(err.Error(), "another name for the denied private/keys/id_ed") {
		t.Fatalf("err = %v", err)
	}

	if err := os.Remove(filepath.Join(root, "leaked.txt")); err != nil {
		t.Fatalf("remove the alias: %v", err)
	}
	out.Reset()
	if _, err := Assemble(root, "Dockerfile", nil, Exclusions{Dirs: []string{"private"}}, &out); err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	for name := range entries(t, &out) {
		if strings.HasPrefix(name, "private") {
			t.Fatalf("the denied subtree entered as %s", name)
		}
	}
}

// The context is deterministic: two assemblies of the same tree are byte for
// byte the same, which is what the builder's cache stands on.
func TestTheContextIsDeterministic(t *testing.T) {
	t.Parallel()

	root := checkout(t, map[string]string{
		"Dockerfile": "FROM scratch\n",
		"a/one.txt":  "1",
		"b/two.txt":  "2",
		"link":       "->a/one.txt",
	})

	var first, second bytes.Buffer
	if _, err := Assemble(root, "Dockerfile", nil, Exclusions{}, &first); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := Assemble(root, "Dockerfile", nil, Exclusions{}, &second); err != nil {
		t.Fatalf("second: %v", err)
	}
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("two assemblies of the same tree differ")
	}
}

// Docker's leading-slash form works because the dependency's own reader
// strips it — the divergence a hand-rolled reader had.
func TestALeadingSlashIgnoreRuleExcludes(t *testing.T) {
	t.Parallel()

	root := checkout(t, map[string]string{
		".dockerignore":     "/node_modules\n",
		"Dockerfile":        "FROM scratch\n",
		"node_modules/x.js": "excluded by the rooted form",
	})
	var out bytes.Buffer
	if _, err := Assemble(root, "Dockerfile", nil, Exclusions{}, &out); err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	for name := range entries(t, &out) {
		if strings.Contains(name, "node_modules") {
			t.Fatalf("the rooted rule was ignored: %s entered", name)
		}
	}
}
