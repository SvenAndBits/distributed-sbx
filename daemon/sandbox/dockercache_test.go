package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDockerCacheConfig(t *testing.T) {
	cat := testCatalog(t)
	config := []byte(`docker:
  cache:
    images: [postgres:16]
    compose:
      - file: compose.yaml
        profiles: [dev]
        services: [db]
      - file: [compose.yaml, override.yaml]
    exclude: ['^private/']
`)
	cfg, err := Parse(config, cat)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Docker.Cache.Compose[0].File, ComposeFiles{"compose.yaml"}) || len(cfg.Docker.Cache.Compose[1].File) != 2 {
		t.Fatalf("decoded Compose files: %+v", cfg.Docker.Cache)
	}
	for _, test := range []struct{ name, yaml, want string }{
		{"unknown docker", "docker: {enabled: true}", "field enabled"},
		{"unknown cache", "docker: {cache: {imagse: []}}", "field imagse"},
		{"unknown compose", "docker: {cache: {compose: [{file: x, args: []}]}}", "field args"},
		{"regex", "docker: {cache: {exclude: ['[']}}", "docker.cache.exclude[0]"},
		{"image", "docker: {cache: {images: [' bad ']}}", "docker.cache.images[0]"},
		{"reserved image", "docker: {cache: {images: [distributed-build/other]}}", "docker.cache.images[0]"},
		{"relative", "docker: {cache: {compose: [{file: ../x.yaml}]}}", "docker.cache.compose[0].file[0]"},
		{"absolute", "docker: {cache: {compose: [{file: /x.yaml}]}}", "docker.cache.compose[0].file[0]"},
		{"missing file", "docker: {cache: {compose: [{}]}}", "at least one path"},
		{"non-string file", "docker: {cache: {compose: [{file: 123}]}}", "path or list"},
		{"non-string file item", "docker: {cache: {compose: [{file: [123]}]}}", "each path must be a string"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := Parse([]byte(test.yaml), cat)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
	merged, err := Compose(config, []byte("docker: {cache: {images: [redis:7]}}"), cat)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(merged.Docker.Cache, DockerCache{Images: []string{"redis:7"}}) {
		t.Fatalf("hub must replace the entire cache declaration: %+v", merged.Docker.Cache)
	}
	merged, err = Compose(config, []byte("docker: {cache: {images: []}}"), cat)
	if err != nil {
		t.Fatal(err)
	}
	if len(merged.Docker.Cache.Images)+len(merged.Docker.Cache.Compose)+len(merged.Docker.Cache.Exclude) != 0 {
		t.Fatalf("empty hub list must clear the cache: %+v", merged.Docker.Cache)
	}
}

func writeCacheFile(t *testing.T, root, name, content string) {
	t.Helper()
	file := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestResolveCacheRefs(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CACHE_TEST_IMAGE", "node-environment:wrong")
	t.Setenv("CACHE_TEST_NODE_ONLY", "node-environment:wrong")
	writeCacheFile(t, root, "compose/.env", "CACHE_TEST_IMAGE=postgres:16\n")
	writeCacheFile(t, root, "compose/base.yaml", "services:\n  base:\n    image: ${CACHE_TEST_IMAGE}\n")
	writeCacheFile(t, root, "compose/compose.yaml", `services:
  db:
    extends: {file: base.yaml, service: base}
    profiles: [dev]
  buildonly:
    build: .
  excluded:
    image: private/secret:1
  defaulted:
    image: ${CACHE_TEST_NODE_ONLY:-alpine:3}
    env_file: [{path: absent/optional.env, required: false}]
  disabled:
    image: disabled:1
    profiles: [other]
`)
	writeCacheFile(t, root, "compose/override.yaml", "services:\n  defaulted:\n    image: alpine:4\n")
	writeCacheFile(t, root, "included/.env", "INCLUDED_IMAGE=busybox:1\n")
	writeCacheFile(t, root, "included/compose.yaml", "services:\n  included:\n    image: ${INCLUDED_IMAGE}\n")
	writeCacheFile(t, root, "include.yaml", "include: [included/compose.yaml]\n")
	cfg := &Config{Docker: Docker{Cache: DockerCache{
		Images: []string{"redis:7", "postgres:16", "redis:7"},
		Compose: []CacheCompose{
			{File: ComposeFiles{"compose/compose.yaml"}, Profiles: []string{"dev"}},
			{File: ComposeFiles{"include.yaml"}},
		},
		Exclude: []string{`^private/`},
	}}}
	got, err := ResolveCacheRefs(context.Background(), root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"alpine:3", "busybox:1", "postgres:16", "redis:7"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %v, want %v", got, want)
	}
	cfg.Docker.Cache.Compose = []CacheCompose{{File: ComposeFiles{"compose/compose.yaml", "compose/override.yaml"}, Services: []string{"defaulted", "db"}}}
	got, err = ResolveCacheRefs(context.Background(), root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"alpine:4", "postgres:16", "redis:7"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("selected refs = %v, want %v", got, want)
	}
}

func TestResolveCacheRefsRejectsCheckoutSymlinks(t *testing.T) {
	for _, file := range []string{"compose.yaml", ".env"} {
		t.Run(file, func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			writeCacheFile(t, root, "compose.yaml", "services: {db: {image: alpine}}")
			writeCacheFile(t, outside, "outside", "CACHE_TEST_IMAGE=forbidden\n")
			link := filepath.Join(root, file)
			if file == "compose.yaml" {
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(filepath.Join(outside, "outside"), link); err != nil {
				t.Fatal(err)
			}
			cfg := &Config{Docker: Docker{Cache: DockerCache{Compose: []CacheCompose{{File: ComposeFiles{"compose.yaml"}}}}}}
			_, err := ResolveCacheRefs(context.Background(), root, cfg)
			if err == nil || !strings.Contains(err.Error(), "outside checkout") {
				t.Fatalf("error = %v, want outside checkout", err)
			}
		})
	}
}

func TestResolveCacheRefsRejectsOutsidePaths(t *testing.T) {
	for _, test := range []struct{ name, compose string }{
		{"include", "include: [../outside.yaml]"},
		{"extends", "services: {db: {extends: {file: ../outside.yaml, service: db}}}"},
		{"env_file", "services: {db: {image: alpine, env_file: ../outside.yaml}}"},
		{"missing optional env_file", "services: {db: {image: alpine, env_file: [{path: ../missing.env, required: false}]}}"},
		{"include env_file", "include: [{path: inner.yaml, env_file: ../outside.yaml}]"},
		{"include directory", "include: [{path: inner.yaml, project_directory: ..}]"},
		{"symlink include", "include: [escape.yaml]"},
		{"symlink env", "services: {db: {image: alpine, env_file: escape.yaml}}"},
		{"nested include", "include: [nested.yaml]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent := t.TempDir()
			root := filepath.Join(parent, "checkout")
			writeCacheFile(t, parent, "outside.yaml", "services: {db: {image: forbidden:1}}")
			writeCacheFile(t, root, "compose.yaml", test.compose)
			writeCacheFile(t, root, "inner.yaml", "services: {db: {image: alpine}}")
			writeCacheFile(t, root, "nested.yaml", "include: [../outside.yaml]")
			if err := os.Symlink(filepath.Join(parent, "outside.yaml"), filepath.Join(root, "escape.yaml")); err != nil {
				t.Fatal(err)
			}
			cfg := &Config{Docker: Docker{Cache: DockerCache{Compose: []CacheCompose{{File: ComposeFiles{"compose.yaml"}}}}}}
			_, err := ResolveCacheRefs(context.Background(), root, cfg)
			if err == nil || !strings.Contains(err.Error(), "outside checkout") {
				t.Fatalf("error = %v, want outside checkout", err)
			}
		})
	}
}

func TestResolveCacheRefsMissingAndRemote(t *testing.T) {
	root := t.TempDir()
	for _, test := range []struct{ name, compose, want string }{
		{"missing", "include: [missing.yaml]", "missing.yaml"},
		{"remote git", "include: ['https://example.com/repo.git']", "example.com"},
		{"remote OCI", "include: ['oci://example.com/project:tag']", "example.com"},
		{"cycle", "include: [compose.yaml]", "cycle"},
	} {
		t.Run(test.name, func(t *testing.T) {
			writeCacheFile(t, root, "compose.yaml", test.compose)
			cfg := &Config{Docker: Docker{Cache: DockerCache{Compose: []CacheCompose{{File: ComposeFiles{"compose.yaml"}}}}}}
			_, err := ResolveCacheRefs(context.Background(), root, cfg)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestResolveCacheRefsSameFileExtends(t *testing.T) {
	root := t.TempDir()
	writeCacheFile(t, root, "compose.yaml", `services:
  base:
    image: alpine:3
  child:
    extends: {file: compose.yaml, service: base}
`)
	cfg := &Config{Docker: Docker{Cache: DockerCache{Compose: []CacheCompose{{File: ComposeFiles{"compose.yaml"}, Services: []string{"child"}}}}}}
	got, err := ResolveCacheRefs(context.Background(), root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"alpine:3"}) {
		t.Fatalf("refs = %v", got)
	}
}
