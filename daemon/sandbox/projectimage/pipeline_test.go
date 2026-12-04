//go:build hostdocker

// The pipeline against real host Docker — `make sandbox-build`, and the CI
// job of the same name. The importer at the far end is a recording stub
// reached through MSB_PATH: the real one needs the fork runtime, and is
// proven by runtime_test.go where that runtime exists. What this file proves
// is context assembly, completed-file handoff, operation-owned cleanup and
// independent linked toolchain layers across destination-base changes.
package projectimage

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/buildctx"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/dockerbuild"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// One builder per run, like dockerbuild's own suite and for its reasons:
// uniquely named so concurrent runs cannot race a shared container, and
// removed on the way out so the CI machine that runs this on every pull
// request does not collect a BuildKit container per test.
var (
	suiteProject = fmt.Sprintf("github.com-%d-projectimage-test", os.Getpid())
	suiteState   string
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "distributed-projectimage-suite-")
	if err != nil {
		panic(err)
	}
	suiteState = dir

	code := m.Run()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	if err := (&dockerbuild.Builder{Project: suiteProject, StateDir: dir}).Remove(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	cancel()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func builder(t *testing.T) *Builder {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatal("this suite needs docker on PATH — it tests the real daemon, and there is none")
	}
	b, err := New(dockerbuild.Builder{StateDir: suiteState}, filepath.Join(t.TempDir(), "staging"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// incompressible is a payload gzip cannot shrink, so the archive it lands in
// is larger than a kernel pipe buffer and a stage downstream is provably
// still reading when its neighbour fails.
func incompressible(size int) string {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a fixed, reproducible payload
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(r.IntN(256))
	}
	return string(b)
}

func checkout(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return root
}

// stubMSB records arguments and optionally copies the completed --input file.
// Stdin must be empty; import reads the caller-owned archive directly.
func stubMSB(t *testing.T, consume bool, body string) (argsFile, stdinFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	stdinFile = filepath.Join(dir, "stdin")
	bin := filepath.Join(dir, "msb")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >" + argsFile + "\n"
	script += "test -z \"$(cat)\" || exit 92\n"
	script += "test \"$6\" = --input && test -f \"$7\" || exit 93\n"
	if consume {
		script += "cat \"$7\" >" + stdinFile + "\n"
	}
	script += body
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatalf("write the stub: %v", err)
	}
	t.Setenv(setup.MSBPathEnv, bin)
	return argsFile, stdinFile
}

// A build's archive reaches the importer whole, under the topic's
// reference, and the digest Build returns is the manifest the archive
// carries.
func exportAndImport(ctx context.Context, b *Builder, request Request, ref string) (err error) {
	archive, err := b.Export(ctx, request)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, archive.Close()) }()
	return b.Import(ctx, ref, archive.Path, request.Progress)
}

func TestTheArchiveReachesTheImporterUnderTheReference(t *testing.T) {
	argsFile, stdinFile := stubMSB(t, true, "exit 0\n")

	root := checkout(t, map[string]string{
		"Dockerfile": "FROM scratch\nCOPY hello.txt /hello.txt\n",
		"hello.txt":  "built from the project checkout",
		".env":       "SECRET=never-in-an-image",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	request := Request{Project: suiteProject, Checkout: root, Dockerfile: "Dockerfile"}
	b := builder(t)
	digest, err := b.Digest(ctx, request)
	if err != nil {
		t.Fatalf("the cache-only phase: %v", err)
	}
	if !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("digest = %q", digest)
	}
	if _, err := os.Stat(argsFile); err == nil {
		t.Fatal("the cache-only phase reached the importer")
	}
	if err := exportAndImport(ctx, b, request, "distributed-build/tpc_test:latest"); err != nil {
		t.Fatalf("export: %v", err)
	}
	assertStagingEmpty(t, b)

	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read the importer's arguments: %v", err)
	}
	if !strings.HasPrefix(string(args), "image load --tag distributed-build/tpc_test:latest --quiet --input ") {
		t.Fatalf("importer arguments = %q", args)
	}
	path := strings.TrimSpace(strings.SplitN(string(args), " --input ", 2)[1])
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("archive remains after import: %v", err)
	}

	archive, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatalf("read what the importer received: %v", err)
	}
	var index string
	reader := tar.NewReader(bytes.NewReader(archive))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("the importer received something that is not a tar: %v", err)
		}
		if header.Name == "index.json" {
			raw, err := io.ReadAll(reader)
			if err != nil {
				t.Fatalf("read index.json: %v", err)
			}
			index = string(raw)
		}
	}
	if !strings.Contains(index, digest) {
		t.Fatalf("the archive's index does not name the reported digest %s:\n%s", digest, index)
	}
}

