//go:build sandboxvm

package smoke

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

// declaredKeyPlaceholder stands in for a project that declared
// ANTHROPIC_API_KEY: what reaches the guest is a placeholder, never a key.
const declaredKeyPlaceholder = "distributed-secret-7c1a9f4b2e8d6035a1"

// stepPrepare is *Contents at birth*: the clone lands from a server that
// demanded the credential, the exposed paths are read-only mounts that stay
// live against the host, the setup commands run in order in the clone, the
// harness is wired, and the credential is nowhere in the guest — while the
// explicit GitHub grant leaves a durable helper that authenticates later git
// traffic through the same wire substitution.
func stepPrepare(t *testing.T, s *smoke) {
	// The precondition the clone assertion rests on: nothing is there yet.
	home := s.must(t, `printf %s "$HOME"`)
	s.cloneDir = home + "/" + cloneWorkDir
	if out, _ := s.probe(t, "ls "+s.cloneDir); !strings.Contains(out, "No such file") {
		t.Fatalf("the working directory already holds %q before preparation", out)
	}
	provideGH(t, s)
	if !vm.OpenCodeWork(s.cfg.Harnesses) {
		t.Fatalf("the smoke declares %q, want opencode so preparation does OpenCode work", s.cfg.Harnesses)
	}
	if got := strings.TrimSpace(s.must(t, "opencode --version")); got != "opencode v2.2.6" {
		t.Fatalf("the smoke's project image must carry the pinned native OpenCode CLI, got %q", got)
	}

	// Settings identity is provisioned before project setup even without keys
	// or signing. Setup and later terminals must read the same managed defaults.
	if _, err := s.m.ProvisionSSH(s.ctx, smokeTopic, 1, sshkeys.Snapshot{
		Revision: 1, KnownHosts: sshkeys.BundledKnownHosts(), Keys: []sshkeys.Key{},
		Settings: sshkeys.Settings{CommitterName: unsignedCommitterName, CommitterEmail: unsignedCommitterEmail},
	}); err != nil {
		t.Fatalf("provisioning unsigned Settings identity: %v", err)
	}

	var rec recorder
	src := vm.Source{
		RepoURL:     s.repoURL,
		Placeholder: s.secret.Placeholder(),
		WorkDir:     cloneWorkDir,
		TokenEnv:    "GITHUB_TOKEN",
		Env:         map[string]string{"ANTHROPIC_API_KEY": declaredKeyPlaceholder},
	}
	// Keys a login wrote before preparation, which the hub MCP registration
	// keeps (stepGuestMCPConfig).
	seedGuestMCPDocuments(t, s)
	if err := vm.Prepare(s.ctx, s.sandbox(t), s.cfg, src, nil, vm.OpenCodeWork(s.cfg.Harnesses), true, rec.report); err != nil {
		t.Fatalf("preparing %s: %v", smokeTopic, err)
	}

	// The clone, in the guest's home.
	if out, exit := s.sh(t, "cat "+s.cloneDir+"/README.md"); exit != 0 ||
		!strings.Contains(out, "the repository the topic is born from") {
		t.Errorf("the clone's README reads %q, exit %d", out, exit)
	}
	if out, _ := s.sh(t, "git -C "+s.cloneDir+" log --oneline | wc -l"); out != "1" {
		t.Errorf("the clone has %q commits, want 1", out)
	}

	// The exposed paths: both files, the symlinked one as the file it pointed
	// at, each a read-only virtiofs mount.
	for _, name := range []string{"compose.override.yaml", "compose.link.yaml"} {
		if out, exit := s.sh(t, "cat "+vm.HostMount+"/"+name); exit != 0 || out != "services: {}" {
			t.Errorf("%s/%s reads %q, exit %d", vm.HostMount, name, out, exit)
		}
		requireReadOnlyMount(t, s, vm.HostMount+"/"+name, virtiofsShare)
	}
	// A directory is one mount of the host's directory: what the host adds
	// afterwards is there without a reboot.
	requireReadOnlyMount(t, s, vm.HostMount+"/scripts", virtiofsShare)
	if err := os.WriteFile(filepath.Join(s.checkout, "scripts", "later.sh"), []byte("echo later\n"), 0o644); err != nil {
		t.Fatalf("writing to the host checkout: %v", err)
	}
	if out, exit := s.sh(t, "cat "+vm.HostMount+"/scripts/later.sh"); exit != 0 || !strings.Contains(out, "echo later") {
		t.Errorf("a file the host added after boot reads %q, exit %d — the mount is not live", out, exit)
	}
	// An exposed directory that holds nothing is still a mount.
	requireReadOnlyMount(t, s, vm.HostMount+"/empty", virtiofsShare)

	// The setup commands, in the clone and in order.
	if out, exit := s.sh(t, "cat "+s.cloneDir+"/staged.yaml"); exit != 0 || out != "services: {}" {
		t.Errorf("the first setup command left %q, exit %d", out, exit)
	}
	if out, exit := s.sh(t, "cat "+s.cloneDir+"/branch"); exit != 0 || out != "main" {
		t.Errorf("the second setup command ran outside the clone: %q, exit %d", out, exit)
	}
	for _, file := range []string{"setup-author", "setup-committer"} {
		if got := strings.TrimSpace(s.must(t, "cat "+s.cloneDir+"/"+file)); !strings.HasPrefix(got, unsignedCommitterName+" <"+unsignedCommitterEmail+"> ") {
			t.Errorf("%s recorded %q, want the unsigned Settings identity", file, got)
		}
	}
	if got := strings.TrimSpace(s.must(t, "cat "+s.cloneDir+"/setup-signing")); got != "false" {
		t.Errorf("setup commit.gpgsign = %q, want false", got)
	}

	// The OpenCode login plugin and nothing else, byte for byte what the
	// share directory holds, at the guest location its configuration declares.
	pluginFiles, err := vm.OpenCodeLoginFiles()
	if err != nil {
		t.Fatalf("the OpenCode login plugin: %v — run `make plugins` before this suite", err)
	}
	for _, file := range pluginFiles {
		if out, exit := s.sh(t, `cat "$HOME/.config/opencode/`+vm.OpenCodeGuestPackageDirectory+`/`+file.Name+`"`); exit != 0 ||
			out != strings.TrimSpace(string(file.Content)) {
			t.Errorf("OpenCode login plugin member %s was not installed in the guest: exit %d, %d bytes", file.Name, exit, len(out))
		}
	}
	if out := s.must(t, `LC_ALL=C ls "$HOME/.config/opencode/`+vm.OpenCodeGuestPackageDirectory+`"`); strings.Join(strings.Fields(out), " ") != "THIRD_PARTY_NOTICES.txt index.js package.json" {
		t.Errorf("the guest's OpenCode package holds %q, want only the login plugin's index.js, package.json and THIRD_PARTY_NOTICES.txt", out)
	}

	requireClaudeFirstRun(t, s)

	want := []string{
		vm.PhaseChecking,
		vm.PhaseCloning,
		vm.PhaseTools,
		vm.SetupPhase(1, 3, s.cfg.Setup[0]),
		vm.SetupPhase(2, 3, s.cfg.Setup[1]),
		vm.SetupPhase(3, 3, s.cfg.Setup[2]),
		vm.PhaseHarness,
	}
	if got := rec.phases(); !slices.Equal(got, want) {
		t.Errorf("phases %q, want %q", got, want)
	}

	// The substitution from both sides: the server refused anything but the
	// real token and the clone landed, while the guest holds the placeholder.
	env := s.must(t, "env")
	if !strings.Contains(env, s.secret.Placeholder()) {
		t.Error("the guest's environment does not hold the clone placeholder")
	}
	if !strings.Contains(env, "GITHUB_TOKEN="+vm.GuestGitHubTokenPlaceholder) {
		t.Errorf("the guest's environment does not hold the granted placeholder: %q", env)
	}
	requireTokenNowhere(t, s)
	if remote, _ := s.sh(t, "git -C "+s.cloneDir+" remote get-url origin"); strings.Contains(remote, cloneToken) {
		t.Errorf("the clone's remote carries the token: %q", remote)
	}
	if strings.Contains(rec.output(), cloneToken) {
		t.Error("the clone token was reported to the caller")
	}

	// The grant: a durable helper in the clone's config that reads the
	// variable and carries no value of its own, and fresh contact with the
	// server after the clone that authenticates through it.
	helper, exit := s.sh(t, "git -C "+s.cloneDir+" config --local --get-regexp '^credential\\.'")
	if exit != 0 || !strings.Contains(helper, `"$GITHUB_TOKEN"`) {
		t.Fatalf("the granted clone has no durable helper reading GITHUB_TOKEN: exit %d, %q", exit, helper)
	}
	if strings.Contains(helper, cloneToken) || strings.Contains(helper, s.secret.Placeholder()) {
		t.Fatalf("the durable helper carries a value instead of the variable: %q", helper)
	}
	requireGrantLive(t, s)
	requireTokenNowhere(t, s)
}

