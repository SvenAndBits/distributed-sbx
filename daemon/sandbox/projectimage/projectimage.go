// Package projectimage turns a project's Dockerfile into an image the
// runtime can boot, in two phases. Digest filters the checkout into a build
// context (buildctx) and builds it through the project's own
// host-Docker builder (dockerbuild) with no export at all: what comes back
// is a cache lookup hint. Export runs the build again and returns one completed
// archive with its actual digest. The node verifies runtime custody and imports
// that archive under its actual digest-derived reference only when necessary.
//
// Export owns a private temporary archive until its caller closes it. Import
// passes that completed file directly to the runtime.
package projectimage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/buildctx"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/dockerbuild"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/imageload"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// Request is one build: which project it belongs to, which checkout, which
// Dockerfile inside it, what the context must not carry, and the credentials
// its base pulls may need. Both phases use the same settings, but the export's
// actual digest is authoritative when its bytes differ from the probe.
type Request struct {
	// Project is the builder key: instance folder, upstream ID and repository
	// name. It selects this project's builder and cache.
	Project    string
	Checkout   string
	Dockerfile string
	// DockerfileBytes selects an external recipe; nil retains the local file.
	// Callers keep this snapshot unchanged across Digest and Export.
	DockerfileBytes []byte
	Exclusions      buildctx.Exclusions
	AuthSource      dockerbuild.AuthSource
	// Args are the build's ARG values and Target selects a stage — the
	// project's own `build` configuration, already evaluated to plain
	// strings by the caller.
	Args   map[string]string
	Target string
	// Progress receives the builder's and the importer's output line by
	// line; it may be nil.
	Progress func(line string)
}

// Builder is the node's project-image pipeline. It holds what every
// project's builder shares — which docker CLI, and the node-owned root their
// state lives under — and mints one builder per project from it.
type Builder struct {
	template dockerbuild.Builder
	staging  string

	// One builder's builds run one at a time. Not a limit — different
	// projects build concurrently, and there is no cap on how many — but the
	// builder and its buildx registration belong to one project, and two topics
	// preparing it at once must not create that builder twice. Keyed
	// by the builder's name, not the raw key: two keys that
	// sanitize alike share a builder, and one recreating it must not remove it
	// from under the other's build.
	mu       sync.Mutex
	building map[string]*sync.Mutex
}

// New takes shared builder settings and the dedicated staging root. It runs
// once at startup, before preparations; Project is filled in per request.
func New(template dockerbuild.Builder, staging string) (*Builder, error) {
	if !filepath.IsAbs(staging) || filepath.Clean(staging) == string(filepath.Separator) {
		// Caller validation: sweeping requires a dedicated, absolute directory.
		return nil, fmt.Errorf("project-image staging must be a dedicated absolute directory, got %q", staging)
	}
	// Startup only: previous exporters may still hold an output FD. Unlink
	// their private directories before admitting work; fresh unique directories
	// ensure those FDs cannot change a new operation's archive pathname.
	if err := os.RemoveAll(staging); err != nil {
		return nil, fmt.Errorf("remove abandoned project-image staging: %w", err)
	}
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return nil, fmt.Errorf("create project-image staging: %w", err)
	}
	return &Builder{template: template, staging: staging, building: map[string]*sync.Mutex{}}, nil
}

// forProject is this request's own builder: its own name, its own BuildKit
// state, its own cache.
func (b *Builder) forProject(project string) *dockerbuild.Builder {
	builder := b.template
	builder.Project = project
	return &builder
}

// hold takes this builder's turn and answers how to give it back.
func (b *Builder) hold(builder string) func() {
	b.mu.Lock()
	if b.building == nil {
		b.building = map[string]*sync.Mutex{}
	}
	turn, ok := b.building[builder]
	if !ok {
		turn = &sync.Mutex{}
		b.building[builder] = turn
	}
	b.mu.Unlock()

	turn.Lock()
	return turn.Unlock
}

// Available answers whether a build could run at all right now: the docker
// this builder shells out to has to be on the PATH the daemon runs with. That
// is how a build actually fails when it is missing — with a topic the operator
// has already committed to, halfway through its preparation — so the preflight
// asks first.
//
// It is the PATH lookup and nothing more. The runtime's own binary is not
// checked here: importing the built image is the node's sandbox capability
// (SBX-20.3 probes it), not this builder's, and asking twice would report one
// machine's problem under two names.
//
// Nothing is started and nothing is contacted.
func (b *Builder) Available() error {
	if err := b.template.Available(); err != nil {
		return fmt.Errorf("this node cannot build a project Dockerfile: %w", err)
	}

	return nil
}

