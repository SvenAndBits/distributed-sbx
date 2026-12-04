//go:build sandboxvm

package sshproof

import (
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

const (
	terraformProofVersion = "1.17.1"
	terraformProjectDir   = "ssh-test-tools"
	terraformGuestDir     = vm.HostMount + "/" + terraformProjectDir
	terraformGuestBinary  = terraformGuestDir + "/terraform"
	terraformSetupDir     = ".ssh-terraform-proof"
	sshTraceEdgeBytes     = 1200
)

// TerraformProject adds a project-provided toolchain and a private SSH module to
// the real production preparation fixture. The production base image, support
// layer, node daemon, hub signer and keyless broker are unchanged.
type TerraformProject struct {
	Project          Project
	KnownHosts       string
	toolSHA256       string
	server           *Repository
	sshCommand       string
	port             string
	authenticationID string
}

func NewTerraformProject(t *testing.T, ctx context.Context, authentication sshkeys.Key) *TerraformProject {
	t.Helper()
	public, err := sshkeys.PublicKey(authentication.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	repository, commit := ModuleRepository(t, ctx)
	server := ServeGuestRepository(t, ctx, repository, []ssh.PublicKey{public})
	_, port, err := net.SplitHostPort(server.Address)
	if err != nil {
		t.Fatal(err)
	}
	// Only routing changes: identity selection and strict trust come from the
	// production Host github.com block, not fixture -i/IdentitiesOnly options.
	route := "ssh -o HostName=" + vm.RuntimeHostAlias + " -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no"
	fixture := &TerraformProject{KnownHosts: server.KnownHost, server: server, sshCommand: route, port: port, authenticationID: authentication.ID}
	fixture.Project = Project{
		Allow:  []string{server.Address},
		Expose: []string{terraformProjectDir},
		Setup:  []string{"export GIT_SSH_COMMAND=" + ShellQuote(route) + "\n" + terraformSetupScript()},
	}
	fixture.Project.Stage = func(t *testing.T, _ context.Context, checkout string) {
		t.Helper()
		directory := filepath.Join(checkout, terraformProjectDir)
		// Defend the fixture checkout: never overwrite content from the demo repo.
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatalf("create project-supplied Terraform directory: %v", err)
		}
		if err := os.Chmod(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		fixture.toolSHA256 = copyStaticTerraform(t, filepath.Join(directory, "terraform"))
		if err := os.Mkdir(filepath.Join(directory, "provider-mirror"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(directory, "provider-mirror"), 0o755); err != nil {
			t.Fatal(err)
		}
		module := "module \"private\" {\n  source = " + strconv.Quote("git::ssh://git@github.com:"+port+"/module.git?ref="+commit) + "\n}\n"
		cli := "disable_checkpoint = true\nprovider_installation {\n  filesystem_mirror {\n    path = " + strconv.Quote(terraformGuestDir+"/provider-mirror") + "\n  }\n}\n"
		for name, contents := range map[string]string{"main.tf": module, "terraform.rc": cli} {
			if err := os.WriteFile(filepath.Join(directory, name), []byte(contents), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(directory, name), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	environmentProject(&fixture.Project)
	return fixture
}

// copyStaticTerraform executes only when the remote test stages its project.
// A Nix wrapper, another platform/architecture, dynamic loader, dependency or
// runpath is a failed prerequisite, never permission to run Terraform on the host
// instead. The guest itself checks the exact tool version before module init.
func copyStaticTerraform(t *testing.T, destination string) string {
	t.Helper()
	binary, err := exec.LookPath("terraform")
	if err != nil {
		t.Fatalf("remote sandboxssh job needs pinned Linux Terraform %s on PATH", terraformProofVersion)
	}
	source, err := os.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := source.Close(); err != nil {
			t.Error(err)
		}
	}()
	image, err := elf.NewFile(source)
	if err != nil {
		t.Fatal("pinned Terraform must be a static Linux ELF binary, not a script, wrapper or host-platform binary")
	}
	machine, supported := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}[runtime.GOARCH]
	if !supported || image.Class != elf.ELFCLASS64 || image.Data != elf.ELFDATA2LSB || image.Machine != machine {
		t.Fatal("project Terraform binary does not match this VM's Linux architecture")
	}
	for _, program := range image.Progs {
		if program.Type == elf.PT_INTERP {
			t.Fatal("project Terraform has a runtime interpreter; stage the pinned static Linux binary in CI")
		}
	}
	for _, tag := range []elf.DynTag{elf.DT_NEEDED, elf.DT_RPATH, elf.DT_RUNPATH} {
		values, err := image.DynString(tag)
		if err != nil {
			t.Fatal(err)
		}
		if len(values) != 0 {
			t.Fatalf("project Terraform requires dynamic dependencies or a runpath (%s); a Nix runtime must not enter the guest", tag)
		}
	}
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(output, digest), source)
	modeErr := output.Chmod(0o755)
	closeErr := output.Close()
	if copyErr != nil {
		t.Fatal(copyErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if modeErr != nil {
		t.Fatal(modeErr)
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func terraformEnvironment() string {
	return "export CHECKPOINT_DISABLE=1 TF_IN_AUTOMATION=1\n" +
		"export TF_CLI_CONFIG_FILE=" + ShellQuote(terraformGuestDir+"/terraform.rc") + "\n" +
		"test \"$SSH_AUTH_SOCK\" = " + ShellQuote(vm.SSHSocket) + "\n" +
		"test ! -d /nix/store\n" +
		"version=$(" + ShellQuote(terraformGuestBinary) + " version)\n" +
		"test \"$(printf '%s\\n' \"$version\" | sed -n '1p')\" = " + ShellQuote("Terraform v"+terraformProofVersion) + "\n"
}

func terraformSetupScript() string {
	return "set -eu\n" + terraformEnvironment() + sshTraceScript() +
		"root=\"$PWD/" + terraformSetupDir + "\"\n" +
		"mkdir \"$root\"\n" +
		"cp " + ShellQuote(terraformGuestDir+"/main.tf") + " \"$root/main.tf\"\n" +
		"export TF_DATA_DIR=\"$root/.terraform\"\n" +
		ShellQuote(terraformGuestBinary) + " -chdir=\"$root\" init -backend=false -input=false -no-color\n" +
		ShellQuote(terraformGuestBinary) + " version -json > \"$root/tool-version.json\"\n" +
		"test ! -e \"$root/.terraform.lock.hcl\"\n"
}

// Keep both ends of a failed client trace inside the preparation's 4 KiB tail,
// rather than letting routine algorithm lists push out the handshake boundary.
func sshTraceScript() string {
	return "ssh_trace=$(mktemp)\n" +
		"trap 'status=$?; if [ \"$status\" -ne 0 ]; then printf \"\\nSSH trace beginning:\\n\" >&2; head -c " + strconv.Itoa(sshTraceEdgeBytes) + " \"$ssh_trace\" >&2; printf \"\\nSSH trace end:\\n\" >&2; tail -c " + strconv.Itoa(sshTraceEdgeBytes) + " \"$ssh_trace\" >&2; fi; rm -- \"$ssh_trace\"; exit \"$status\"' EXIT\n" +
		"export GIT_SSH_COMMAND=\"$GIT_SSH_COMMAND -vvv -E \\\"$ssh_trace\\\"\"\n"
}

// CheckSetup is called only after the real node reports successful preparation.
// The module therefore had to authenticate from inside the VM during project
// setup, before any managed session existed.
func (f *TerraformProject) CheckSetup(t *testing.T, ctx context.Context, production *ProductionSandbox) {
	t.Helper()
	configuration := production.Run(t, ctx, f.sshCommand+" -G -p "+f.port+" github.com")
	if !strings.Contains(configuration, "identitiesonly yes") || !strings.Contains(configuration, "identityfile "+vm.SSHConfigDir+"/"+f.authenticationID+".pub") {
		t.Fatal("Terraform did not use the production authentication pin")
	}
	observed := f.server.Observations()
	if observed.Authenticated == 0 || observed.Uploads == 0 || observed.Offers != observed.Authenticated {
		t.Fatal("setup offered unrelated agent identities instead of the production pin")
	}
	versionFile := production.WorkDir + "/" + terraformSetupDir + "/tool-version.json"
	version, err := production.Sandbox.FS().Read(ctx, versionFile)
	if err != nil {
		t.Fatal(err)
	}
	var tool struct {
		Version  string `json:"terraform_version"`
		Platform string `json:"platform"`
	}
	if err := json.Unmarshal(version, &tool); err != nil {
		t.Fatal(err)
	}
	if tool.Version != terraformProofVersion || tool.Platform != "linux_"+runtime.GOARCH {
		t.Fatalf("guest used Terraform %q on %q, not the pinned project toolchain", tool.Version, tool.Platform)
	}
	module, err := production.Sandbox.FS().ReadString(ctx, production.WorkDir+"/"+terraformSetupDir+"/.terraform/modules/private/main.tf")
	if err != nil || module != ModuleContents {
		t.Fatal("production VM setup did not retrieve the real private Git module")
	}
	answer := production.Run(t, ctx, "sha256sum "+ShellQuote(terraformGuestBinary))
	if fields := strings.Fields(answer); len(fields) != 2 || fields[0] != f.toolSHA256 {
		t.Fatal("the guest Terraform binary differs from the statically checked project file")
	}
	readonly := false
	for _, line := range strings.Split(production.Run(t, ctx, "cat /proc/mounts"), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && fields[1] == terraformGuestDir {
			for _, option := range strings.Split(fields[3], ",") {
				readonly = readonly || option == "ro"
			}
		}
	}
	if !readonly {
		t.Fatal("project Terraform was not supplied through an explicit read-only host.expose mount")
	}
}

// Fetch uses a fresh Terraform data directory on every call. A prior successful
// init cannot conceal a later authentication refusal behind a cached module.
func (f *TerraformProject) Fetch(t *testing.T, ctx context.Context, production *ProductionSandbox, succeeds bool) {
	t.Helper()
	failure := ""
	if !succeeds {
		failure = "Permission denied (publickey"
	}
	f.fetch(t, ctx, production, failure)
}

func (f *TerraformProject) fetch(t *testing.T, ctx context.Context, production *ProductionSandbox, failure string) {
	t.Helper()
	// Fixture/tool/mktemp/copy failures must never satisfy an authentication
	// negative control. Prove all those prerequisites in a separate successful call.
	prepare := "set -eu\n" + terraformEnvironment() +
		"root=$(mktemp -d \"$PWD/.ssh-module-fetch.XXXXXXXX\")\n" +
		"cp " + ShellQuote(terraformGuestDir+"/main.tf") + " \"$root/main.tf\"\n" +
		"test -s \"$root/main.tf\" && test ! -e \"$root/.terraform\"\n" +
		"printf '%s' \"$root\"\n"
	root := production.Run(t, ctx, prepare)
	if !strings.HasPrefix(root, production.WorkDir+"/.ssh-module-fetch.") || strings.ContainsAny(root, "\r\n") {
		t.Fatal("invalid fresh Terraform directory")
	}
	script := "set -eu\nexport CHECKPOINT_DISABLE=1 TF_IN_AUTOMATION=1\n" +
		"export TF_CLI_CONFIG_FILE=" + ShellQuote(terraformGuestDir+"/terraform.rc") + "\n" +
		"export GIT_SSH_COMMAND=" + ShellQuote(f.sshCommand) + "\n" +
		sshTraceScript() +
		"export TF_DATA_DIR=" + ShellQuote(root+"/.terraform") + "\n" +
		ShellQuote(terraformGuestBinary) + " -chdir=" + ShellQuote(root) + " init -backend=false -input=false -no-color\n"
	before := f.server.Observations()
	stdout, stderr, code, err := vm.NewShell(production.Sandbox).Run(ctx, script, production.WorkDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	after := f.server.Observations()
	if failure == "" && code != 0 {
		t.Fatalf("VM Terraform private module fetch failed (%s; repository before=%+v after=%+v): %s%s\nnode log:\n%s", production, before, after, stdout, stderr, production.logs.text())
	}
	if failure != "" {
		if code == 0 || !strings.Contains(stdout+stderr, failure) {
			t.Fatalf("VM Terraform failed for a different reason than %q (%s; repository before=%+v after=%+v): %s%s\nnode log:\n%s", failure, production, before, after, stdout, stderr, production.logs.text())
		}
		if after.Connections <= before.Connections || after.Authenticated != before.Authenticated || after.Uploads != before.Uploads {
			t.Fatal("VM negative control did not fail at SSH trust/authentication")
		}
	} else if after.Authenticated <= before.Authenticated || after.Uploads <= before.Uploads {
		t.Fatal("VM fetch did not authenticate to the real private Git server")
	}
}

// CheckInheritedTrust proves the hostile image KnownHostsCommand can supply the
// fixture key before provisioning, then requires the production defaults to
// reject that same unlisted host and accept it only after managed trust returns.
func (f *TerraformProject) CheckInheritedTrust(t *testing.T, ctx context.Context, production *ProductionSandbox) {
	t.Helper()
	home, err := vm.NewShell(production.Sandbox).Home(ctx)
	if err != nil {
		t.Fatal(err)
	}
	config := home + "/.ssh/config"
	backup := config + ".before-trust-proof"
	imageKeys := home + "/image-known-hosts"
	production.Run(t, ctx, "cp "+ShellQuote(config)+" "+ShellQuote(backup)+" && cp "+ShellQuote(vm.SSHConfigDir+"/known_hosts")+" "+ShellQuote(imageKeys))
	hostile := "Host *\n  UserKnownHostsFile /dev/null\n  GlobalKnownHostsFile /dev/null\n  KnownHostsCommand /bin/cat " + strconv.Quote(imageKeys) + "\n  VerifyHostKeyDNS yes\n  NoHostAuthenticationForLocalhost yes\n  StrictHostKeyChecking yes\n  BatchMode yes\n  IdentityFile " + vm.SSHConfigDir + "/" + f.authenticationID + ".pub\n  IdentitiesOnly yes\n"
	production.Run(t, ctx, "printf %s "+ShellQuote(hostile)+" > "+ShellQuote(config))
	f.fetch(t, ctx, production, "")
	settings := production.Hub.Snapshot(t).Settings
	withoutTrust := settings
	withoutTrust.AdditionalKnownHosts = ""
	production.Hub.Settings(t, withoutTrust)
	production.RestartVM(t, ctx)
	effective := production.Run(t, ctx, f.sshCommand+" -G -p "+f.port+" github.com")
	configLines := strings.Split(effective, "\n")
	// OpenSSH V_9_9_P2 readconf.c dumps VerifyHostKeyDNS through
	// multistate_yesnoask (false), not the ordinary yes/no boolean formatter.
	for _, option := range []string{"verifyhostkeydns false", "nohostauthenticationforlocalhost no"} {
		if !slices.Contains(configLines, option) {
			t.Fatalf("managed SSH did not disable image trust: %s\nssh -G github.com (port %s):\n%s", option, f.port, effective)
		}
	}
	// CLEAR_ON_NONE clears KnownHostsCommand; dump_cfg_string omits NULL.
	for _, line := range configLines {
		if strings.HasPrefix(line, "knownhostscommand ") {
			t.Fatalf("disabled KnownHostsCommand must be absent, got %q\nssh -G github.com (port %s):\n%s", line, f.port, effective)
		}
	}
	f.fetch(t, ctx, production, "Host key verification failed")
	production.Hub.Settings(t, settings)
	production.RestartVM(t, ctx)
	f.fetch(t, ctx, production, "")
	production.Run(t, ctx, "mv "+ShellQuote(backup)+" "+ShellQuote(config))
}