// provideGH puts a gh on the guest's PATH so the image contract is satisfied.
// Nothing here invokes gh; the contract's own refusal of an image without it
// is prepare.go's unit tests'.
func provideGH(t *testing.T, s *smoke) {
	t.Helper()
	s.must(t, `printf '#!/bin/sh\n' > /usr/local/bin/gh && chmod +x /usr/local/bin/gh`)
}

// requireGrantLive is git traffic after the clone with no credential supplied
// anywhere: the server refuses anything without the real token, so exit 0 is
// that token arriving server-side, substituted on the wire for the placeholder
// the durable helper emitted.
func requireGrantLive(t *testing.T, s *smoke) {
	t.Helper()

	for _, command := range []string{"git ls-remote origin HEAD", "git fetch origin"} {
		if out, exit := s.probe(t, "cd "+s.cloneDir+" && GIT_TERMINAL_PROMPT=0 "+command); exit != 0 {
			t.Fatalf("%s over the durable helper failed with exit %d: %q", command, exit, out)
		}
	}
}

// requireTokenNowhere: the real token is in no guest process's environment and
// nowhere on the guest's disk.
func requireTokenNowhere(t *testing.T, s *smoke) {
	t.Helper()

	quoted := strconv.Quote(cloneToken)
	if held, _ := s.sh(t, "grep -l "+quoted+" /proc/*/environ 2>/dev/null"); held != "" {
		t.Errorf("a process in the guest holds the clone token: %q", held)
	}
	if found, _ := s.sh(t, "grep -rl "+quoted+" /root /etc /home /var /opt 2>/dev/null"); found != "" {
		t.Errorf("the clone token is on the guest's disk, in %q", found)
	}
}