// Export reports the completed archive's own identity independently of a probe.
func TestAnExportNamesItsActualDigest(t *testing.T) {
	_, stdinFile := stubMSB(t, true, "exit 0\n")

	root := checkout(t, map[string]string{
		"Dockerfile": "FROM scratch\nCOPY hello.txt /hello.txt\n",
		"hello.txt":  "exported under a digest nobody reported",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	request := Request{Project: suiteProject, Checkout: root, Dockerfile: "Dockerfile"}
	b := builder(t)
	digest, err := b.Digest(ctx, request)
	if err != nil {
		t.Fatalf("the cache-only phase: %v", err)
	}
	completed, err := b.Export(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := completed.Close(); err != nil {
			t.Error(err)
		}
	}()
	if completed.Digest != digest {
		t.Fatalf("export digest = %s, want %s", completed.Digest, digest)
	}
	if err := b.Import(ctx, "distributed-build/tpc_export:latest", completed.Path, nil); err != nil {
		t.Fatal(err)
	}

	archive, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatalf("read what the importer received: %v", err)
	}
	reader := tar.NewReader(bytes.NewReader(archive))
	indexed := false
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("the importer received a truncated archive: %v", err)
		}
		indexed = indexed || header.Name == "index.json"
	}
	if !indexed {
		t.Fatal("the importer received an archive without its index")
	}
}

