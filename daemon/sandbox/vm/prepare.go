//go:build sandboxvm

package vm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/daemon/opencodeserver"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
)

// Source is where a topic's VM is filled from: the repository it clones and the
// placeholder that clone rides on. The real credential is deliberately not
// representable here: it went to the runtime when the VM was created (see
// CloneSecret), so nothing this layer touches can leak it.
type Source struct {
	// RepoURL is the https URL cloned inside the VM.
	RepoURL string
	// Placeholder stands in for the clone credential inside the guest. The
	// runtime substitutes the real PAT for it on the wire toward the repository
	// host alone, so what reaches the VM — in the environment of the one git
	// process that clones, never on a command line, never in the remote git
	// writes down, never on the disk — works nowhere but there.
	Placeholder string
	// WorkDir is where the clone lands in the guest, and the working directory
	// every setup command runs in. A relative WorkDir — the production caller
	// passes the checkout's base name — is rooted by Prepare in the home of
	// whichever user the image runs as, which is the same rooting startGuest
	// gives a terminal's relative directory. Without a repository,
	// an empty WorkDir selects the guest home itself.
	WorkDir string
	// TokenEnv is the guest environment variable the runtime injects with the
	// repo service's placeholder when the project explicitly granted the
	// service — the catalog entry's env name, carried as data. Non-empty makes
	// Prepare write a durable repo-local credential helper reading it, so
	// in-guest fetch and push after the clone authenticate the same
	// wire-substituted way the clone did; gh needs nothing extra, because the
	// variable itself is its native credential. Empty is a project without the
	// grant: nothing durable is written, and later git traffic is honestly
	// unauthenticated.
	TokenEnv string
	// Env is the topic's declared environment — `env.vars` and `env.files` as
	// plaintext values, and one placeholder per declared secret. Setup commands
	// run with it for the reason terminals do: a command that installs the
	// project's dependencies from its own registry needs what the project said
	// it needs, and a setup that ran without it would build a VM the first
	// terminal then finds configured differently. No real secret value is here —
	// those stay host-side and are substituted on the wire.
	Env map[string]string
}

// Prepare fills an already-created VM with what a topic starts life holding: a
// fresh clone and the project's setup commands, in that order. It reports each
// phase — and a bounded tail of what the guest is writing — through report,
// which may be nil.
//
// The host paths the config exposes are not filled in here. They are mounts,
// which the runtime takes only when the sandbox is created, so /mnt/host is
// already there — read-only, and live against the host — by the time the clone
// starts. An allowlist that does not resolve has failed the create.
//
// A failure at any phase fails the preparation and names what failed. There is
// no partial success and nothing is undone: a topic whose preparation failed is
// reset, which is what the resets are for.
//
// openCode is OpenCodeWork for the topic: without it, OpenCode in the guest is
// skipped entirely. hubMCP is the topic's MCP setting: the guest-wide harness
// configuration registers the hub MCP server exactly when it is true.
func Prepare(ctx context.Context, sb *microsandbox.Sandbox, cfg *sandbox.Config, src Source, oauth []sandbox.OAuthGrant, openCode, hubMCP bool, report ProgressFunc) error {
	if err := CheckImage(ctx, sb, cfg, openCode, report); err != nil {
		return err
	}
	return Fill(ctx, sb, cfg, src, oauth, openCode, hubMCP, report)
}

// CheckImage holds the booted image to the base contract and to the harnesses
// the project declares, at PhaseChecking, before anything is filled in.
func CheckImage(ctx context.Context, sb *microsandbox.Sandbox, cfg *sandbox.Config, openCode bool, report ProgressFunc) error {
	if err := requireUserland(ctx, sb, cfg, report); err != nil {
		return err
	}
	return requireDeclaredHarnesses(ctx, sb, cfg.Harnesses, openCode)
}