// requireClaudeFirstRun is Claude Code's first-run state in the guest's own
// home: onboarding done, a theme, the clone trusted, and the declared key
// approved by its last twenty characters. Without any one an unattended
// session sits on a prompt nobody answers.
func requireClaudeFirstRun(t *testing.T, s *smoke) {
	t.Helper()

	config := s.must(t, `cat "$HOME/.claude.json"`)
	var claude struct {
		HasCompletedOnboarding bool   `json:"hasCompletedOnboarding"`
		Theme                  string `json:"theme"`
		Projects               map[string]struct {
			HasTrustDialogAccepted        bool `json:"hasTrustDialogAccepted"`
			HasCompletedProjectOnboarding bool `json:"hasCompletedProjectOnboarding"`
		} `json:"projects"`
		CustomAPIKeyResponses struct {
			Approved []string `json:"approved"`
			Rejected []string `json:"rejected"`
		} `json:"customApiKeyResponses"`
	}
	if err := json.Unmarshal([]byte(config), &claude); err != nil {
		t.Fatalf("$HOME/.claude.json is not the JSON Claude Code reads: %v, %q", err, config)
	}
	if !claude.HasCompletedOnboarding || claude.Theme == "" {
		t.Errorf("the guest's Claude Code would still ask its first-run questions: %+v", claude)
	}
	project := claude.Projects[s.cloneDir]
	if !project.HasTrustDialogAccepted || !project.HasCompletedProjectOnboarding {
		t.Errorf("the clone is not trusted in the guest's Claude Code: %+v", claude.Projects)
	}
	if want := []string{declaredKeyPlaceholder[len(declaredKeyPlaceholder)-20:]}; !slices.Equal(claude.CustomAPIKeyResponses.Approved, want) {
		t.Errorf("approved keys are %q, want %q", claude.CustomAPIKeyResponses.Approved, want)
	}
	if claude.CustomAPIKeyResponses.Rejected == nil {
		t.Error("the key answer has no rejected list")
	}
}

