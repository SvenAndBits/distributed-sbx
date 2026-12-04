//go:build hostdocker

// The host-Docker build suite: a real docker daemon, a real buildx builder,
// real builds. It runs where docker exists — `make sandbox-build`, and the
// CI job of the same name — and fails loudly anywhere else: the daemon is
// the thing under test, and a skip would be a green tick about nothing.
package dockerbuild

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/buildctx"
)

// builder is the suite's own named builder, so a developer's personal buildx
// state is never touched; the name is stable so CI reuses its cache.
// One builder per run, uniquely named so concurrent runs on one machine
// cannot race a shared container, and removed on the way out so no developer
// machine quietly keeps a cache it never asked for. The price is a
// cold bootstrap per run, which the suite's own timings show is seconds.
var (
	suiteProject = fmt.Sprintf("test-builder-%d", os.Getpid())
	suiteState   string
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "distributed-build-suite-")
	if err != nil {
		panic(err)
	}
	suiteState = dir

	code := m.Run()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	if err := removeTestBuilder(ctx, &Builder{Project: suiteProject, StateDir: dir}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	cancel()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func testConnectionConfig(ctx context.Context, b *Builder) (string, error) {
	config, err := b.isolatedDockerConfig(nil)
	if err != nil {
		return "", err
	}
	connection, err := b.currentConnection(ctx)
	if err == nil {
		err = connection.install(config)
	}
	if err != nil {
		_ = os.RemoveAll(config)
		return "", err
	}
	return config, nil
}

func removeTestBuilder(ctx context.Context, b *Builder) error {
	return b.Remove(ctx)
}

func builder(t *testing.T) *Builder {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatal("this suite needs docker on PATH — it tests the real daemon, and there is none")
	}
	return &Builder{Project: suiteProject, StateDir: suiteState}
}

// checkout writes a real context directory.
func checkout(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return root
}

func build(t *testing.T, files map[string]string) (string, error) {
	t.Helper()
	root := checkout(t, files)
	var contextTar bytes.Buffer
	if _, err := buildctx.Assemble(root, "Dockerfile", nil, buildctx.Exclusions{}, &contextTar); err != nil {
		t.Fatalf("assemble: %v", err)
	}

	dest := filepath.Join(t.TempDir(), "image.oci.tar")
	out, err := os.Create(dest)
	if err != nil {
		t.Fatalf("create the archive destination: %v", err)
	}
	defer func() {
		if err := out.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	_, err = builder(t).Export(ctx, &contextTar, Build{Dockerfile: "Dockerfile"}, out)
	if err == nil {
		if err := out.Sync(); err != nil {
			t.Fatalf("flush the archive: %v", err)
		}
	}
	return dest, err
}

// A minimal Dockerfile builds through the persistent builder into an OCI
// archive the runtime can import: oci-layout and index present, the copied
// file's bytes inside a layer.
func TestABuildProducesAnOCIArchive(t *testing.T) {
	dest, err := build(t, map[string]string{
		"Dockerfile": "FROM scratch\nCOPY hello.txt /hello.txt\n",
		"hello.txt":  "from the project checkout",
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read the archive: %v", err)
	}
	names := map[string]bool{}
	blobs := map[string][]byte{}
	foundContent := false
	reader := tar.NewReader(bytes.NewReader(raw))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read the archive: %v", err)
		}
		names[header.Name] = true
		blob, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read %s: %v", header.Name, err)
		}
		// A layer is an uncompressed tar; the copied file's bytes stand in it as written.
		blobs[header.Name] = blob
		if strings.Contains(header.Name, "blobs/") && bytes.Contains(blob, []byte("from the project checkout")) {
			foundContent = true
		}
	}
	if !names["oci-layout"] || !names["index.json"] {
		t.Fatalf("archive entries = %v, want an OCI layout", names)
	}
	if !foundContent {
		t.Fatal("the copied file's bytes are not in any layer")
	}
	for _, layer := range layerMediaTypes(t, blobs) {
		if layer != "application/vnd.oci.image.layer.v1.tar" {
			t.Fatalf("a layer is %s, want an uncompressed OCI tar", layer)
		}
	}
}

