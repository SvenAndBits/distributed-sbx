// Package dockerbuild runs a project Dockerfile through host Docker, the
// explicit weaker trust boundary the design warns the operator about. Each
// project gets its own persistent node-owned BuildKit builder, so one
// project's layers and one project's cache are its own;
// the context comes in as the tar buildctx assembled, and what comes out is
// either the digest alone (a cache-only build) or an OCI archive for the
// runtime to import. Nothing here grants what the design refuses: no host
// networking, no host mounts, no privileged entitlements, no SSH forwarding,
// no build secrets, no Docker socket — none of the flags that would enable
// them are ever passed, so a Dockerfile that demands one fails loudly in
// BuildKit's own words.
package dockerbuild

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// BuildDeadline bounds one build: 20 minutes, however cold the cache.
const BuildDeadline = 20 * time.Minute

// maxCacheBytes is the builder cache's ceiling: 100 GiB, BuildKit's GC
// maxUsedSpace. A project image grafting a multi-gigabyte base occupies
// several times that base in cache — pulled blobs, their snapshots, the
// build's copies and the exported layers — and a lower ceiling evicts the
// first phase's cache before the second phase runs, which then rebuilds. A
// single build may transiently exceed it.
const maxCacheBytes = 100 << 30

// Builder is one project's way of building its Dockerfile. Builds are not
// serialized: every project has a builder of its own, none limited in CPU or
// memory, each holding up to maxCacheBytes of cache, and there is no cap on
// how many exist.
type Builder struct {
	// Docker is the docker CLI; empty means "docker" from PATH.
	Docker string
	// Project is the builder key: instance folder, upstream ID and repository
	// name, sanitized into the builder's name and its state directory. Two
	// keys that sanitize alike share one builder, which costs
	// them a shared cache and nothing else: what a build produces is decided
	// by its context, never by which builder ran it.
	Project string
	// StateDir is the node-owned root the per-project BuildKit configs and
	// buildx registrations live under, never inside a checkout.
	StateDir string
}

// Build is one Dockerfile build: which Dockerfile inside the context tar,
// the project's own ARG values and stage selection, and where the base
// pulls' credentials come from.
//
// Args and Target are not secrets — a build argument lands in the image's
// history — and neither widens the boundary: they parameterize the same
// Dockerfile the project already runs. Progress receives the builder's
// output line by line and may be nil.
type Build struct {
	Dockerfile string
	Args       map[string]string
	Target     string
	AuthSource AuthSource
	Progress   func(line string)
}

// Auth is an exact-host registry credential a build's base pull may need —
// one per detected registry host, resolved from approved cloud mappings or
// saved static credentials. Transport-only: it is written into a temporary isolated
// DOCKER_CONFIG that exists for the one build and is removed with it.
type Auth struct {
	Host     string
	Username string
	Token    string
	// Zero for static credentials. Derived tokens must cover the build deadline.
	ExpiresAt time.Time
}

// AuthSource resolves the credentials one build's base pulls need, called
// once the build is admitted. Nil means no authenticated registry
// dependencies.
type AuthSource func(context.Context) ([]Auth, error)

// Digest runs the build against the context read from contextTar and
// exports nothing: every layer stays in this project's builder cache, and
// what comes back is the manifest digest BuildKit resolved — the immutable
// identity the design has every Sandbox preparation record, and the name the
// node looks the image up under before deciding whether anything has to be
// exported at all.
func (b *Builder) Digest(ctx context.Context, contextTar io.Reader, build Build) (string, error) {
	return b.run(ctx, contextTar, build, nil)
}

// Export runs the build and writes the OCI archive to dest. The project-image
// pipeline supplies its owned staging file and imports only after Export
// succeeds. The returned digest identifies this export, which need not match
// an earlier probe if BuildKit rebuilt changed inputs or evicted layers.
//
// dest's contract: a writer that stops accepting bytes must be failed by the
// caller. Streaming stdout rides exec's copy goroutine, which Wait waits
// for, so a dest blocked forever holds Export past even its own deadline —
// a pipe whose consumer died is closed with the consumer's error, and the
// write error then unblocks the copy.
func (b *Builder) Export(ctx context.Context, contextTar io.Reader, build Build, dest io.Writer) (string, error) {
	return b.run(ctx, contextTar, build, dest)
}

