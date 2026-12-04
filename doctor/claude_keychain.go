package doctor

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
	"github.com/SvenAndBits/distributed-sbx/v2/doctor/ask"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

const ClaudeKeychainCheck = "node.claude-keychain.read"

// Homebrew LaunchAgents run as the operator, not systemd's distributed user.
// Only their known configuration is read; no launchd impersonation is attempted.
func (m Machine) claudeService() (*Service, error) {
	system := m.path("Library", "LaunchDaemons", "homebrew.mxcl.distributed-node.plist")
	if exists(system) {
		return nil, errors.New("system LaunchDaemon placement is unsupported for user-login Keychain access")
	}
	plist, err := m.brewPlist(setup.Node)
	if err != nil {
		return nil, err
	}
	if !exists(plist) {
		return nil, errors.New("node LaunchAgent context is unknown")
	}
	loaded, err := plistEnvironment(plist)
	if err != nil {
		return nil, err
	}
	path, err := m.Host.EnvPath(setup.Node, setup.User)
	if err != nil {
		return nil, fmt.Errorf("find node environment: %w", err)
	}
	raw, err := os.ReadFile(plist)
	if err != nil {
		return nil, fmt.Errorf("read node LaunchAgent: %w", err)
	}
	var document plistNode
	if err := xml.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("parse node LaunchAgent: %w", err)
	}
	arguments, found := dictValue(document.Nodes[0], "ProgramArguments")
	if !found || arguments.XMLName.Local != "array" {
		return nil, errors.New("node LaunchAgent arguments are unknown")
	}
	// Honor the installed daemon's explicit file, not the doctor's shell or a
	// default file when the LaunchAgent actually names a different one.
	var credentialsFlag string
	for i, argument := range arguments.Nodes {
		if argument.XMLName.Local != "string" {
			return nil, errors.New("node LaunchAgent arguments are invalid")
		}
		if argument.Text == "--env-file" {
			if i+1 >= len(arguments.Nodes) {
				return nil, errors.New("node LaunchAgent environment file is missing")
			}
			path = arguments.Nodes[i+1].Text
		}
		if value, ok := strings.CutPrefix(argument.Text, "--env-file="); ok {
			path = value
		}
		if argument.Text == "--credentials" {
			if i+1 >= len(arguments.Nodes) {
				return nil, errors.New("node LaunchAgent credentials path is missing")
			}
			credentialsFlag = arguments.Nodes[i+1].Text
		}
		if value, ok := strings.CutPrefix(argument.Text, "--credentials="); ok {
			credentialsFlag = value
		}
	}
	settings, err := setup.ReadEnv(path)
	if err != nil {
		return nil, fmt.Errorf("read node environment: %w", err)
	}
	// setup.LoadServeEnv keeps the process environment over the file.
	for key, value := range settings {
		if _, present := loaded[key]; !present {
			loaded[key] = value
		}
	}
	if credentialsFlag != "" {
		loaded["DISTRIBUTED_CREDENTIALS"] = credentialsFlag
	}
	// Match the daemon's HOME override when deriving its default socket.
	if loaded["DISTRIBUTED_CREDENTIALS"] == "" && loaded["HOME"] != "" {
		loaded["DISTRIBUTED_CREDENTIALS"] = filepath.Join(loaded["HOME"], ".distributed", "credentials.json")
	}
	return &Service{Active: setup.User, Env: loaded, EnvPath: path}, nil
}

func macClaudeRuntimeChecks(ctx context.Context, m Machine, installation Installation) (*Runtime, []Result) {
	const rule = "the running node can read Claude's native Keychain item through /usr/bin/security"
	service, err := m.claudeService()
	if err != nil {
		return nil, []Result{warn(Node, ClaudeKeychainCheck, err.Error(), rule, nil)}
	}
	path := m.diagnosticSocket(service)
	report, err := readDiagnostics(ctx, path)
	if err != nil {
		evidence := []string{}
		args, commandErr := m.claudeCommand(installation, service, "check")
		var manual string
		if commandErr == nil {
			manual = commandLine("/usr/bin/env", args...)
			// Negative access verdicts deliberately exit nonzero and still emit
			// one structured result. Never substitute raw command diagnostics.
			said, _ := m.run(ctx, "/usr/bin/env", args...)
			var offline diag.ClaudeAccess
			if json.Unmarshal([]byte(said), &offline) == nil && offline.Context == "offline" {
				evidence = append(evidence, "offline node read: "+offline.Outcome, "offline profile: "+offline.Profile)
			}
		}
		return &Runtime{}, []Result{warn(Node, ClaudeKeychainCheck,
			"Daemon Claude Keychain access is unknown: the diagnostic socket did not answer.", rule,
			&Repair{What: "check the node LaunchAgent and run an offline read", Command: manual}, evidence...)}
	}
	running := &Runtime{Running: true, Version: report.Version, Connected: report.Connection.Connected}
	return running, []Result{m.claudeFinding(ctx, installation, service, report.ClaudeKeychain)}
}