// Fill is Prepare after the image check: the clone, the seeds and helpers, the
// project's setup commands and the harness assets, in that order.
func Fill(ctx context.Context, sb *microsandbox.Sandbox, cfg *sandbox.Config, src Source, oauth []sandbox.OAuthGrant, openCode, hubMCP bool, report ProgressFunc) error {
	env, err := guestExecEnv(ctx, sb, src.Env)
	if err != nil {
		return err
	}
	src.Env = env
	// Caller validation: a repository clone needs a target and credential;
	// ad-hoc sandboxes instead prepare the guest home without a clone.
	if src.RepoURL != "" && src.WorkDir == "" {
		return errors.New("source: no working directory to clone into")
	}
	if src.RepoURL != "" && src.Placeholder == "" {
		return errors.New("source: no clone placeholder to hand git")
	}
	// A relative WorkDir — the production caller passes the checkout's base
	// name — is rooted in the home of whichever user the image runs as, and
	// that absolute path is the clone target and every later cwd.
	//
	// Two requirements meet here, and only the home answers both. The first is
	// agreement: the runtime resolves a *relative* exec cwd against the guest's
	// filesystem root, never against the image's WORKDIR, which is where an
	// exec given no cwd starts — so a relative name that reached the runtime
	// would mean two different directories depending on who asked. An absolute
	// path makes the clone, setup, signing, the grant helper, the trust entry
	// and the terminals the node opens agree, for any image, because there is
	// nothing left to resolve.
	//
	// The second is that the guest has to be able to *create* it, and that is
	// what rooting at `/` quietly assumed. `/` belongs to root in every image;
	// a guest that is not root cannot make a directory there. The release's own
	// default images are not root — they run as an unprivileged user — so the
	// clone failed on them with "could not create work tree dir", while every
	// test that had ever cloned used an image whose guest is root and saw
	// nothing. The home is the one directory an image's own user is certain to
	// own, whoever that user is.
	//
	// Asked of the guest rather than assumed, because the host cannot know how
	// an image spells its home, and after requireUserland so that an image
	// missing the shell this asks through fails as the contract violation it is
	// rather than as a home that would not resolve.
	//
	// Files.absolute already roots a relative guest path in the same home. That
	// was not a coincidence to preserve so much as a disagreement to end: the
	// file browser and the clone now name the same directory.
	if !path.IsAbs(src.WorkDir) {
		rooted, err := guestPath(ctx, sb, "~/"+src.WorkDir)
		if err != nil {
			return err
		}
		src.WorkDir = rooted
	}
	if err := seedOAuth(ctx, sb, oauth); err != nil {
		return err
	}
	if openCode {
		if err := seedOpenCodeGuest(ctx, sb, oauth, false, false); err != nil {
			return err
		}
	}
	// Ad-hoc sandboxes have no source; all tools and harness assets still run.
	if src.RepoURL != "" {
		if err := clone(ctx, sb, src, report); err != nil {
			return err
		}
	}
	// After the clone: the trust entry is keyed on the directory the clone
	// creates.
	if err := seedClaudeConfig(ctx, sb, src); err != nil {
		return err
	}
	if err := configureClaudeHubMCP(ctx, sb, hubMCP); err != nil {
		return err
	}
	if err := ConfigureGrantHelper(ctx, sb, src); err != nil {
		return err
	}
	// Before the project's setup commands: a setup step pulls a private image
	// or asks the vault for a credential, and both need the node's commands on
	// the guest PATH and the CLI pointed at the helper.
	if err := refreshGuestTools(ctx, sb, cfg, report); err != nil {
		return err
	}
	if err := runSetup(ctx, sb, cfg, src, report); err != nil {
		return err
	}
	if !openCode {
		return nil
	}
	if err := installGuestHarness(ctx, sb, report); err != nil {
		return err
	}
	return RefreshOpenCodeGuestGrants(ctx, sb, oauth, hubMCP)
}

// claudeSettingsPath is Claude Code's user settings document, which holds the
// permission rules.
const claudeSettingsPath = "~/.claude/settings.json"

// configureClaudeHubMCP registers the hub MCP server in ~/.claude.json and its
// allow rule in ~/.claude/settings.json when hubMCP is true, and removes both
// when it is false, so any Claude Code started in the guest finds the server
// configured and pre-allowed (IDL 0102). A document that does not exist is not
// created only to remove an entry from it.
func configureClaudeHubMCP(ctx context.Context, sb *microsandbox.Sandbox, hubMCP bool) error {
	for _, document := range []struct {
		path  string
		merge func(map[string]any, bool)
	}{
		{claudeConfigPath, mergeClaudeHubMCPServer},
		{claudeSettingsPath, mergeClaudeHubMCPAllow},
	} {
		resolved, err := guestPath(ctx, sb, document.path)
		if err != nil {
			return err
		}
		if !hubMCP {
			present, err := sb.FS().Exists(ctx, resolved)
			if err != nil {
				return fmt.Errorf("looking for %s in the guest: %w", document.path, err)
			}
			if !present {
				continue
			}
		}
		if err := seedJSON(ctx, sb, resolved, document.path, func(content map[string]any) {
			document.merge(content, hubMCP)
		}); err != nil {
			return err
		}
	}
	return nil
}