// run is both phases: dest nil is the cache-only build, a dest is the OCI
// export. The Dockerfile at build.Dockerfile is a path inside the context
// tar read from contextTar.
func (b *Builder) run(
	ctx context.Context, contextTar io.Reader, build Build, dest io.Writer,
) (string, error) {
	dockerfile, buildArgs := build.Dockerfile, build.Args
	target, authSource, progress := build.Target, build.AuthSource, build.Progress

	ctx, cancel := context.WithTimeoutCause(ctx, BuildDeadline,
		errBuildDeadline)
	defer cancel()
	if err := ctx.Err(); err != nil { // A cancelled caller must not fetch credentials.
		return "", fmt.Errorf("admit the Dockerfile build: %w", err)
	}

	config, err := b.isolatedDockerConfig(nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(config) }()
	connection, err := b.currentConnection(ctx)
	if err != nil {
		return "", err
	}
	if err := connection.install(config); err != nil {
		return "", err
	}
	if err := b.ensure(ctx, config); err != nil {
		return "", err
	}
	var auths []Auth
	if authSource != nil { // A credential-less build has no source to resolve.
		var err error
		auths, err = authSource(ctx)
		if err != nil {
			return "", err
		}
	}
	deadline, _ := ctx.Deadline()
	for _, auth := range auths {
		if !auth.ExpiresAt.IsZero() && auth.ExpiresAt.Before(deadline) {
			// A derived credential must cover even the latest admitted pull.
			return "", fmt.Errorf("registry credential for %s expires before the build deadline", auth.Host)
		}
	}

	if err := writeDockerConfig(config, auths); err != nil {
		return "", err
	}

	// The digest comes out of BuildKit's own metadata rather than out of the
	// archive: the metadata identifies the completed BuildKit export.
	metadata := filepath.Join(config, "build-metadata.json")

	// Nothing leaves the builder when nobody takes the archive: the image
	// exporter with push=false writes the manifest into the builder's own
	// content store and reports its digest, which is the whole of what the
	// first phase needs. `cacheonly` would be cheaper still and reports no
	// digest at all, which is the one thing this phase exists for.
	exported := "type=image,push=false"
	if dest != nil {
		exported = "type=oci,dest=-"
	}
	// Both phases write the same layers, so a cache hit names one manifest in
	// both. Uncompressed: the archive only travels to the runtime on this
	// machine, and gzip over a multi-gigabyte layer is minutes of a build.
	// force-compression keeps a gzip blob an earlier build cached from being
	// reused in place of the uncompressed one.
	exported += ",compression=uncompressed,force-compression=true,oci-mediatypes=true"
	args := []string{
		"buildx", "build",
		"--builder", b.builderName(),
		"-f", dockerfile,
		"--output", exported,
		// Both phases must name one image. With attestations on, the image
		// exporter reports the digest of the index it wraps them in while the
		// OCI exporter reports the manifest's, so the phase that decides and
		// the phase that exports would disagree about what was built. Nothing
		// here verifies a provenance attestation: the image is built on this
		// machine and booted on it.
		"--provenance=false",
		"--metadata-file", metadata,
		"--progress", "plain",
	}
	// Sorted, so two builds of one configuration run one command line.
	for _, name := range slices.Sorted(maps.Keys(buildArgs)) {
		args = append(args, "--build-arg", name+"="+buildArgs[name])
	}
	if target != "" {
		args = append(args, "--target", target)
	}
	args = append(args, "-")
	cmd := exec.CommandContext(ctx, b.docker(), args...)
	cmd.Stdin = contextTar
	// Two separations, deliberately apart: BUILDX_CONFIG keeps the builder's
	// own state node-owned and persistent, so the isolated DOCKER_CONFIG —
	// which buildx would otherwise also read its builder list from — can be
	// temporary and carry the selected Docker connection plus this build's
	// registry credentials, rather than the operator's complete config.
	cmd.Env = b.dockerEnviron(config)

	output, err := cmd.StderrPipe()
	if err != nil {
		return "", fmt.Errorf("wire the build output: %w", err)
	}
	cmd.Stdout = dest
	var copied *exportOutput
	if _, direct := dest.(*os.File); dest != nil && !direct {
		// Caller writers can fail before Docker exits on its broken stdout.
		// Preserve that cause; files stay directly attached to the child FD.
		copied = &exportOutput{dest: dest}
		cmd.Stdout = copied
	}

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start the Dockerfile build: %w", err)
	}
	// The stream is drained to its end before Wait reaps the process: Wait
	// closes the pipe, and reaping first would race the reader out of the
	// final — most informative — lines.
	tail := relay(output, progress)()
	if err := cmd.Wait(); err != nil {
		if copied != nil { // Wait has joined the writer before its error is read.
			err = errors.Join(err, copied.err)
		}
		if errors.Is(context.Cause(ctx), errBuildDeadline) {
			return "", fmt.Errorf("the Dockerfile build did not finish inside %s", BuildDeadline)
		}
		if ctx.Err() != nil {
			// The caller's own cancellation or deadline, not the build's.
			return "", fmt.Errorf("the Dockerfile build was cancelled: %w", context.Cause(ctx))
		}
		return "", fmt.Errorf("the Dockerfile build failed: %w\n%s", err, tail)
	}

	digest, err := builtDigest(metadata)
	if err != nil {
		return "", err
	}
	return digest, nil
}