func (m Machine) claudeFinding(ctx context.Context, installation Installation, service *Service, access *diag.ClaudeAccess) Result {
	const rule = "the running node can read Claude's native Keychain item through /usr/bin/security"
	if access == nil || access.Context != "daemon" || access.Outcome == "unknown" {
		return warn(Node, ClaudeKeychainCheck, "Daemon Claude Keychain access is unknown.", rule, nil)
	}
	if access.Outcome == "readable" && access.ReadAccess {
		return pass(Node, ClaudeKeychainCheck, "The daemon can read Claude Keychain. Write access and token validity are not tested.", rule, "profile: "+access.Profile)
	}
	if access.Outcome == "not-logged-in" && access.ReadAccess {
		return warn(Node, ClaudeKeychainCheck, "Claude is not logged in; native storage is readable.", rule,
			&Repair{What: "log in to Claude on this node or inside a sandboxed topic"}, "profile: "+access.Profile)
	}
	if access.Outcome != "missing" && access.Outcome != "denied" && access.Outcome != "locked" {
		return warn(Node, ClaudeKeychainCheck, "The daemon's Claude Keychain read failed: "+access.Outcome+".", rule,
			&Repair{What: "check the node's native Claude storage and build; authorization does not repair malformed data or unsupported builds"}, "profile: "+access.Profile)
	}
	args, err := m.claudeCommand(installation, service, "authorize")
	offline, profileErr := m.claudeOffline(ctx, installation, service)
	if err != nil || profileErr != nil || offline.Profile != access.Profile {
		return warn(Node, ClaudeKeychainCheck, "Claude Keychain access failed; the daemon's authorization profile could not be established.", rule, nil,
			"daemon outcome: "+access.Outcome, "profile: "+access.Profile)
	}
	repair := &Repair{What: "authorize the installed node to read Claude Keychain", Command: commandLine("/usr/bin/env", args...), Remedy: AuthorizeClaudeKeychain}
	observed := "The daemon's Claude Keychain read failed: " + access.Outcome + "."
	if access.Outcome == "missing" {
		observed = "Claude is not logged in; native Keychain storage needs explicit initialization."
	}
	if !m.claudeDesktop(ctx) {
		observed += " Authorization needs a logged-in desktop session."
	}
	return warn(Node, ClaudeKeychainCheck, observed, rule, repair, "profile: "+access.Profile)
}

func (m Machine) claudeDesktop(ctx context.Context) bool {
	if m.Desktop != nil {
		return *m.Desktop
	}
	return diag.DesktopSession(ctx)
}

// A clean, explicitly selected environment excludes the doctor's shell profile.
// Its account must be the operator's LaunchAgent account; system placement is
// rejected above instead of invoking a helper under another security session.
func (m Machine) claudeCommand(installation Installation, service *Service, action string) ([]string, error) {
	home, err := m.home()
	if err != nil {
		return nil, err
	}
	account, err := m.operator()
	if err != nil {
		return nil, err
	}
	if configured := service.Env["HOME"]; configured != "" {
		home = configured
	}
	env := map[string]string{"HOME": home, "USER": account, "PATH": "/usr/bin:/bin:/usr/sbin:/sbin"}
	for _, key := range []string{"USER", "CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR", "CLAUDE_CODE_CUSTOM_OAUTH_URL"} {
		if value, ok := service.Env[key]; ok {
			env[key] = value
		}
	}
	var values []string
	for key, value := range env {
		values = append(values, key+"="+value)
	}
	sort.Strings(values)
	args := append([]string{"-i"}, values...)
	args = append(args, installation.Path, "claude-keychain", action, "--json")
	return args, nil
}