// layerMediaTypes reads the archive's one manifest, through index.json, and
// answers the media type of each of its layers.
func layerMediaTypes(t *testing.T, blobs map[string][]byte) []string {
	t.Helper()
	type descriptor struct {
		Digest    string `json:"digest"`
		MediaType string `json:"mediaType"`
	}
	var index struct {
		Manifests []descriptor `json:"manifests"`
	}
	if err := json.Unmarshal(blobs["index.json"], &index); err != nil || len(index.Manifests) != 1 {
		t.Fatalf("index.json names %d manifests, want 1: %v", len(index.Manifests), err)
	}
	var manifest struct {
		Layers []descriptor `json:"layers"`
	}
	path := "blobs/" + strings.Replace(index.Manifests[0].Digest, ":", "/", 1)
	if err := json.Unmarshal(blobs[path], &manifest); err != nil {
		t.Fatalf("decode the manifest %s: %v", path, err)
	}
	if len(manifest.Layers) == 0 {
		t.Fatal("the manifest names no layers")
	}
	types := make([]string, 0, len(manifest.Layers))
	for _, layer := range manifest.Layers {
		types = append(types, layer.MediaType)
	}
	return types
}

// The refusals hold by construction: a Dockerfile demanding a build secret,
// SSH forwarding, or an insecure entitlement fails in BuildKit's own words,
// because nothing here ever grants one.
func TestHostileDockerfilesFailLoudly(t *testing.T) {
	// Each wanted string is BuildKit's own refusal, captured against the
	// real daemon — never a word the Dockerfile itself contains, which the
	// failure tail echoes and which would keep the assertion green through
	// any failure at all.
	cases := map[string]struct {
		dockerfile string
		want       string
	}{
		"a build secret": {
			dockerfile: "FROM busybox\nRUN --mount=type=secret,id=token,required=true cat /run/secrets/token\n",
			want:       "secret token: not found",
		},
		"ssh forwarding": {
			dockerfile: "FROM busybox\nRUN --mount=type=ssh,required=true true\n",
			want:       "unset ssh forward key",
		},
		"an insecure entitlement": {
			dockerfile: "FROM busybox\nRUN --security=insecure true\n",
			want:       "security.insecure is not allowed",
		},
		"host networking": {
			dockerfile: "FROM busybox\nRUN --network=host true\n",
			want:       "network.host is not allowed",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := build(t, map[string]string{"Dockerfile": c.dockerfile})
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), c.want) {
				t.Fatalf("err = %v, want the refusal %q", err, c.want)
			}
		})
	}
}

// The persistent builder is created without CPU or memory limits and from
// the current buildkitd.toml — visible on the builder itself.
func TestTheBuilderHasTheCurrentConfig(t *testing.T) {
	b := builder(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	config, err := testConnectionConfig(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(config) })
	if err := b.ensure(ctx, config); err != nil {
		t.Fatalf("ensure: %v", err)
	}

	registered, err := b.registration()
	if err != nil {
		t.Fatal(err)
	}
	if len(registered.driverOpts) != 0 {
		t.Fatalf("builder registered with driver options %v, want none", registered.driverOpts)
	}
	written, err := os.ReadFile(b.configPath())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(written, builderConfig()) {
		t.Fatalf("buildkitd.toml =\n%s\nwant\n%s", written, builderConfig())
	}

	// The registration says what was asked; the container says what is
	// enforced. Both, because they can diverge and only the second matters.
	if live := liveLimits(ctx, t, b); live != "0 0" {
		t.Fatalf("live container enforces %q, want no memory and no CPU limit", live)
	}
}

// liveLimits is the memory and CPU quota the builder's container runs under.
func liveLimits(ctx context.Context, t *testing.T, b *Builder) string {
	t.Helper()
	live, err := exec.CommandContext(ctx, "docker", "inspect",
		"--format", "{{.HostConfig.Memory}} {{.HostConfig.CpuQuota}}", "buildx_buildkit_"+b.builderName()+"0").CombinedOutput()
	if err != nil {
		t.Fatalf("inspect the live container: %v\n%s", err, live)
	}
	return strings.TrimSpace(string(live))
}

func containerID(ctx context.Context, t *testing.T, b *Builder) string {
	t.Helper()
	id, err := exec.CommandContext(ctx, "docker", "inspect",
		"--format", "{{.Id}}", "buildx_buildkit_"+b.builderName()+"0").CombinedOutput()
	if err != nil {
		t.Fatalf("inspect the live container: %v\n%s", err, id)
	}
	return strings.TrimSpace(string(id))
}