// seedOAuth writes every selected service's sentinel-bearing credential files
// into the guest. Two grants may name the same file — two providers in one
// harness's container — so each seed merges into whatever is there rather than
// replacing it.
func seedOAuth(ctx context.Context, sb *microsandbox.Sandbox, grants []sandbox.OAuthGrant) error {
	for _, grant := range grants {
		// Native OpenCode credentials live only in SQLite, never legacy auth.json.
		if grant.OAuth.OpenCode != nil {
			continue
		}
		for _, seed := range grant.OAuth.Seed {
			resolved, err := guestPath(ctx, sb, seed.Path)
			if err != nil {
				return err
			}
			err = seedJSON(ctx, sb, resolved, "OAuth seed "+seed.Path, func(document map[string]any) {
				mergeOAuthSeed(document, seed, grant.HostFields, grant.AccessSentinel, grant.RefreshSentinel, grant.ExpiresAt)
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// claudeConfigPath is where Claude Code keeps the answers to its first-run
// questions, in the home of whichever user the image runs as.
const claudeConfigPath = "~/.claude.json"

// seedClaudeConfig answers Claude Code's first-run questions in the guest, so
// an unattended session finds them already answered rather than sitting on a
// prompt nobody is there to press a key for. What is written, what it does to
// a declared ANTHROPIC_API_KEY, and which directory it does not cover, are all in
// mergeClaudeConfig.
func seedClaudeConfig(ctx context.Context, sb *microsandbox.Sandbox, src Source) error {
	resolved, err := guestPath(ctx, sb, claudeConfigPath)
	if err != nil {
		return err
	}
	return seedJSON(ctx, sb, resolved, claudeConfigPath, func(document map[string]any) {
		mergeClaudeConfig(document, src.WorkDir, src.Env["ANTHROPIC_API_KEY"])
	})
}

// guestPath resolves a seed's `~/` against the home of the user the image runs
// as, by asking the guest: the host cannot know how an image spells it, and the
// image is the project's to choose. Files.guestHome asks the same question for
// the same reason. An absolute path is already answered and is returned as it
// came.
//
// A home that cannot be resolved fails the preparation rather than falling back
// to /root, which is what this used to assume. A seed written to the wrong home
// is a file the harness never opens: the preparation goes green and the first
// Claude Code run hangs on the prompt the seed exists to answer, which is the failure
// hardest to read from the outside.
//
// Two things Files.guestHome does are deliberately not done here. It caches
// under a sync.Once, because it is long-lived and answers file requests for as
// long as the topic runs, which a preparation is not. And it
// gives its exec a budget, because a file request that hangs hangs a REST
// handler; every exec in this file — the clone and the project's own setup
// commands included — is bounded by the preparation's context instead, and one
// shell here answering to a different clock would be the odd one out.
//
// A preparation asks this a handful of times — once for the working directory,
// once for the Claude Code seed, once per OAuth seed — each beside a git clone
// or a boot. Caching that is state to keep in step for nothing.
func guestPath(ctx context.Context, sb *microsandbox.Sandbox, seedPath string) (string, error) {
	if !strings.HasPrefix(seedPath, "~/") {
		return seedPath, nil
	}
	out, err := sb.Shell(ctx, `printf %s "$HOME"`)
	if err != nil {
		return "", fmt.Errorf("resolving the guest's home for %s: %w", seedPath, err)
	}
	home := strings.TrimSpace(out.Stdout())
	if out.ExitCode() != 0 || !path.IsAbs(home) {
		return "", fmt.Errorf("resolving the guest's home for %s: exit %d, got %q",
			seedPath, out.ExitCode(), home)
	}
	return path.Join(home, strings.TrimPrefix(seedPath, "~/")), nil
}

// seedJSON is the read-merge-write both seeds above do: whatever JSON document
// is already at resolved is handed to merge and written back at 0600, owned by
// the user the image runs as, so a base image that ships its own file keeps
// everything the merge did not touch and the harness can still write it.
// name is what an error calls that file: the seed's own `~/` path, and for an
// OAuth seed which seed it was, since a grant may carry several.
//
// A file that is not there yet is an empty document. That is asked with Exists
// rather than read from the error of the read, because the runtime answers a
// missing path with the same ErrFilesystem it answers every other filesystem
// failure with — its ErrPathNotFound is declared reserved and is never
// returned, so the two cannot be told apart there. Reading it as "the file is
// absent" would have been a guess, and reading it as a failure — which this did
// — failed the preparation of every guest that does not already carry the file,
// which for Claude Code's config is all of them.
func seedJSON(
	ctx context.Context,
	sb *microsandbox.Sandbox,
	resolved, name string,
	merge func(document map[string]any),
) error {
	document := map[string]any{}
	present, err := sb.FS().Exists(ctx, resolved)
	if err != nil {
		return fmt.Errorf("looking for %s in the guest: %w", name, err)
	}
	if present {
		body, err := sb.FS().Read(ctx, resolved)
		if err != nil {
			return fmt.Errorf("reading %s: %w", name, err)
		}
		if err := json.Unmarshal(body, &document); err != nil {
			return fmt.Errorf("seeding the guest: %s is malformed JSON", name)
		}
	}
	merge(document)

	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding %s", name)
	}

	// Written through the guest's own shell rather than the runtime's
	// filesystem API, and that is the difference between a seed the harness can
	// use and one it cannot.
	//
	// The filesystem API is served by the agent, which is the guest's init and
	// runs as root; an exec runs as whichever user the image declares. On an
	// image whose guest is root those are the same and nothing shows. On the
	// release's own default images they are not: the API wrote a root-owned
	// file into an unprivileged user's home, the chmod that followed was an
	// exec and was refused — "securing ~/.claude.json", which is how this was
	// found — and even without the chmod the seed would have been a file the
	// harness that owns the home could not write. A first-run answer the
	// harness cannot update is not an answer.
	//
	// The shell writes as the image's user, so the file belongs to whoever will
	// read it, and `umask 077` gives the 0600 the chmod was for without needing
	// permission to change a mode. It is the same shape RefreshGuestHarness
	// uses for the same reason, base64 included: the content is JSON and never
	// has to survive a shell command line.
	//
	// The read above stays on the filesystem API deliberately — root can read a
	// file whoever owns it, so nothing there depends on the guest's identity.
	if strings.ContainsAny(resolved, "'\n") {
		return fmt.Errorf("the guest path of %s cannot be written safely: %q", name, resolved)
	}
	script := fmt.Sprintf(
		`set -e; umask 077; mkdir -p '%s'; printf %%s '%s' | base64 -d > '%s'`,
		path.Dir(resolved), base64.StdEncoding.EncodeToString(append(encoded, '\n')), resolved,
	)
	out, err := sb.Shell(ctx, script)
	if err != nil {
		return fmt.Errorf("writing %s: %w", name, err)
	}
	if code := out.ExitCode(); code != 0 {
		return fmt.Errorf("writing %s failed with exit %d: %s",
			name, code, quote(out.Stdout()+out.Stderr()))
	}
	return nil
}

// writeGuestFile lands one file in the guest through the guest's own shell,
// owned by the user the image runs as.
//
// Through the shell rather than the runtime's filesystem API for the reason
// seedJSON spells out at length: the API is served by the guest's root-owned
// init, an exec is the image's user, and a file the image's user cannot write
// is a file the harness cannot use. base64 so the content's own quotes and
// newlines never have to survive a shell command line.
func writeGuestFile(
	ctx context.Context, sb *microsandbox.Sandbox, resolved, name string, content []byte,
) error {
	if strings.ContainsAny(resolved, "'\n") {
		return fmt.Errorf("the guest path of %s cannot be written safely: %q", name, resolved)
	}
	script := fmt.Sprintf(
		`set -e; mkdir -p '%s'; printf %%s '%s' | base64 -d > '%s'`,
		path.Dir(resolved), base64.StdEncoding.EncodeToString(content), resolved,
	)
	out, err := sb.Shell(ctx, script)
	if err != nil {
		return fmt.Errorf("writing %s: %w", name, err)
	}
	if code := out.ExitCode(); code != 0 {
		return fmt.Errorf("writing %s failed with exit %d: %s",
			name, code, quote(out.Stdout()+out.Stderr()))
	}

	return nil
}

// requireUserland holds the base image to the strict contract before anything is
// filled in: the userland distributed-sbx's additive layer sits on top of has to be
// there already. A missing requirement fails the preparation here, at
// PhaseChecking, with an error naming exactly what the image lacks — no
// auto-install, no fallback, no silent accommodation. The layer adds
// distributed-node; it does not add the operating system.
//
// It runs before the clone deliberately: the clone rides git, so a missing git
// would otherwise surface as an opaque clone failure rather than as the specific
// "your image has no git" the operator can act on.
func requireUserland(ctx context.Context, sb *microsandbox.Sandbox, cfg *sandbox.Config, report ProgressFunc) error {
	report.report(PhaseChecking, "")

	present, probeErr := pathProbe(ctx, sb)
	if err := checkRequirements(present); err != nil {
		return err
	}
	// Image capability: only a selected GitLab project needs glab. Existing
	// GitHub custom images keep their current userland requirements.
	if cfg.Project.Provider == "gitlab" && !present("glab") {
		return errors.New("base image is missing `glab` on PATH; install glab 1.128.0")
	}
	return *probeErr
}

// pathProbe answers whether a tool is on the guest's PATH, with the probe
// discipline both checking passes share: a probe failure — the guest shell
// itself unreachable — is latched and surfaced rather than read as "the tool
// is absent", because a broken VM is not the same finding as a missing tool,
// and reporting it as one would be a guess.
func pathProbe(ctx context.Context, sb *microsandbox.Sandbox) (func(tool string) bool, *error) {
	var probeErr error
	present := func(tool string) bool {
		if probeErr != nil {
			return true
		}
		out, err := sb.Shell(ctx, "command -v -- "+tool+" >/dev/null 2>&1")
		if err != nil {
			probeErr = fmt.Errorf("probing the image for %s: %w", tool, err)
			return true
		}
		return out.ExitCode() == 0
	}
	return present, &probeErr
}

// requireDeclaredHarnesses holds an image to the project's declaration at the
// same checking phase as the base contract: every harness the project named
// has to have its executable on the guest's PATH before anything is filled in.
// True of a custom image, which declares what is installed in it, and of a
// default-image topic that narrowed the shipped set — the subset has to be
// there too. A topic with OpenCode work (OpenCodeWork) also requires a guest
// opencode, when present, to be the supported native OpenCode V2.
func requireDeclaredHarnesses(
	ctx context.Context, sb *microsandbox.Sandbox, declared []string, openCode bool,
) error {
	// No phase report of its own: this runs inside the PhaseChecking that
	// requireUserland already opened.

	present, probeErr := pathProbe(ctx, sb)
	if err := checkDeclaredHarnesses(declared, sandbox.HarnessBinary, present); err != nil {
		return err
	}
	if *probeErr != nil {
		return *probeErr
	}
	// Version handling: an unsupported opencode fails a topic with OpenCode
	// work here, before any OpenCode command opens its store. A topic without
	// OpenCode work, or a guest without opencode, skips OpenCode.
	if !openCode {
		return nil
	}
	hasOpenCode := present("opencode")
	if *probeErr != nil {
		return *probeErr
	}
	if !hasOpenCode {
		return nil
	}
	return requireGuestOpenCodeVersion(ctx, sb)
}

// requireGuestOpenCodeVersion fails unless the guest's opencode reports a
// supported stable version.
func requireGuestOpenCodeVersion(ctx context.Context, sb *microsandbox.Sandbox) error {
	query, cancel := context.WithTimeout(ctx, opencodeserver.CommandTimeout)
	defer cancel()
	// Run in the guest helper so its native environment's known credentials are
	// redacted before any output is bounded or crosses the guest boundary.
	out, err := sb.Exec(query, LayerBinary, []string{"opencode-seed", "--check-version"})
	if err != nil {
		return fmt.Errorf("query guest OpenCode version: %w", err)
	}
	if out.ExitCode() != 0 {
		return guestOpenCodeCommandFailure("guest opencode --version", out.ExitCode(), out.Stdout(), out.Stderr())
	}
	return nil
}

// RefreshGuestHarness installs the mounted vault command link, replaces the
// OpenCode login plugin package at <OpenCode configuration directory>/distributed
// and has OpenCode create or migrate its store before the grants are seeded.
// Both initial preparation and snapshot-based restart call it, so retained
// disks pick up upgraded bundles and current grant routing without rerunning
// project setup.
//
// Claude Code needs nothing *installed* here: what it needs is its first-run
// state, which seedClaudeConfig writes earlier in the preparation. opencode, by
// contrast, loads a plugin from a file that has to exist before it starts,
// which is what this writes.
//
// openCode is OpenCodeWork for the topic: without it, OpenCode in the guest is
// skipped entirely. hubMCP is the topic's current MCP setting, applied to the
// guest-wide harness configuration as Fill applies it.
func RefreshGuestHarness(ctx context.Context, sb *microsandbox.Sandbox, cfg *sandbox.Config, openCode, hubMCP bool, report ProgressFunc, grants ...sandbox.OAuthGrant) error {
	if err := requireDeclaredHarnesses(ctx, sb, cfg.Harnesses, openCode); err != nil {
		return err
	}
	if err := refreshGuestTools(ctx, sb, cfg, report); err != nil {
		return err
	}
	if err := configureClaudeHubMCP(ctx, sb, hubMCP); err != nil {
		return err
	}
	if !openCode {
		return nil
	}
	if err := installGuestHarness(ctx, sb, report); err != nil {
		return err
	}
	return RefreshOpenCodeGuestGrants(ctx, sb, grants, hubMCP)
}

// installGuestHarness replaces the OpenCode login plugin under the guest
// user's own config directory. A preparation runs it after the project's setup,
// so an upgraded bundle lands whatever the setup did; a restart runs it through
// RefreshGuestHarness beside the tools.
func installGuestHarness(ctx context.Context, sb *microsandbox.Sandbox, report ProgressFunc) error {
	report.report(PhaseHarness, "")
	// In pieces, because one shell argument cannot hold the whole bundle. Any
	// step that fails takes the staged file with it: what is left in the
	// operator's guest home is either the plugin or nothing.
	configDir, err := guestOpenCodeConfigDir(ctx, sb)
	if err != nil {
		return err
	}
	// A guest image without opencode, such as a project image that declares
	// only claude-code, has no OpenCode to install the package for.
	if configDir == "" {
		return nil
	}
	install, err := guestHarnessInstallScripts(configDir)
	if err != nil {
		return err
	}
	for _, step := range install.Steps {
		out, err := sb.Shell(ctx, step)
		if err == nil && out.ExitCode() != 0 {
			err = fmt.Errorf("exit %d: %s", out.ExitCode(), quote(out.Stdout()+out.Stderr()))
		}
		if err != nil {
			// Best effort, and deliberately not the failure the caller is told
			// about: the install is what went wrong.
			if _, cleanupErr := sb.Shell(ctx, install.Cleanup); cleanupErr != nil {
				return fmt.Errorf(
					"installing the opencode plugin in the guest: %w (and the staged file could not be removed: %w)",
					err, cleanupErr,
				)
			}

			return fmt.Errorf("installing the opencode plugin in the guest: %w", err)
		}
	}

	return nil
}

// refreshGuestTools puts the node's own commands on the guest PATH and points
// the guest Docker CLI at the credential helper. It runs before the project's
// setup commands, because a setup step is the first thing in a preparation that
// may `docker pull` a private image or call `distributed-vault`, and a tool
// that arrives after it arrives too late.
//
// Idempotent, and run again by RefreshGuestHarness: the link script accepts its
// own symlink and the credential document is merged rather than rewritten, so
// the restart path installs the same things on a retained disk.
func refreshGuestTools(ctx context.Context, sb *microsandbox.Sandbox, cfg *sandbox.Config, report ProgressFunc) error {
	report.report(PhaseTools, "")
	// /usr/local/bin belongs to guest root, even when the image runs its harnesses
	// as a non-root user. No user profile or image-wide PATH is rewritten.
	for _, tool := range []struct{ name, source, target string }{
		{"distributed-vault", LayerVault, guestVaultCommand},
		{"distributed-fleet", LayerFleet, "/usr/local/bin/distributed-fleet"},
		{"distributed-node", LayerBinary, "/usr/local/bin/distributed-node"},
		{"distributed-browser", LayerBrowser, guestBrowserCommand},
		{"docker-credential-distributed", LayerDockerCredential, guestDockerCredentialCommand},
	} {
		linked, err := sb.Exec(ctx, "/bin/sh",
			[]string{"-c", guestToolLinkScript, tool.name, tool.source, tool.target},
			microsandbox.WithExecUser("0"))
		if err != nil {
			return fmt.Errorf("installing the %s command in the guest: %w", tool.name, err)
		}
		if code := linked.ExitCode(); code != 0 {
			return fmt.Errorf("installing the %s command in the guest failed with exit %d: %s",
				tool.name, code, quote(linked.Stdout()+linked.Stderr()))
		}
	}
	return configureDockerCredentialHelpers(ctx, sb, cfg)
}

// configureDockerCredentialHelpers points the guest's Docker CLI at
// docker-credential-distributed for the registry hosts the operator approved
// for this topic's guest, and takes the entry away again for hosts that are no
// longer approved. It runs on every refresh, so a withdrawn approval stops
// being configured at the topic's next restart rather than only at its next
// creation. What the merge touches and what it leaves alone is
// mergeDockerCredentialHelpers.
//
// Nothing is written where managed Docker is off: without a Docker daemon in
// the guest there is no CLI to configure, and a file written anyway would be
// one whose reason an operator could not see.
func configureDockerCredentialHelpers(ctx context.Context, sb *microsandbox.Sandbox, cfg *sandbox.Config) error {
	var hosts []string
	if cfg.ManagedStorage != nil && cfg.ManagedStorage.Settings.Enabled {
		hosts = cfg.GuestRegistries
	}
	resolved, err := guestPath(ctx, sb, dockerConfigPath)
	if err != nil {
		return err
	}
	if len(hosts) == 0 {
		// Nothing to configure. A guest that never had a config keeps not having
		// one; a guest that has one is still visited, because the entries an
		// earlier refresh wrote have to go when the approval behind them did.
		present, err := sb.FS().Exists(ctx, resolved)
		if err != nil {
			return fmt.Errorf("looking for %s in the guest: %w", dockerConfigPath, err)
		}
		if !present {
			return nil
		}
	}
	return seedJSON(ctx, sb, resolved, dockerConfigPath, func(document map[string]any) {
		mergeDockerCredentialHelpers(document, hosts)
	})
}

// tokenVar is the environment variable the clone's credential helper
// (EnvCredentialHelper) reads. What it holds is the topic's clone
// placeholder, never the PAT: the runtime injects the same variable into the
// guest with the placeholder as its value, and the clone sets it explicitly on
// git's exec so the helper's answer does not depend on that injection.
const tokenVar = "DISTRIBUTED_CLONE_TOKEN"

func clone(ctx context.Context, sb *microsandbox.Sandbox, src Source, report ProgressFunc) error {
	report.report(PhaseCloning, "")

	// The helper is bound to the repository's own scheme and host, so a
	// redirect to anywhere else is answered by no helper at all rather than by
	// this one handing the placeholder to wherever it was pointed — and the
	// wire substitution is bound the same way, so even the placeholder is
	// worth nothing off the repo host.
	repo, err := url.Parse(src.RepoURL)
	if err != nil {
		return fmt.Errorf("source: %s is not a URL: %w", src.RepoURL, err)
	}
	if repo.Scheme == "" || repo.Host == "" {
		return fmt.Errorf("source: %s names no scheme and host to clone from", src.RepoURL)
	}

	args := []string{
		"-c", fmt.Sprintf("credential.%s://%s.helper=%s", repo.Scheme, repo.Host, EnvCredentialHelper(tokenVar)),
		"clone", "--", src.RepoURL, src.WorkDir,
	}
	env := map[string]string{
		tokenVar: src.Placeholder,
		// Without this git waits on a terminal that is not there when a
		// credential is refused, and a preparation hangs instead of failing.
		"GIT_TERMINAL_PROMPT": "0",
	}

	code, out, err := stream(ctx, sb, PhaseCloning, report, "git", args,
		microsandbox.WithExecEnv(env))
	if err != nil {
		return fmt.Errorf("cloning %s: %w", src.RepoURL, err)
	}
	if code != 0 {
		return fmt.Errorf("cloning %s failed with exit %d: %s", src.RepoURL, code, quote(out))
	}
	return nil
}

// ConfigureGrantHelper makes the explicit repo-service grant durable for git:
// a credential helper in the clone's own .git/config, bound to the
// repository's scheme and host exactly as the clone's one-shot helper was,
// answering from the environment variable the runtime injects with the
// granted placeholder. It is what lets a later in-guest fetch or push
// authenticate without anyone re-supplying a credential — the helper emits the
// placeholder, and the wire substitutes it toward the approved hosts alone.
// gh is not configured here: GITHUB_TOKEN in the environment is its native
// credential and it never asks git.
//
// Written only when the grant is present. Without it the clone's helper dies
// with the clone command, which is the point: an ungranted guest's later git
// traffic is honestly unauthenticated.
func ConfigureGrantHelper(ctx context.Context, sb *microsandbox.Sandbox, src Source) error {
	if src.TokenEnv == "" {
		return nil
	}
	// A restart can add a service grant without recloning the retained working
	// disk. Resolve its checkout exactly as initial preparation does.
	if !path.IsAbs(src.WorkDir) {
		rooted, err := guestPath(ctx, sb, "~/"+src.WorkDir)
		if err != nil {
			return err
		}
		src.WorkDir = rooted
	}
	// The URL parsed here is the one clone() just cloned, so it parses; the
	// error path exists for the caller that skipped the clone.
	repo, err := url.Parse(src.RepoURL)
	if err != nil {
		return fmt.Errorf("source: %s is not a URL: %w", src.RepoURL, err)
	}

	key := fmt.Sprintf("credential.%s://%s.helper", repo.Scheme, repo.Host)
	scope := "--local"
	if src.TokenEnv == "GITLAB_TOKEN" {
		// An explicit GitLab API grant also permits glab's later HTTPS clones.
		// git clone does not read the current repository's local helper. The
		// hostname-bound global helper reads only a placeholder from the env;
		// neither it nor any glab login file contains the project PAT.
		scope = "--global"
	}
	out, err := sb.Exec(ctx, "git",
		[]string{"config", scope, key, EnvCredentialHelper(src.TokenEnv)},
		microsandbox.WithExecCwd(src.WorkDir))
	if err != nil {
		return fmt.Errorf("configuring the granted credential helper: %w", err)
	}
	if code := out.ExitCode(); code != 0 {
		return fmt.Errorf("configuring the granted credential helper failed with exit %d: %s",
			code, quote(out.Stdout()+out.Stderr()))
	}
	return nil
}

func runSetup(ctx context.Context, sb *microsandbox.Sandbox, cfg *sandbox.Config, src Source, report ProgressFunc) error {
	for i, command := range cfg.Setup {
		phase := SetupPhase(i+1, len(cfg.Setup), command)
		report.report(phase, "")

		opts := []microsandbox.ExecOption{microsandbox.WithExecCwd(src.WorkDir)}
		if len(src.Env) > 0 {
			opts = append(opts, microsandbox.WithExecEnv(src.Env))
		}
		code, out, err := stream(ctx, sb, phase, report, "/bin/sh", []string{"-c", command}, opts...)
		if err != nil {
			return fmt.Errorf("setup command %d/%d, %q: %w", i+1, len(cfg.Setup), command, err)
		}
		if code != 0 {
			return fmt.Errorf("setup command %d/%d, %q, failed with exit %d: %s",
				i+1, len(cfg.Setup), command, code, quote(out))
		}
	}
	return nil
}

// stream runs one command in the guest, forwards its output to report as it
// arrives, and returns its exit code with the tail of what it wrote.
func stream(
	ctx context.Context,
	sb *microsandbox.Sandbox,
	phase string,
	report ProgressFunc,
	cmd string,
	args []string,
	opts ...microsandbox.ExecOption,
) (int, string, error) {
	handle, err := sb.ExecStream(ctx, cmd, args, opts...)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = handle.Close() }()

	var (
		collected tail
		exit      int
		exited    bool
	)
	for {
		event, err := handle.Recv(ctx)
		if err != nil {
			return 0, "", err
		}
		switch event.Kind {
		case microsandbox.ExecEventStdout, microsandbox.ExecEventStderr:
			collected.add(event.Data)
			report.report(phase, bound(event.Data))
		case microsandbox.ExecEventExited:
			exit, exited = event.ExitCode, true
		case microsandbox.ExecEventFailed:
			return 0, "", fmt.Errorf("%s never started: %v", cmd, event.Failure)
		case microsandbox.ExecEventDone:
			if !exited {
				return 0, "", fmt.Errorf("%s ended without an exit code", cmd)
			}
			return exit, collected.String(), nil
		}
	}
}