// Digest is the first phase: the context is assembled and built with no
// export, and what comes back is the manifest digest BuildKit reported for
// what that context builds. Nothing leaves the builder's cache, so a project
// that has not changed since its last build costs this and nothing more.
//
// Assembly and build run concurrently. Each records its failure before
// closing its pipe, preserving the cause rather than the consequent pipe error.
func (b *Builder) Digest(ctx context.Context, req Request) (string, error) {
	defer b.hold(b.forProject(req.Project).Name())()

	var first failure

	contextR, assembled := b.assemble(req, &first)
	digest, err := b.forProject(req.Project).Digest(ctx, contextR, build(req))
	if err != nil {
		first.record(err)
	}
	// A build that died early leaves the assembler writing into nothing;
	// failing its reader ends it.
	_ = contextR.CloseWithError(err)

	<-assembled
	if err := first.err(); err != nil {
		return "", err
	}
	if digest == "" {
		return "", errors.New("the build reported neither a digest nor a failure")
	}
	return digest, nil
}

// Archive is a completed OCI export and its exporter identity. Path is inside
// its private, operation-owned directory; Close removes that whole directory.
// The caller must Close it after import (or when import is unnecessary).
type Archive struct {
	Path   string
	Digest string
}

// Close removes this operation's staging, including after cancellation.
func (a *Archive) Close() error {
	if err := os.RemoveAll(filepath.Dir(a.Path)); err != nil {
		return fmt.Errorf("remove project-image archive: %w", err)
	}
	return nil
}

// Export builds into one private file, closes it and reads BuildKit's
// metadata before returning. Partial exports are removed, never imported.
func (b *Builder) Export(ctx context.Context, req Request) (archive *Archive, err error) {
	defer b.hold(b.forProject(req.Project).Name())()
	dir, err := os.MkdirTemp(b.staging, "export-")
	if err != nil {
		return nil, fmt.Errorf("create project-image export directory: %w", err)
	}
	owned := &Archive{Path: filepath.Join(dir, "image.oci.tar")}
	defer func() {
		if err != nil { // Failed exports must not leave partial archives on disk.
			err = errors.Join(err, owned.Close())
		}
	}()
	file, err := os.OpenFile(owned.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create project-image archive: %w", err)
	}
	var first failure
	contextR, assembled := b.assemble(req, &first)
	owned.Digest, err = b.forProject(req.Project).Export(ctx, contextR, build(req), file)
	if err != nil {
		first.record(err)
	}
	_ = contextR.CloseWithError(err)
	closeErr := file.Close()
	if closeErr != nil {
		closeErr = fmt.Errorf("close project-image archive: %w", closeErr)
	}
	<-assembled
	if err := errors.Join(first.err(), closeErr); err != nil {
		return nil, err
	}
	return owned, nil
}

// Import loads a completed archive. The caller owns its lifetime and holds
// digest custody through runtime verification and index publication.
func (b *Builder) Import(ctx context.Context, ref, path string, progress func(string)) error {
	if err := imageload.Load(ctx, ref, path, progress); err != nil {
		return fmt.Errorf("load project image %s: %w", ref, err)
	}
	return nil
}

// assemble starts the build context on a pipe the caller hands the builder,
// and answers the channel that closes when the assembler is done.
func (b *Builder) assemble(req Request, first *failure) (*io.PipeReader, chan struct{}) {
	contextR, contextW := io.Pipe()
	assembled := make(chan struct{})
	go func() {
		defer close(assembled)
		_, err := buildctx.Assemble(req.Checkout, req.Dockerfile, req.DockerfileBytes, req.Exclusions, contextW)
		if err != nil {
			first.record(fmt.Errorf("assembling the build context: %w", err))
		}
		_ = contextW.CloseWithError(err)
	}()
	return contextR, assembled
}

// build passes the same build settings in both phases, allowing BuildKit to
// reuse the probe's layers when inputs and cached snapshots remain available.
func build(req Request) dockerbuild.Build {
	return dockerbuild.Build{
		Dockerfile: req.Dockerfile,
		Args:       req.Args,
		Target:     req.Target,
		AuthSource: req.AuthSource,
		Progress:   req.Progress,
	}
}