// A builder an earlier release created — limited to 2 CPUs and 4 GiB, from
// an older buildkitd.toml — is recreated on the next build with no limits,
// and a recreation keeps the cache: a build whose RUN step differs every time
// it runs names the same digest after the builder was replaced.
func TestAnOutdatedBuilderIsRecreatedWithItsCache(t *testing.T) {
	b := &Builder{Project: fmt.Sprintf("test-outdated-%d", os.Getpid()), StateDir: suiteState}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), time.Minute)
		defer done()
		if err := removeTestBuilder(cleanup, b); err != nil {
			t.Error(err)
		}
	})

	config, err := testConnectionConfig(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(config) })
	if err := os.MkdirAll(b.projectState(), 0o700); err != nil {
		t.Fatal(err)
	}
	outdated := "[worker.oci]\n  gc = true\n  [[worker.oci.gcpolicy]]\n    all = true\n    keepBytes = 10737418240\n"
	if err := os.WriteFile(b.configPath(), []byte(outdated), 0o600); err != nil {
		t.Fatal(err)
	}
	create := exec.CommandContext(ctx, "docker", "buildx", "create",
		"--name", b.builderName(), "--driver", "docker-container",
		"--driver-opt", "memory=4g", "--driver-opt", "cpu-quota=200000", "--driver-opt", "cpu-period=100000",
		"--buildkitd-config", b.configPath(), "--bootstrap", buildContextName)
	create.Env = b.dockerEnviron(config)
	if out, err := create.CombinedOutput(); err != nil {
		t.Fatalf("create the outdated builder: %v\n%s", err, out)
	}
	if live := liveLimits(ctx, t, b); live != "4294967296 200000" {
		t.Fatalf("the outdated builder runs under %q, want the old limits", live)
	}

	root := checkout(t, map[string]string{"Dockerfile": "FROM busybox\nRUN date +%s%N > /stamp\n"})
	var contextTar bytes.Buffer
	if _, err := buildctx.Assemble(root, "Dockerfile", nil, buildctx.Exclusions{}, &contextTar); err != nil {
		t.Fatalf("assemble: %v", err)
	}
	first, err := b.Digest(ctx, bytes.NewReader(contextTar.Bytes()), Build{Dockerfile: "Dockerfile"})
	if err != nil {
		t.Fatalf("build on the outdated builder: %v", err)
	}
	if live := liveLimits(ctx, t, b); live != "0 0" {
		t.Fatalf("the recreated builder runs under %q, want no limits", live)
	}

	// Outdated again, by its config alone: the recreation must not cost the cache.
	replaced := containerID(ctx, t, b)
	if err := os.WriteFile(b.configPath(), []byte(outdated), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := b.Digest(ctx, bytes.NewReader(contextTar.Bytes()), Build{Dockerfile: "Dockerfile"})
	if err != nil {
		t.Fatalf("build after the recreation: %v", err)
	}
	if containerID(ctx, t, b) == replaced {
		t.Fatal("the builder with an outdated config was reused, not recreated")
	}
	if second != first {
		t.Fatalf("the build after the recreation names %s, the one before %s: the cache was lost", second, first)
	}
}