// These controlled, scratch-derived bases have different filesystem layers and
// PATHs. Real exports through Builder prove composition, not Nix functionality;
// a VM boot adds no coverage of the linked-layer identities checked here.
func TestLinkedToolchainLayersSurviveBaseChanges(t *testing.T) {
	recipe, err := os.ReadFile("testdata/composition/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	root := checkout(t, map[string]string{
		"Dockerfile":          string(recipe),
		"base-a":              "first base filesystem",
		"base-b":              "different base filesystem",
		"nix/store/tool":      "prepared tool A",
		"home-devbox/profile": "retained profile",
		"code/root":           "prepared GC root",
		"devbox":              "prepared devbox binary",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	b := builder(t)
	export := func(base, target string) compositionImage {
		t.Helper()
		archive, err := b.Export(ctx, Request{
			Project: suiteProject, Checkout: root, Dockerfile: "Dockerfile",
			Args: map[string]string{"BASE": base}, Target: target,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := archive.Close(); err != nil {
				t.Error(err)
			}
		}()
		info, err := os.Stat(archive.Path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() == 0 {
			t.Fatal("composition must still transfer a nonempty OCI archive")
		}
		t.Logf("%s/%s exported %d bytes", base, target, info.Size())
		return readCompositionImage(t, archive)
	}
	baseA, baseB := export("base-a", "base-a"), export("base-b", "base-b")
	if len(baseA.layers) == 0 || len(baseB.layers) == 0 || slices.Equal(baseA.layers, baseB.layers) {
		t.Fatal("fixture requires two different, nonempty base layer sequences")
	}
	if baseA.files["base"].body != "first base filesystem" || baseB.files["base"].body != "different base filesystem" {
		t.Fatal("fixture did not export both distinct base payloads")
	}
	for name, base := range map[string]compositionImage{"base-a": baseA, "base-b": baseB} {
		if !slices.Equal(base.config.Env, []string{"PATH=/" + name + "/bin:/usr/bin"}) || base.config.WorkingDir != "/home/agent" {
			t.Fatalf("%s fixture has unexpected environment/workdir: %+v", name, base.config)
		}
	}
	first, rebased := export("base-a", "composed"), export("base-b", "composed")
	assertComposition := func(image, base compositionImage) []string {
		t.Helper()
		const payloadLayers = 4
		if len(image.layers) != len(base.layers)+payloadLayers || !slices.Equal(image.layers[:len(base.layers)], base.layers) {
			t.Fatalf("composition replaced base layers: got %v, base %v", image.layers, base.layers)
		}
		if image.config.User != base.config.User || image.config.User != "agent" || image.config.WorkingDir != base.config.WorkingDir {
			t.Fatalf("composition changed base user/workdir: got %+v, base %+v", image.config, base.config)
		}
		for _, value := range []string{
			"PATH=/home/devbox/.nix-profile/bin:" + strings.TrimPrefix(base.config.Env[0], "PATH="),
			"NIX_CACHE_HOME=/home/devbox/.cache/nix",
			"NIX_SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt",
		} {
			if !slices.Contains(image.config.Env, value) {
				t.Fatalf("composition environment %v lacks %s", image.config.Env, value)
			}
		}
		for _, name := range []string{"nix/", "nix/store/", "nix/store/tool", "home/devbox/", "home/devbox/profile", "code/", "code/root"} {
			file, ok := image.files[name]
			if !ok || file.uid != 1000 || file.gid != 1000 {
				t.Fatalf("%s ownership = %+v, present=%v; want 1000:1000", name, file, ok)
			}
		}
		if image.files["usr/local/bin/devbox"].body != "prepared devbox binary" {
			t.Fatal("composition lost the devbox binary")
		}
		return image.layers[len(base.layers):]
	}
	firstPayload := assertComposition(first, baseA)
	rebasedPayload := assertComposition(rebased, baseB)
	for i, layer := range firstPayload {
		if slices.Contains(firstPayload[:i], layer) || slices.Contains(baseA.layers, layer) {
			t.Fatalf("fixture requires distinct base and payload layers: %v, %v", baseA.layers, firstPayload)
		}
	}
	if !slices.Equal(firstPayload, rebasedPayload) {
		t.Fatalf("base-only swap changed linked payload layers: %v != %v", firstPayload, rebasedPayload)
	}
	if first.files["nix/store/tool"].body != "prepared tool A" || rebased.files["nix/store/tool"].body != "prepared tool A" {
		t.Fatal("base-only swap lost the original tool payload")
	}
	if err := os.WriteFile(filepath.Join(root, "nix/store/tool"), []byte("prepared tool B"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed := export("base-b", "composed")
	changedPayload := assertComposition(changed, baseB)
	if changed.files["nix/store/tool"].body != "prepared tool B" || changedPayload[0] == rebasedPayload[0] {
		t.Fatal("changed Nix payload did not change its linked layer and bytes")
	}
	if !slices.Equal(changedPayload[1:], rebasedPayload[1:]) {
		t.Fatalf("Nix-only change replaced independent payload layers: %v != %v", changedPayload, rebasedPayload)
	}
	assertStagingEmpty(t, b)
}

type compositionDescriptor struct {
	Digest    string `json:"digest"`
	MediaType string `json:"mediaType"`
}

type compositionConfig struct {
	User       string
	WorkingDir string
	Env        []string
}

type compositionFile struct {
	body     string
	uid, gid int
}

type compositionImage struct {
	layers []string
	config compositionConfig
	files  map[string]compositionFile
}

func readCompositionImage(t *testing.T, archive *Archive) compositionImage {
	t.Helper()
	file, err := os.Open(archive.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	}()
	blobs := map[string][]byte{}
	reader := tar.NewReader(file)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		blobs[header.Name], err = io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
	}
	var index struct{ Manifests []compositionDescriptor }
	if err := json.Unmarshal(blobs["index.json"], &index); err != nil {
		t.Fatal(err)
	}
	if len(index.Manifests) != 1 || index.Manifests[0].Digest != archive.Digest {
		t.Fatalf("archive index does not identify the completed export: %+v, %s", index, archive.Digest)
	}
	blob := func(digest string) []byte {
		return blobs["blobs/"+strings.ReplaceAll(digest, ":", "/")]
	}
	var manifest struct {
		Config compositionDescriptor
		Layers []compositionDescriptor
	}
	if err := json.Unmarshal(blob(archive.Digest), &manifest); err != nil {
		t.Fatal(err)
	}
	var config struct {
		Config compositionConfig
		RootFS struct {
			DiffIDs []string `json:"diff_ids"`
		}
	}
	if err := json.Unmarshal(blob(manifest.Config.Digest), &config); err != nil {
		t.Fatal(err)
	}
	image := compositionImage{config: config.Config, files: map[string]compositionFile{}}
	for _, layer := range manifest.Layers {
		if layer.MediaType != "application/vnd.oci.image.layer.v1.tar" {
			t.Fatalf("production export did not use uncompressed OCI layers: %s", layer.MediaType)
		}
		image.layers = append(image.layers, layer.Digest)
		reader := tar.NewReader(bytes.NewReader(blob(layer.Digest)))
		for {
			header, err := reader.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			image.files[header.Name] = compositionFile{body: string(body), uid: header.Uid, gid: header.Gid}
		}
	}
	if !slices.Equal(image.layers, config.RootFS.DiffIDs) {
		t.Fatalf("uncompressed layer digests differ from rootfs diff IDs: %v != %v", image.layers, config.RootFS.DiffIDs)
	}
	return image
}

// The forced denials hold through the pipeline: a file the request excludes
// is not in the context, so a Dockerfile that copies it fails in BuildKit's
// words rather than baking the node's input into an image.
func TestAnExcludedFileIsNotThereToCopy(t *testing.T) {
	stubMSB(t, true, "exit 0\n")
	root := checkout(t, map[string]string{
		"Dockerfile": "FROM scratch\nCOPY .env /env\n",
		".env":       "SECRET=never-in-an-image",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	request := Request{Project: suiteProject, Checkout: root, Dockerfile: "Dockerfile"}
	b := builder(t)
	_, err := b.Digest(ctx, request)
	if err != nil {
		t.Fatalf("the cache-only phase: %v", err)
	}
	err = exportAndImport(ctx, b, request, "distributed-build/tpc_excluded:latest")
	if err != nil {
		t.Fatalf("with nothing excluded the copy must work: %v", err)
	}

	err = exportAndImport(ctx, builder(t), Request{
		Project:    suiteProject,
		Checkout:   root,
		Dockerfile: "Dockerfile",
		Exclusions: buildctx.Exclusions{Files: []string{".env"}},
	}, "distributed-build/tpc_excluded:latest")
	if err == nil {
		t.Fatal("copying an excluded file built")
	}
	if !strings.Contains(err.Error(), "the Dockerfile build failed") || !strings.Contains(err.Error(), ".env") {
		t.Fatalf("the failure does not name the build and the missing file: %v", err)
	}
}

// Import failure retains the importer's cause and removes the completed file.
func TestADeadImporterDoesNotHangTheBuild(t *testing.T) {
	stubMSB(t, false, "echo 'the runtime cache is read-only' >&2\nexit 7\n")
	root := checkout(t, map[string]string{
		"Dockerfile": "FROM scratch\nCOPY payload /payload\n",
		"payload":    incompressible(4 << 20),
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	request := Request{Project: suiteProject, Checkout: root, Dockerfile: "Dockerfile"}
	b := builder(t)
	_, err := b.Digest(ctx, request)
	if err != nil {
		t.Fatalf("the cache-only phase: %v", err)
	}
	err = exportAndImport(ctx, b, request, "distributed-build/tpc_dead:latest")
	if err == nil {
		t.Fatal("a dead importer did not fail the build")
	}
	if ctx.Err() != nil {
		t.Fatalf("the build hung until the test's own deadline: %v", err)
	}
	if !strings.Contains(err.Error(), "the runtime cache is read-only") {
		t.Fatalf("the failure lost the importer's words: %v", err)
	}
	assertStagingEmpty(t, b)
}

func assertStagingEmpty(t *testing.T, b *Builder) {
	t.Helper()
	entries, err := os.ReadDir(b.staging)
	if err != nil || len(entries) != 0 {
		t.Fatalf("owned staging remains: %v, %v", entries, err)
	}
}

func TestFailedExportNeverStartsImport(t *testing.T) {
	args, _ := stubMSB(t, true, "exit 0\n")
	b := builder(t)
	root := checkout(t, map[string]string{"Dockerfile": "FROM scratch\nCOPY absent /absent\n"})
	err := exportAndImport(t.Context(), b, Request{Project: suiteProject, Checkout: root, Dockerfile: "Dockerfile"}, "distributed-build/tpc_failed:latest")
	if err == nil || !strings.Contains(err.Error(), "Dockerfile build failed") {
		t.Fatalf("export failure = %v", err)
	}
	if _, err := os.Stat(args); !os.IsNotExist(err) {
		t.Fatalf("import started after failed export: %v", err)
	}
	assertStagingEmpty(t, b)
}

func TestCancelledExportNeverStartsImport(t *testing.T) {
	args, _ := stubMSB(t, true, "exit 0\n")
	b := builder(t)
	root := checkout(t, map[string]string{"Dockerfile": "FROM scratch\nCOPY payload /payload\n", "payload": incompressible(4 << 20)})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	exporting := false
	request := Request{Project: suiteProject, Checkout: root, Dockerfile: "Dockerfile", Progress: func(line string) {
		if strings.Contains(line, "exporting to oci image format") {
			exporting = true
			cancel()
		}
	}}
	err := exportAndImport(ctx, b, request, "distributed-build/tpc_cancel_export:latest")
	if !exporting || !errors.Is(err, context.Canceled) {
		t.Fatalf("export cancellation = %v, exporting=%v", err, exporting)
	}
	if _, err := os.Stat(args); !os.IsNotExist(err) {
		t.Fatalf("import started after cancelled export: %v", err)
	}
	assertStagingEmpty(t, b)
}

func TestCancelledImportRemovesItsCompletedArchive(t *testing.T) {
	args, _ := stubMSB(t, true, "echo import-ready >&2\nkill -STOP $$\n")
	b := builder(t)
	root := checkout(t, map[string]string{"Dockerfile": "FROM scratch\nCOPY payload /payload\n", "payload": "cancel import after export"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := false
	request := Request{Project: suiteProject, Checkout: root, Dockerfile: "Dockerfile", Progress: func(line string) {
		if line == "import-ready" {
			ready = true
			cancel()
		}
	}}
	err := exportAndImport(ctx, b, request, "distributed-build/tpc_cancel:latest")
	if !ready || !errors.Is(err, context.Canceled) {
		t.Fatalf("import cancellation = %v, ready=%v", err, ready)
	}
	if _, err := os.Stat(args); err != nil {
		t.Fatalf("import did not start: %v", err)
	}
	assertStagingEmpty(t, b)
}

func TestCompletedExportRemainsOwnedUntilClosed(t *testing.T) {
	b := builder(t)
	root := checkout(t, map[string]string{"Dockerfile": "FROM scratch\nCOPY payload /payload\n", "payload": "completed archive identity"})
	request := Request{Project: suiteProject, Checkout: root, Dockerfile: "Dockerfile"}
	first, err := b.Export(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := first.Close(); err != nil {
			t.Error(err)
		}
	})
	info, err := os.Stat(first.Path)
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() == 0 {
		t.Fatalf("completed archive: %v, %v", info, err)
	}
	if !strings.HasPrefix(first.Digest, "sha256:") {
		t.Fatalf("export digest = %q", first.Digest)
	}
	second, err := b.Export(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := second.Close(); err != nil {
			t.Error(err)
		}
	})
	if first.Path == second.Path {
		t.Fatal("exports reused an archive path")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(first.Path); !os.IsNotExist(err) {
		t.Fatalf("closed archive remains: %v", err)
	}
	if _, err := os.Stat(second.Path); err != nil {
		t.Fatalf("closing first removed active second export: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	assertStagingEmpty(t, b)
}

// A context that cannot be assembled is reported as that, not as the build
// that also died on the truncated tar.
func TestAnUnassemblableContextIsNamedAsSuch(t *testing.T) {
	stubMSB(t, true, "exit 0\n")
	// A hard link of a denied file: buildctx rejects the context. A symlink
	// no longer does — it rides into the tar as its target text alone.
	root := checkout(t, map[string]string{
		"Dockerfile": "FROM scratch\n",
		"secret.env": "denied",
	})
	if err := os.Link(filepath.Join(root, "secret.env"), filepath.Join(root, "innocent.txt")); err != nil {
		t.Fatalf("hard link: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	err := exportAndImport(ctx, builder(t), Request{
		Project:    suiteProject,
		Checkout:   root,
		Dockerfile: "Dockerfile",
		Exclusions: buildctx.Exclusions{Files: []string{"secret.env"}},
	},
		"distributed-build/tpc_ctx:latest")
	if err == nil {
		t.Fatal("a hard-linked denied file built")
	}
	if !strings.HasPrefix(err.Error(), "assembling the build context:") {
		t.Fatalf("the failure blames the wrong stage: %v", err)
	}
	if !strings.Contains(err.Error(), "another name for the denied") {
		t.Fatalf("the failure lost the hard-link reason: %v", err)
	}
}

// What makes carrying a symlink safe, proven against the builder that makes
// it so rather than against the tar.
//
// buildctx no longer refuses a link that points out of the checkout or at
// denied content, on the grounds that BuildKit resolves COPY and ADD inside
// the context root. That is the builder's property, not the tar's: the tar
// says only that the link went in with its target text. So each shape gets a
// real build — a link inside the checkout resolves, and neither the host's own
// file nor a denied one does.
func TestSymlinksResolveInsideTheContextAndNowhereElse(t *testing.T) {
	stubMSB(t, true, "exit 0\n")

	for _, shape := range []struct {
		name   string
		link   string
		target string
		// Whether the target is a path on this host, which is what makes the
		// shape a test of anything.
		onHost bool
		builds bool
	}{
		// A link the checkout's own layout makes: resolved, because its
		// target rode into the context beside it.
		{name: "inside the checkout", link: "here", target: "hello.txt", builds: true},
		// The shapes the old guard refused, which is why they are here: an
		// absolute target that exists on this host, and an alias of a file
		// the exclusions dropped from the context.
		{name: "out of the checkout", link: "here", target: "/etc/hostname", onHost: true},
		{name: "at denied content", link: "here", target: "secret.env"},
	} {
		t.Run(shape.name, func(t *testing.T) {
			root := checkout(t, map[string]string{
				"Dockerfile": "FROM scratch\nCOPY here /here\n",
				"hello.txt":  "carried",
				"secret.env": "SECRET=never-in-an-image",
			})
			if shape.onHost {
				if _, err := os.Stat(shape.target); err != nil {
					t.Fatalf("this test needs %s to exist on the host: %v", shape.target, err)
				}
			}
			if err := os.Symlink(shape.target, filepath.Join(root, shape.link)); err != nil {
				t.Fatalf("symlink: %v", err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()

			_, err := builder(t).Digest(ctx, Request{
				Project:    suiteProject,
				Checkout:   root,
				Dockerfile: "Dockerfile",
				Exclusions: buildctx.Exclusions{Files: []string{"secret.env"}},
			})
			if shape.builds {
				if err != nil {
					t.Fatalf("a link to a file beside it did not resolve: %v", err)
				}

				return
			}
			if err == nil {
				t.Fatal("the link resolved to content the context does not carry")
			}
			// The build's own failure, naming the path it could not resolve
			// under the context root — which is what containment looks like
			// from here. Both strings are ours: the pipeline's wrapper and
			// the link this test made. BuildKit's own words for a missing
			// path are not asserted, so rewording them is not a red test.
			if !strings.Contains(err.Error(), "the Dockerfile build failed") ||
				!strings.Contains(err.Error(), shape.link) {
				t.Fatalf("the failure is not the build failing over %q: %v", shape.link, err)
			}
		})
	}
}
