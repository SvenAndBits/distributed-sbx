package buildctx

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestExternalRecipeOverridesCheckoutWithoutWriting(t *testing.T) {
	for _, tc := range []struct{ name, local, ignore string }{
		{name: "absent", ignore: "recipes\n"},
		{name: "ignored file", local: "FROM local.invalid/base\n", ignore: "recipes\n"},
		{name: "ignored symlink", local: "->missing", ignore: "recipes\n"},
		{name: "included file", local: "FROM local.invalid/base\n"},
		{name: "included symlink", local: "->missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := tc.local
			files := map[string]string{"payload": "checkout", ".dockerignore": tc.ignore}
			if local != "" {
				files["recipes/Buildfile"] = local
			}
			root := checkout(t, files)
			recipe := []byte("FROM scratch\nCOPY payload /payload\n")
			var out bytes.Buffer
			summary, err := Assemble(root, "recipes/Buildfile", recipe, Exclusions{}, &out)
			if err != nil {
				t.Fatal(err)
			}
			if summary.Files != 3 || summary.Bytes != int64(len(recipe)+len(files["payload"])+len(files[".dockerignore"])) {
				t.Fatalf("summary = %+v", summary)
			}
			seen := map[string]bool{}
			reader := tar.NewReader(&out)
			for {
				header, err := reader.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if seen[header.Name] {
					t.Fatalf("duplicate tar name %s", header.Name)
				}
				seen[header.Name] = true
				if header.Name == "recipes/Buildfile" {
					got, err := io.ReadAll(reader)
					if err != nil || !bytes.Equal(got, recipe) || header.Typeflag != tar.TypeReg {
						t.Fatalf("recipe = %q, header = %+v, error = %v", got, header, err)
					}
				}
			}
			if !seen["recipes/Buildfile"] {
				t.Fatal("recipe absent")
			}
			destination := filepath.Join(root, "recipes", "Buildfile")
			switch local {
			case "":
				if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("checkout destination was created: %v", err)
				}
			case "->missing":
				if target, err := os.Readlink(destination); err != nil || target != "missing" {
					t.Fatalf("checkout symlink changed: %q, %v", target, err)
				}
			default:
				if got, err := os.ReadFile(destination); err != nil || string(got) != local {
					t.Fatalf("checkout recipe changed: %q, %v", got, err)
				}
			}
		})
	}
}

func TestExternalRecipeRejectsInvalidDestinationsAndSizes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		files  map[string]string
		path   string
		forced Exclusions
		recipe []byte
	}{
		{name: "denied file", path: "Dockerfile", forced: Exclusions{Files: []string{"Dockerfile"}}},
		{name: "denied directory", path: "private/Dockerfile", forced: Exclusions{Dirs: []string{"private"}}},
		{name: "git", path: ".git/Dockerfile"},
		{name: "escape", path: "../Dockerfile"},
		{name: "absolute", path: "/Dockerfile"},
		{name: "directory", path: "Dockerfile", files: map[string]string{"Dockerfile/": ""}},
		{name: "link ancestor", path: "recipes/Dockerfile", files: map[string]string{"recipes": "->missing"}},
		{name: "file ancestor", path: "recipes/Dockerfile", files: map[string]string{"recipes": "file"}},
		{name: "empty", path: "Dockerfile", recipe: []byte{}},
		{name: "oversized", path: "Dockerfile", recipe: make([]byte, MaxDockerfileBytes+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.recipe == nil {
				tc.recipe = []byte("FROM scratch\n")
			}
			if _, err := Assemble(checkout(t, tc.files), tc.path, tc.recipe, tc.forced, io.Discard); err == nil {
				t.Fatal("invalid external recipe accepted")
			}
		})
	}
}

func TestExternalRecipeCountsTowardContextLimit(t *testing.T) {
	root := checkout(t, nil)
	file, err := os.Create(filepath.Join(root, "large"))
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(MaxContextBytes); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Assemble(root, "Dockerfile", []byte("FROM scratch\n"), Exclusions{}, io.Discard); err == nil {
		t.Fatal("external recipe was not counted toward context limit")
	}
}

func TestExternalRecipeAtSizeLimit(t *testing.T) {
	recipe := bytes.Repeat([]byte("#"), MaxDockerfileBytes)
	var out bytes.Buffer
	summary, err := Assemble(checkout(t, nil), "Dockerfile", recipe, Exclusions{}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Files != 1 || summary.Bytes != MaxDockerfileBytes {
		t.Fatalf("summary = %+v", summary)
	}
	if got := entries(t, &out)["Dockerfile"]; got != string(recipe) {
		t.Fatal("recipe bytes changed")
	}
}

func TestExternalRecipeDoesNotBypassCredentialAliasDenial(t *testing.T) {
	root := checkout(t, map[string]string{"secret.env": "credential"})
	if err := os.Link(filepath.Join(root, "secret.env"), filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	_, err := Assemble(root, "Dockerfile", []byte("FROM scratch\n"), Exclusions{Files: []string{"secret.env"}}, io.Discard)
	if err == nil {
		t.Fatal("external recipe weakened credential hard-link exclusion")
	}
}