// Export supports a streaming writer without owning its storage. This test
// parses a pipe as it arrives; production preparation instead supplies a
// private file and passes the completed archive to `msb image load --input`.
//
// And the two phases name one image: the digest the cache-only phase reports
// is the identity the exported archive carries. That is what lets the node
// look for an unchanged-image cache hit before exporting.
func TestTheArchiveStreamsAndTheDigestNamesIt(t *testing.T) {
	root := checkout(t, map[string]string{
		"Dockerfile": "FROM scratch\nCOPY hello.txt /hello.txt\n",
		"hello.txt":  "streamed, never at rest",
	})
	var contextTar bytes.Buffer
	if _, err := buildctx.Assemble(root, "Dockerfile", nil, buildctx.Exclusions{}, &contextTar); err != nil {
		t.Fatalf("assemble: %v", err)
	}

	pr, pw := io.Pipe()
	indexed := make(chan string, 1)
	readErr := make(chan error, 1)
	go func() {
		var index string
		reader := tar.NewReader(pr)
		for {
			header, err := reader.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				readErr <- err
				// The writer is failed too, so Build cannot block forever
				// feeding a reader that gave up.
				_ = pr.CloseWithError(err)
				return
			}
			if header.Name == "index.json" {
				raw, err := io.ReadAll(reader)
				if err != nil {
					readErr <- err
					_ = pr.CloseWithError(err)
					return
				}
				index = string(raw)
			}
		}
		indexed <- index
		readErr <- nil
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	b := builder(t)
	digest, err := b.Digest(ctx, bytes.NewReader(contextTar.Bytes()), Build{Dockerfile: "Dockerfile"})
	if err != nil {
		t.Fatalf("the cache-only phase: %v", err)
	}
	if !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("the cache-only phase reported no usable digest: %q", digest)
	}
	exported, err := b.Export(ctx, &contextTar, Build{Dockerfile: "Dockerfile"}, pw)
	_ = pw.Close()
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if exported != digest {
		t.Fatalf("the export reported %s where the cache-only phase reported %s", exported, digest)
	}
	if err := <-readErr; err != nil {
		t.Fatalf("read the streamed archive: %v", err)
	}

	index := <-indexed
	if index == "" {
		t.Fatal("the streamed archive carried no index.json")
	}
	var parsed struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal([]byte(index), &parsed); err != nil {
		t.Fatalf("decode index.json: %v", err)
	}
	if len(parsed.Manifests) != 1 {
		t.Fatalf("the index names %d manifests, want 1", len(parsed.Manifests))
	}
	if parsed.Manifests[0].Digest != digest {
		t.Fatalf("the cache-only phase reported %s but the exported archive's manifest is %s",
			digest, parsed.Manifests[0].Digest)
	}
}

func TestTruncatedExportPreservesTheDestinationFailure(t *testing.T) {
	root := checkout(t, map[string]string{
		"Dockerfile": "FROM scratch\nCOPY payload /payload\n",
		"payload":    "an archive truncated by its destination",
	})
	var contextTar bytes.Buffer
	if _, err := buildctx.Assemble(root, "Dockerfile", nil, buildctx.Exclusions{}, &contextTar); err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	want := errors.New("archive destination failed after first bytes")
	consumed := make(chan error, 1)
	go func() {
		var first [1]byte
		_, err := io.ReadFull(reader, first[:])
		consumed <- err
		_ = reader.CloseWithError(want)
	}()
	b := builder(t)
	_, err := b.Export(t.Context(), bytes.NewReader(contextTar.Bytes()), Build{Dockerfile: "Dockerfile"}, writer)
	_ = writer.CloseWithError(err)
	if readErr := <-consumed; readErr != nil {
		t.Fatalf("no archive bytes reached destination: %v", readErr)
	}
	if !errors.Is(err, want) {
		t.Fatalf("export error = %v, want destination failure", err)
	}
}

// The build's ARG values and stage selection reach BuildKit: the base is
// named only through --build-arg, and the final stage copies a file the
// checkout does not have, so the build succeeds only when --target stops at
// the wanted stage. A build that dropped either flag fails.
func TestBuildArgsAndTargetReachBuildKit(t *testing.T) {
	root := checkout(t, map[string]string{
		"Dockerfile": "ARG BASE\nFROM ${BASE} AS wanted\nCOPY hello.txt /hello.txt\nFROM scratch AS broken\nCOPY absent.txt /absent.txt\n",
		"hello.txt":  "arged",
	})
	var contextTar bytes.Buffer
	if _, err := buildctx.Assemble(root, "Dockerfile", nil, buildctx.Exclusions{}, &contextTar); err != nil {
		t.Fatalf("assemble: %v", err)
	}
	dest, err := os.Create(filepath.Join(t.TempDir(), "image.oci.tar"))
	if err != nil {
		t.Fatalf("create the archive destination: %v", err)
	}
	defer func() {
		if err := dest.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	if _, err := builder(t).Export(ctx, &contextTar, Build{
		Dockerfile: "Dockerfile", Args: map[string]string{"BASE": "scratch"}, Target: "wanted",
	}, dest); err != nil {
		t.Fatalf("build: %v", err)
	}
}