type exportOutput struct {
	dest io.Writer
	err  error
}

func (w *exportOutput) Write(p []byte) (int, error) {
	n, err := w.dest.Write(p)
	if err != nil {
		w.err = fmt.Errorf("write project image archive: %w", err)
		return n, w.err
	}
	return n, nil
}

// builtDigest reads the image manifest digest out of BuildKit's metadata
// file. A build that finished but cannot say what it built is failed rather
// than recorded digest-less: the digest is the preparation evidence the
// design requires, not decoration.
func builtDigest(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read the build's metadata: %w", err)
	}
	var meta struct {
		Digest string `json:"containerimage.digest"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return "", fmt.Errorf("decode the build's metadata: %w", err)
	}
	if meta.Digest == "" {
		return "", errors.New("the build finished but its metadata names no image digest")
	}
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(meta.Digest) {
		// Export identity must be a usable image digest before import is admitted.
		return "", fmt.Errorf("the build metadata names an invalid image digest %q", meta.Digest)
	}
	return meta.Digest, nil
}

// errBuildDeadline marks the build's own 20-minute deadline apart from a
// caller's cancellation, so neither is reported as the other.
var errBuildDeadline = errors.New("build deadline")

// relay streams build output line by line to progress and keeps a bounded
// tail for the failure message.
func relay(output io.Reader, progress func(string)) func() string {
	const tailLines = 20
	var mu sync.Mutex
	var tail []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		reader := bufio.NewReaderSize(output, maxLine)
		for {
			line, err := readLine(reader)
			// A blank line is one the build printed, and the tail keeps the
			// shape the build had. What is not a line is the empty string an
			// output ending in a newline leaves behind at EOF.
			if err == nil || line != "" {
				shown := plain(line)
				mu.Lock()
				tail = append(tail, shown)
				if len(tail) > tailLines {
					tail = tail[1:]
				}
				mu.Unlock()
				if progress != nil {
					progress(shown)
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return func() string {
		<-done
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(tail, "\n")
	}
}

// maxLine is how much of one output line is kept. A build step can emit a
// minified bundle or a base64 blob as a single line, and none of it is read by
// anyone past the first screenful.
const maxLine = 64 << 10

// readLine reads up to the next newline, keeping at most maxLine of it.
//
// The rest of an over-long line is drained rather than buffered, and never
// ends the read: this goroutine is the only thing emptying the build's stderr
// pipe, so stopping here would block the child on a full pipe until the build
// deadline killed it — reported to the operator as a slow build, with a tail
// that does not say what happened.
func readLine(reader *bufio.Reader) (string, error) {
	var line strings.Builder
	for {
		chunk, err := reader.ReadSlice('\n')
		if keep := maxLine - line.Len(); keep > 0 {
			line.Write(chunk[:min(len(chunk), keep)])
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}

		return strings.TrimRight(line.String(), "\r\n"), err
	}
}

// plain is one line of build output as a dialog can show it.
//
// The line may have been cut at maxLine, and a cut lands on a byte rather than
// a rune, so what survives is made valid first: the alternative is a
// replacement character at the end of every truncated line.
//
// buildx colours its warning summary even under --progress plain and with
// NO_COLOR set, and a step's own tools draw progress with carriage returns.
// ansi.Strip removes the escape sequences and writes the control characters
// through, so a bar drawn in place would otherwise arrive as one line holding
// every frame of it: what a carriage return overdrew goes, and the remaining
// C0 controls go with it. Tabs stay — build output lines up with them.
func plain(line string) string {
	line = ansi.Strip(strings.ToValidUTF8(line, ""))
	if at := strings.LastIndexByte(line, '\r'); at >= 0 {
		line = line[at+1:]
	}

	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}

		return r
	}, line)
}

// ensure makes sure this project's persistent builder exists with the
// current configuration: the docker-container driver with no CPU or memory
// limit, and BuildKit's GC holding the project's cache under maxCacheBytes.
func (b *Builder) ensure(ctx context.Context, configDir string) error {
	if err := os.MkdirAll(b.projectState(), 0o700); err != nil {
		return fmt.Errorf("create the builder state directory: %w", err)
	}
	registered, err := b.registration()
	if err != nil {
		return err
	}
	current, err := b.current(registered)
	if err != nil {
		return err
	}
	if current {
		return nil
	}
	if registered.exists {
		// Defends the operator's machine from a builder created by an earlier
		// release: its container keeps the limits and GC policy it was created
		// with, and its registration may name a connection other than the
		// per-build snapshot, so it is recreated rather than reused.
		if err := b.removeContainer(ctx, configDir, registered.node); err != nil {
			return err
		}
		if err := os.Remove(b.instanceFile()); err != nil {
			return fmt.Errorf("drop the builder's outdated registration: %w", err)
		}
	}
	if err := os.WriteFile(b.configPath(), builderConfig(), 0o600); err != nil {
		return fmt.Errorf("write the builder config: %w", err)
	}

	var out bytes.Buffer
	create := exec.CommandContext(
		ctx, b.docker(),
		"buildx", "create",
		"--name", b.builderName(),
		"--driver", "docker-container",
		"--buildkitd-config", b.configPath(),
		buildContextName,
	)
	create.Env = b.dockerEnviron(configDir)
	create.Stdout, create.Stderr = &out, &out
	if err := create.Run(); err != nil {
		return fmt.Errorf("create the project builder: %w\n%s", err, out.String())
	}
	return nil
}

// Remove takes this project's builder off the machine: its container, its
// state volume — the cache — and its registration. A project that never built
// has nothing to remove.
func (b *Builder) Remove(ctx context.Context) error {
	registered, err := b.registration()
	if err != nil {
		return err
	}
	if !registered.exists { // Nothing was ever created for this project.
		return nil
	}
	config, err := b.isolatedDockerConfig(nil)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(config) }()
	connection, err := b.currentConnection(ctx)
	if err != nil {
		return err
	}
	if err := connection.install(config); err != nil {
		return err
	}
	var out bytes.Buffer
	remove := exec.CommandContext(ctx, b.docker(), "buildx", "rm", "--force", b.builderName())
	remove.Env = b.dockerEnviron(config)
	remove.Stdout, remove.Stderr = &out, &out
	if err := remove.Run(); err != nil {
		return fmt.Errorf("remove the project builder %s: %w\n%s", b.builderName(), err, out.String())
	}
	return nil
}

// builderConfig is the buildkitd.toml every project builder is created from.
func builderConfig() []byte {
	return fmt.Appendf(nil, `# Written by distributed-node; the builder is created from it once.
[worker.oci]
  gc = true
  [[worker.oci.gcpolicy]]
    all = true
    maxUsedSpace = %d
`, int64(maxCacheBytes))
}

func (b *Builder) configPath() string {
	return filepath.Join(b.projectState(), "buildkitd.toml")
}

// builderRecord is what buildx recorded about this project's builder.
type builderRecord struct {
	exists     bool
	endpoint   string
	node       string
	driverOpts map[string]string
}

func (b *Builder) registration() (builderRecord, error) {
	raw, err := os.ReadFile(b.instanceFile())
	if errors.Is(err, fs.ErrNotExist) { // A fresh node has no builder registration on disk.
		return builderRecord{}, nil
	}
	if err != nil {
		return builderRecord{}, fmt.Errorf("read the builder's registration: %w", err)
	}
	var instance struct {
		Nodes []struct {
			Name       string            `json:"Name"`
			Endpoint   string            `json:"Endpoint"`
			DriverOpts map[string]string `json:"DriverOpts"`
		} `json:"Nodes"`
	}
	if err := json.Unmarshal(raw, &instance); err != nil {
		return builderRecord{}, fmt.Errorf("decode the builder's registration: %w", err)
	}
	if len(instance.Nodes) == 0 { // Empty on-disk registration: a file with no container to remove.
		return builderRecord{exists: true}, nil
	}
	node := instance.Nodes[0]
	return builderRecord{exists: true, endpoint: node.Endpoint, node: node.Name, driverOpts: node.DriverOpts}, nil
}

// current answers whether the registered builder was created with today's
// configuration. The config compared is the node's own copy: buildx
// re-serializes the one it stores in the registration.
func (b *Builder) current(r builderRecord) (bool, error) {
	if !r.exists || r.endpoint != buildContextName || len(r.driverOpts) != 0 {
		return false, nil
	}
	written, err := os.ReadFile(b.configPath())
	if errors.Is(err, fs.ErrNotExist) { // A registration without its config predates it.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the builder config: %w", err)
	}
	return bytes.Equal(written, builderConfig()), nil
}

// removeContainer removes a builder's container and leaves its state volume,
// which the builder created next under the same name mounts again: the cache
// survives the recreation. Not `buildx rm --keep-state`, which has to resolve
// the registration's endpoint — and a registration from before the per-build
// connection snapshot names a context the isolated config does not have.
func (b *Builder) removeContainer(ctx context.Context, configDir, node string) error {
	if node == "" { // No node recorded, so no container was ever created for it.
		return nil
	}
	name := "buildx_buildkit_" + node
	var found bytes.Buffer
	list := exec.CommandContext(ctx, b.docker(), "container", "ls", "--all", "--quiet",
		"--filter", "name=^/"+regexp.QuoteMeta(name)+"$")
	list.Env = b.dockerEnviron(configDir)
	list.Stdout = &found
	if err := list.Run(); err != nil {
		return fmt.Errorf("look up the outdated builder container: %w", err)
	}
	if strings.TrimSpace(found.String()) == "" { // Already gone: only the registration is left.
		return nil
	}
	var out bytes.Buffer
	remove := exec.CommandContext(ctx, b.docker(), "container", "rm", "--force", name)
	remove.Env = b.dockerEnviron(configDir)
	remove.Stdout, remove.Stderr = &out, &out
	if err := remove.Run(); err != nil {
		return fmt.Errorf("remove the outdated builder container: %w\n%s", err, out.String())
	}
	return nil
}

func (b *Builder) instanceFile() string {
	return filepath.Join(b.buildxState(), "instances", b.builderName())
}

// dockerHubAuthKey is the key BuildKit's auth provider looks a Docker Hub
// pull up under. Not `docker.io`: the config format predates the registry's
// current name, and a credential filed under the host itself is silently
// ignored — the pull runs anonymously and a private base fails "unauthorized"
// with the operator's credential sitting right there.
const dockerHubAuthKey = "https://index.docker.io/v1/"

// isolatedDockerConfig is the one-build DOCKER_CONFIG: exactly the exact-host
// credentials the base pulls need, keyed the way the auth provider looks them
// up, and the one thing the operator's own config has that a build cannot do
// without — where the CLI plugins are. The tokens land in a 0600 file inside a
// 0700 directory the build removes on its way out; they never reach an
// argument list or a log.
//
// The plugin directory defends Docker Desktop: it installs buildx only under
// the user's ~/.docker/cli-plugins, and the CLI looks for plugins under
// DOCKER_CONFIG first and the system directories after, never under the
// config it was moved away from. Without the pointer `docker buildx build`
// falls through to the legacy builder, which knows no --builder and fails
// every build with exit 125. Distro packages put the plugin in a system
// directory and never needed it.
func (b *Builder) isolatedDockerConfig(auths []Auth) (string, error) {
	dir, err := os.MkdirTemp("", "distributed-build-config-")
	if err != nil {
		return "", fmt.Errorf("create the isolated docker config: %w", err)
	}

	if err := writeDockerConfig(dir, auths); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func writeDockerConfig(dir string, auths []Auth) error {
	entries := map[string]map[string]string{}
	for _, auth := range auths {
		encoded := base64.StdEncoding.EncodeToString([]byte(auth.Username + ":" + auth.Token))
		entries[authKey(auth.Host)] = map[string]string{"auth": encoded}
	}
	plugins, err := userCLIPlugins()
	if err != nil {
		return err
	}
	config, err := json.Marshal(struct {
		Auths   map[string]map[string]string `json:"auths"`
		Plugins []string                     `json:"cliPluginsExtraDirs"`
	}{entries, []string{plugins}})
	if err != nil {
		return fmt.Errorf("encode the registry credential: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), config, 0o600); err != nil {
		return fmt.Errorf("write the registry credential: %w", err)
	}
	return nil
}

// userCLIPlugins is the operator's own CLI plugin directory, the one the
// isolated config replaces: Docker's default config dir under the home the
// daemon runs as, or under DOCKER_CONFIG when the operator set one. A daemon
// with no home has no plugin directory to name, and says so rather than
// pointing the CLI at a path relative to wherever it happens to run.
func userCLIPlugins() (string, error) {
	if dir := os.Getenv("DOCKER_CONFIG"); dir != "" {
		return filepath.Join(dir, "cli-plugins"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locate the operator's docker CLI plugins: %w", err)
	}
	return filepath.Join(home, ".docker", "cli-plugins"), nil
}

// authKey is the config key a registry host's credential is filed under.
func authKey(host string) string {
	if vault.CanonicalRegistryHost(host) == vault.DockerHubHost {
		return dockerHubAuthKey
	}
	return host
}

// projectState is this project's own builder state — node-owned, one
// directory per project under StateDir. The "projects" level keeps a project
// named after anything this package once wrote at the root of StateDir from
// landing on top of it.
func (b *Builder) projectState() string {
	return filepath.Join(b.StateDir, "projects", sanitizeProject(b.Project))
}

// buildxState is where this project's builder registration lives — node-owned,
// beside its BuildKit config.
func (b *Builder) buildxState() string {
	return filepath.Join(b.projectState(), "buildx")
}

// Available answers whether this builder could run: the docker it shells out
// to has to be on the daemon's PATH. A look at the PATH and nothing more — no
// daemon is contacted, because the preflight this answers must not wait on one.
func (b *Builder) Available() error {
	if _, err := exec.LookPath(b.docker()); err != nil {
		return fmt.Errorf(
			"%s is not on this node's PATH, so it cannot build a project Dockerfile", b.docker(),
		)
	}

	return nil
}

func (b *Builder) docker() string {
	if b.Docker != "" {
		return b.Docker
	}
	return "docker"
}

// builderName is this project's buildx builder: one per project, named after
// it so an operator running `docker buildx ls` reads which project each
// builder and each cache belongs to.
func (b *Builder) builderName() string {
	return builderPrefix + sanitizeProject(b.Project)
}

// Name is this project's builder name. Two repositories whose names sanitize
// alike share it, and with it one builder.
func (b *Builder) Name() string {
	return b.builderName()
}

// builderPrefix marks every builder this node owns, so nothing here can name
// a builder the operator created.
const builderPrefix = "distributed-"

// sanitizeProject reduces a builder key to what buildx and a path both
// take: lowercase letters, digits, dot, underscore and dash. A name that
// reduces to nothing still needs a builder, and gets the unnamed one.
func sanitizeProject(project string) string {
	var name strings.Builder
	for _, r := range strings.ToLower(project) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			name.WriteRune(r)
		default:
			name.WriteRune('-')
		}
	}
	trimmed := strings.Trim(name.String(), "-._")
	if trimmed == "" {
		return "project"
	}
	return trimmed
}