// stepGuestLayer is the tamper-proofing: the /opt/distributed layer is this
// tree's guest image, attached read-only, nosuid and nodev, carrying every
// binary the guest runs through, and root in the guest can neither overwrite,
// chmod nor remove them. The vault command resolves from a non-root login
// shell after each of the two installs that link it.
func stepGuestLayer(t *testing.T, s *smoke) {
	if _, exit := s.sh(t, "test -x "+vm.LayerBrowser); exit != 0 {
		t.Fatal("the browser helper is not executable on the guest layer")
	}
	for _, binary := range []string{vm.LayerBinary, vm.LayerMCP, vm.LayerVault} {
		// The pipeline's exit is head's: a missing binary fails here, by name.
		if _, exit := s.sh(t, "test -x "+binary); exit != 0 {
			t.Errorf("the guest binary is not present and executable at %s", binary)
			continue
		}
		if out, exit := s.sh(t, binary+" --help 2>&1 | head -n 1"); exit != 0 || out == "" {
			t.Errorf("the guest binary %s did not run: %q, exit %d", binary, out, exit)
		}
	}
	// Docker's credential helper speaks the CLI's protocol, where `version`
	// answers without a request on stdin.
	if _, exit := s.sh(t, "test -x "+vm.LayerDockerCredential); exit != 0 {
		t.Errorf("the guest binary is not present and executable at %s", vm.LayerDockerCredential)
	} else if out, exit := s.sh(t, vm.LayerDockerCredential+" version"); exit != 0 || out == "" {
		t.Errorf("the guest binary %s did not run: %q, exit %d", vm.LayerDockerCredential, out, exit)
	}
	if _, exit := s.sh(t, "test -x "+vm.LayerSSHAgent); exit != 0 {
		t.Errorf("the SSH helper is not present and executable at %s", vm.LayerSSHAgent)
	}

	// The operator types the command name in a login shell, whose profile
	// resets PATH: an absolute path proves nothing about that.
	sb := s.sandbox(t)
	for range 2 { // Initial preparation and the retained-disk refresh share the installer.
		if err := vm.RefreshGuestHarness(s.ctx, sb, s.cfg, vm.OpenCodeWork(s.cfg.Harnesses), false, nil); err != nil {
			t.Fatal(err)
		}
		out, err := sb.Exec(s.ctx, "/bin/sh", []string{"-lc", `test "$(id -u)" = 65534 && test "$(command -v distributed-vault)" = /usr/local/bin/distributed-vault && distributed-vault --version`},
			microsandbox.WithExecUser("65534"),
			microsandbox.WithExecEnv(map[string]string{"HOME": "/tmp", "PATH": "/usr/bin:/bin"}))
		if err != nil {
			t.Fatal(err)
		}
		if out.ExitCode() != 0 || !strings.HasPrefix(strings.TrimSpace(out.Stdout()), "distributed-vault version ") {
			t.Fatalf("a non-root login shell cannot run the vault command: exit=%d stdout=%q stderr=%q", out.ExitCode(), out.Stdout(), out.Stderr())
		}
	}

	requireReadOnlyMount(t, s, vm.LayerMount, guestImageDisk)
	for _, tamper := range []string{"echo tampered > " + vm.LayerBinary, "chmod +w " + vm.LayerBinary, "rm -f " + vm.LayerBinary, "echo tampered > " + vm.LayerMCP, "chmod +w " + vm.LayerMCP, "rm -f " + vm.LayerMCP} {
		if _, exit := s.sh(t, tamper); exit == 0 {
			t.Errorf("the guest's root got away with %q on its own report binary", tamper)
		}
	}
}