// failure keeps the first assembly/build error recorded across goroutines.
type failure struct {
	mu  sync.Mutex
	got error
}

func (f *failure) record(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.got == nil {
		f.got = err
	}
}

func (f *failure) err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.got
}

// BaseHosts discovers statically resolved registry references: FROM (including
// global ARG defaults), external COPY/ADD --from, RUN --mount from images, and
// a declared syntax frontend. It is advisory, not a BuildKit dependency graph:
// unresolved substitutions, custom frontends and dependencies fetched by RUN
// remain BuildKit's to resolve and fail. No unsupported cache-import flags are
// invented here. Callers must not label a Dockerfile's discovery complete.
func BaseHosts(dockerfile []byte, buildArgs map[string]string) []string {
	return ScanDockerfile("", dockerfile, buildArgs).Hosts
}

// ScanDockerfile discovers credential hosts and attaches advisory diagnostics
// to their source instructions, excluding embedded heredoc files and scripts.
func ScanDockerfile(file string, dockerfile []byte, buildArgs map[string]string) DockerfileScan {
	result := DockerfileScan{Diagnostics: []RegistryDiagnostic{{
		Severity: "info", Code: "static_scan", File: file,
		Message: "Dockerfile discovery lists statically resolved image references, not a complete build dependency graph. Custom frontends and downloads performed by RUN can introduce other dependencies.",
	}}}
	var hosts []string
	seen := map[string]bool{}
	stages := map[string]bool{}
	args := map[string]string{}
	maps.Copy(args, buildArgs)
	declared := map[string]bool{}
	inStage := false
	instructions, limit := dockerfileInstructions(dockerfile)
	if limit != nil {
		result.Diagnostics = append(result.Diagnostics, RegistryDiagnostic{
			Severity: "info", Code: "static_scan", File: file, Line: limit.line,
			Instruction: strings.Fields(limit.text)[0], Reference: limit.text,
			Message: "The static scanner could not establish this instruction's heredoc boundary; discovery stops here without interpreting possible file or script contents as Dockerfile instructions.",
		})
	}
	// External-stage references may name a stage declared later in the file.
	// Both passes use actual instructions, never heredoc file/script contents.
	// FROM itself still resolves against preceding stages, below.
	aliases := map[string]bool{}
	for _, instruction := range instructions {
		fields := strings.Fields(instruction.text)
		if len(fields) >= 4 && strings.EqualFold(fields[0], "FROM") && strings.EqualFold(fields[len(fields)-2], "AS") {
			aliases[strings.ToLower(fields[len(fields)-1])] = true
		}
	}
	add := func(ref string) {
		if ref == "" || ref == "scratch" || stages[strings.ToLower(ref)] || strings.Contains(ref, "$") {
			return // These caller references name no predictable registry pull.
		}
		if _, err := strconv.Atoi(ref); err == nil {
			return // Numeric --from references address existing build stages.
		}
		host := RegistryHost(ref)
		if !seen[host] {
			seen[host] = true
			hosts = append(hosts, host)
		}
	}
	if frontend := dockerSyntax(dockerfile); frontend != "" {
		add(frontend)
	}
	for _, instruction := range instructions {
		line, startLine := instruction.text, instruction.line
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch strings.ToUpper(fields[0]) {
		case "ARG":
			if inStage {
				continue // Stage-local defaults cannot retarget a later FROM.
			}
			name, value, hasDefault := strings.Cut(strings.TrimSpace(strings.TrimPrefix(line, fields[0])), "=")
			declared[name] = true
			if _, supplied := buildArgs[name]; !supplied && hasDefault {
				args[name] = substituteArgs(strings.Trim(value, `"'`), args)
			}
		case "FROM":
			inStage = true
			operands := fields[1:]
			for len(operands) > 0 && strings.HasPrefix(operands[0], "--") {
				operands = operands[1:]
			}
			if len(operands) == 0 {
				continue // BuildKit reports the malformed instruction itself.
			}
			result.Diagnostics = append(result.Diagnostics, referenceDiagnostics(file, startLine, "FROM", operands[0], args, declared)...)
			add(substituteArgs(operands[0], args))
			if len(operands) >= 3 && strings.EqualFold(operands[1], "AS") {
				stages[strings.ToLower(operands[2])] = true
			}
		case "COPY", "ADD", "RUN":
			addExternal := func(ref string) {
				ref = strings.Trim(ref, `"'`)
				if !aliases[strings.ToLower(ref)] { // A caller's stage alias is not a registry image.
					result.Diagnostics = append(result.Diagnostics, referenceDiagnostics(file, startLine, strings.ToUpper(fields[0]), ref, args, declared)...)
					add(ref)
				}
			}
			for _, flag := range fields[1:] {
				if !strings.HasPrefix(flag, "--") {
					break
				}
				if ref, ok := strings.CutPrefix(flag, "--from="); ok {
					addExternal(ref)
				}
				if mount, ok := strings.CutPrefix(flag, "--mount="); ok {
					for _, option := range strings.Split(mount, ",") {
						if ref, ok := strings.CutPrefix(option, "from="); ok {
							addExternal(ref)
						}
					}
				}
			}
		}
	}
	result.Hosts = hosts
	return result
}