// Only the installed node resolves native profiles. Linking its native package
// here would pull Security.framework into the otherwise pure-Go doctor.
func (m Machine) claudeOffline(ctx context.Context, installation Installation, service *Service) (diag.ClaudeAccess, error) {
	args, err := m.claudeCommand(installation, service, "check")
	if err != nil {
		return diag.ClaudeAccess{}, err
	}
	// A nonzero exit is the ordinary denied/missing/locked result. Only its
	// structured profile is used here, never its verdict as daemon proof.
	said, _ := m.run(ctx, "/usr/bin/env", args...)
	var access diag.ClaudeAccess
	if json.Unmarshal([]byte(said), &access) != nil || access.Context != "offline" || access.Profile == "" {
		return diag.ClaudeAccess{}, errors.New("installed node's offline profile is unknown")
	}
	return access, nil
}

func commandLine(name string, args ...string) string {
	words := []string{name}
	for _, arg := range args {
		words = append(words, "'"+strings.ReplaceAll(arg, "'", "'\\''")+"'")
	}
	return strings.Join(words, " ")
}

func (m Machine) attachClaudeRepair(ctx context.Context, r *Repair, installation Installation) {
	// Consent is separate from fix/update approval and never synthesized by --yes.
	if !m.claudeDesktop(ctx) || !m.terminal() {
		return
	}
	service, err := m.claudeService()
	if err != nil {
		return
	}
	args, err := m.claudeCommand(installation, service, "authorize")
	if err != nil {
		return
	}
	r.Step = "authorize the installed node's Claude Keychain reads"
	r.Fix, r.Done = "requests macOS authorization", "Node authorization completed; checking daemon access"
	r.Ask = &ask.Question{Kind: ask.Choice, Title: "Allow the installed node to request macOS Keychain access? This may initialize absent Claude storage, but does not log in or test writes.", Options: []ask.Option{{ID: "decline", Name: "Leave unchanged"}, {ID: "authorize", Name: "Request authorization"}}}
	r.Apply = func(ctx context.Context, m Machine) error {
		if r.Answer != "authorize" {
			return errors.New("authorization declined; run " + r.Command)
		}
		if !m.claudeDesktop(ctx) || !m.terminal() {
			return errors.New("authorization needs a logged-in desktop session; run " + r.Command)
		}
		// Recheck the selected profile before any foreground prompt, including
		// after the environment file or running daemon changed since planning.
		offline, err := m.claudeOffline(ctx, installation, service)
		if err != nil {
			return err
		}
		before, err := readDiagnostics(ctx, m.diagnosticSocket(service))
		if err != nil || before.ClaudeKeychain == nil || before.ClaudeKeychain.Profile != offline.Profile {
			return errors.New("daemon authorization profile is unknown; no authorization requested")
		}
		// Native initialization waits for definitive completion: no command timeout
		// is interpreted as rollback or permission to retry a submitted write.
		if err := m.authorizeClaude(ctx, args); err != nil {
			return fmt.Errorf("node authorization failed; run %s: %w", r.Command, err)
		}
		report, err := readDiagnostics(ctx, m.diagnosticSocket(service))
		if err != nil {
			return errors.New("offline node authorization completed; daemon access remains unknown")
		}
		finding := m.claudeFinding(ctx, installation, service, report.ClaudeKeychain)
		initialized := report.ClaudeKeychain != nil && report.ClaudeKeychain.ReadAccess && report.ClaudeKeychain.Outcome == "not-logged-in"
		if finding.Status != Pass && !initialized {
			return errors.New(finding.Observed)
		}
		return nil
	}
}

func (m Machine) authorizeClaude(ctx context.Context, args []string) error {
	if m.Interact != nil {
		_, err := m.Interact(ctx, os.Stdin, os.Stderr, "/usr/bin/env", args...)
		if err != nil {
			return fmt.Errorf("authorize installed node: %w", err)
		}
		return nil
	}
	// A submitted native initialization cannot be cancelled or rolled back by
	// doctor. Wait for the installed node's definitive result (IDL 0041).
	command := exec.CommandContext(context.WithoutCancel(ctx), "/usr/bin/env", args...)
	command.Stdin, command.Stderr = os.Stdin, os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("authorize installed node: %w", err)
	}
	return nil
}