// mountShape is what a read-only mount looks like in the guest's /proc/mounts:
// the filesystem type, and the options it carries beyond `ro`. The guest gets
// read-only paths by two mechanisms, and a path that silently changed
// mechanism has changed what the guest can do to it.
type mountShape struct {
	what    string
	fstype  string
	options []string
}

// virtiofsShare is a host directory handed to the guest: `host.expose`.
var virtiofsShare = mountShape{what: "the virtiofs share of a host path", fstype: "virtiofs"}

// guestImageDisk is the /opt/distributed layer, one raw ext4 image attached as
// a block device. nosuid and nodev are set at the mount and nothing else would
// notice their going.
var guestImageDisk = mountShape{
	what:    "the guest image, attached as a read-only block device",
	fstype:  "ext4",
	options: []string{"nosuid", "nodev"},
}

// requireReadOnlyMount holds a guest path to the containment a copy could not
// give: a real mount of the right mechanism, read-only in the kernel, that the
// guest — root — can neither write to nor chmod into something it can write
// to.
func requireReadOnlyMount(t *testing.T, s *smoke, guestPath string, shape mountShape) {
	t.Helper()

	mounts, exit := s.sh(t, "grep ' "+guestPath+" ' /proc/mounts")
	if exit != 0 {
		t.Errorf("%s is not a mount in the guest at all", guestPath)
		return
	}
	fields := strings.Fields(mounts)
	if len(fields) < 4 {
		t.Fatalf("%s has a /proc/mounts line %q with no options", guestPath, mounts)
	}
	if fields[2] != shape.fstype {
		t.Errorf("%s is mounted as %q, want %s (%s)", guestPath, mounts, shape.what, shape.fstype)
	}
	// Options matched as whole elements: a substring would find `ro` in
	// `rootcontext` and `dev` in `nodev`.
	options := strings.Split(fields[3], ",")
	for _, option := range append([]string{"ro"}, shape.options...) {
		if !slices.Contains(options, option) {
			t.Errorf("%s is mounted %q, want %s among its options", guestPath, mounts, option)
		}
	}

	if who, _ := s.sh(t, "id -un"); who != "root" {
		t.Fatalf("the guest runs as %q — the containment assertions below mean nothing", who)
	}
	target := guestPath
	if _, exit := s.sh(t, "test -d "+guestPath); exit == 0 {
		target = guestPath + "/written-by-the-guest"
		if _, exit := s.sh(t, "touch "+target); exit == 0 {
			t.Errorf("the guest created %s inside the read-only mount", target)
		}
		if _, exit := s.sh(t, "chmod 0777 "+guestPath); exit == 0 {
			t.Errorf("the guest chmodded the read-only directory %s", guestPath)
		}
		return
	}
	for _, tamper := range []string{"echo owned > " + target, "chmod +w " + target, "rm -f " + target} {
		if _, exit := s.sh(t, tamper); exit == 0 {
			t.Errorf("the guest got away with %q", tamper)
		}
	}
}