// dockerSyntax follows BuildKit's DetectSyntax/DirectiveParser for traditional
// Dockerfile directives: case-insensitive keys, whitespace around '=', and only
// the initial uninterrupted directive block. A blank line, ordinary comment,
// unknown directive or instruction ends that block. Values retain their case.
func dockerSyntax(dockerfile []byte) string {
	return dockerDirective(dockerfile, "syntax")
}

func dockerDirective(dockerfile []byte, directive string) string {
	text := strings.TrimPrefix(string(dockerfile), "\ufeff")
	if strings.HasPrefix(text, "#!") {
		_, text, _ = strings.Cut(text, "\n")
	}
	pattern := regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9]*)\s*=\s*(.+?)\s*$`)
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		comment, ok := strings.CutPrefix(line, "#")
		if !ok {
			return ""
		} // BuildKit does not search beyond the directive block.
		match := pattern.FindStringSubmatch(strings.TrimLeftFunc(comment, unicode.IsSpace))
		if match == nil {
			return ""
		}
		key := strings.ToLower(match[1])
		if seen[key] {
			return ""
		} // A duplicate directive terminates BuildKit's parse.
		seen[key] = true
		switch key {
		case "syntax", "escape", "check":
			if key == directive {
				value, _, _ := strings.Cut(match[2], " ")
				return value
			}
		default:
			return ""
		}
	}
	return ""
}

// argRef is one ARG reference as BuildKit spells it in a FROM: ${NAME}, or
// $NAME running to the end of the identifier — so $BASEIMAGE is one name,
// never an arg called BASE plus the letters IMAGE.
var argRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// substituteArgs resolves ${NAME} and $NAME in a FROM reference from the
// build's ARG values, in one pass: a substituted value is never re-scanned,
// which is also BuildKit's behavior. Anything unresolved — an arg the build
// does not set, a default-value form (${NAME:-…}) — keeps its $ and is left
// for the caller's cannot-predict check. One divergence from BuildKit is
// accepted: BuildKit expands a FROM reference only when the Dockerfile
// declares the ARG above it, and this preflight substitutes without reading
// the declarations, so a Dockerfile that never declares the ARG gets a
// credential for a pull that then fails — a wasted fetch, not a wrong build.
func substituteArgs(ref string, buildArgs map[string]string) string {
	if !strings.Contains(ref, "$") {
		return ref
	}
	return argRef.ReplaceAllStringFunc(ref, func(match string) string {
		name := match[1:]
		name = strings.TrimPrefix(name, "{")
		name = strings.TrimSuffix(name, "}")
		if value, ok := buildArgs[name]; ok {
			return value
		}
		return match
	})
}

// RegistryHost applies the reference rule Docker applies: the first path
// component is a registry only when it looks like one — it contains a dot or
// a port, or is localhost — and everything else is Docker Hub. Exported
// because the node fetches a pull credential by this same rule, and two
// readings of one rule is one rule somebody will change in one place.
func RegistryHost(ref string) string {
	first, _, found := strings.Cut(ref, "/")
	if !found {
		return vault.DockerHubHost
	}
	if strings.ContainsAny(first, ".:") || first == "localhost" {
		// A reference may spell Docker Hub by any of its names; a mapping, a
		// grant and a credential are only ever filed under one of them.
		return vault.CanonicalRegistryHost(first)
	}
	return vault.DockerHubHost
}
