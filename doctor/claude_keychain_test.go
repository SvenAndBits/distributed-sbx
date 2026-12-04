package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
	"github.com/SvenAndBits/distributed-sbx/v2/doctor/ask"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func claudeMachine(t *testing.T, desktop bool) (Machine, Installation, *Service) {
	t.Helper()
	home := t.TempDir()
	m := Machine{Terminal: &desktop, Host: setup.Host{Root: t.TempDir(), Home: home, GOOS: "darwin", Run: func(context.Context, string, ...string) (string, error) {
		return `{"context":"offline","profile":"Claude Code-credentials-fixture","outcome":"denied","readAccess":false}`, nil
	}}, Operator: "fixture", Desktop: &desktop}
	plist, err := m.brewPlist(setup.Node)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(plist), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "custom.env")
	if err := setup.MergeEnv(path, map[string]string{"CLAUDE_CONFIG_DIR": "/daemon/custom", diag.SocketEnv: filepath.Join(home, "d.sock")}); err != nil {
		t.Fatal(err)
	}
	text := fmt.Sprintf(`<plist><dict><key>ProgramArguments</key><array><string>/fixture/node</string><string>serve</string><string>--env-file</string><string>%s</string></array></dict></plist>`, path)
	if err := os.WriteFile(plist, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	service, err := m.claudeService()
	if err != nil {
		t.Fatal(err)
	}
	return m, Installation{Component: Node, Present: true, Path: "/fixture/node"}, service
}

func TestClaudeKeychainDaemonFindingAndConsent(t *testing.T) {
	for _, desktop := range []bool{false, true} {
		t.Run(fmt.Sprint(desktop), func(t *testing.T) {
			m, installation, service := claudeMachine(t, desktop)
			_, err := m.claudeCommand(installation, service, "authorize")
			if err != nil {
				t.Fatal(err)
			}
			result := m.claudeFinding(t.Context(), installation, service, &diag.ClaudeAccess{Context: "daemon", Profile: "Claude Code-credentials-fixture", Outcome: "denied"})
			m.attach(t.Context(), Report{Installations: []Installation{installation}, Results: []Result{result}})
			if result.Repair == nil || !strings.Contains(result.Repair.Command, "/daemon/custom") {
				t.Fatalf("missing exact manual command: %+v", result)
			}
			plan := PlanFix(Report{Results: []Result{result}}, nil)
			if !desktop {
				if len(plan.Left) != 1 || len(plan.Steps) != 0 || !strings.Contains(result.Observed, "logged-in desktop") {
					t.Fatalf("headless repair: %+v", plan)
				}
				return
			}
			if len(plan.Steps) != 1 || result.Repair.Ask == nil {
				t.Fatalf("no independent consent: %+v", plan)
			}
			called := false
			m.Interact = func(context.Context, io.Reader, io.Writer, string, ...string) (string, error) {
				called = true
				return "", nil
			}
			if got := apply(t.Context(), m, plan.Steps[0], false); got.Did != Skipped {
				t.Fatalf("unattended: %+v", got)
			}
			result.Repair.Answer = "decline"
			if got := apply(t.Context(), m, plan.Steps[0], true); got.Did == Applied {
				t.Fatal("decline applied")
			}
			if called {
				t.Fatal("authorization ran without consent")
			}
		})
	}
}

func TestClaudeKeychainUnknownMissingAndBrokenAccessDiffer(t *testing.T) {
	m, installation, service := claudeMachine(t, false)
	_, err := m.claudeCommand(installation, service, "check")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		outcome  string
		readable bool
		want     string
		repair   bool
	}{
		{"unknown", false, "unknown", false},
		{"not-logged-in", true, "not logged in", false},
		{"missing", false, "initialization", true},
		{"locked", false, "locked", true},
		{"malformed", true, "malformed", false},
		{"readable", true, "can read", false},
	} {
		r := m.claudeFinding(t.Context(), installation, service, &diag.ClaudeAccess{Context: "daemon", Profile: "Claude Code-credentials-fixture", Outcome: tc.outcome, ReadAccess: tc.readable})
		if !strings.Contains(r.Observed, tc.want) {
			t.Fatalf("%s: %+v", tc.outcome, r)
		}
		if got := r.Repair != nil && r.Repair.Remedy == AuthorizeClaudeKeychain; got != tc.repair {
			t.Fatalf("%s repair: %+v", tc.outcome, r)
		}
	}
}

func TestClaudeKeychainLaunchDaemonUnsupported(t *testing.T) {
	m, _, _ := claudeMachine(t, true)
	path := m.path("Library", "LaunchDaemons", "homebrew.mxcl.distributed-node.plist")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.claudeService(); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("system context: %v", err)
	}
}

func TestClaudeKeychainProfileMismatchDoesNotAuthorizeAnotherLogin(t *testing.T) {
	m, installation, service := claudeMachine(t, true)
	result := m.claudeFinding(t.Context(), installation, service, &diag.ClaudeAccess{Context: "daemon", Profile: "different-running-profile", Outcome: "denied"})
	if result.Status != Warn || result.Repair != nil || !strings.Contains(result.Observed, "profile could not be established") {
		t.Fatalf("profile mismatch: %+v", result)
	}
}

func TestClaudeKeychainOfflineEnvironmentIsTheDaemonConfiguration(t *testing.T) {
	m, installation, service := claudeMachine(t, false)
	t.Setenv("CLAUDE_CONFIG_DIR", "/invoking-shell")
	service.Env["HOME"], service.Env["USER"] = "/daemon-home", "daemon-account"
	args, err := m.claudeCommand(installation, service, "check")
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(args, " ")
	for _, value := range []string{"HOME=/daemon-home", "USER=daemon-account", "CLAUDE_CONFIG_DIR=/daemon/custom"} {
		if !strings.Contains(line, value) {
			t.Fatalf("missing daemon setting %s: %s", value, line)
		}
	}
	if strings.Contains(line, "/invoking-shell") {
		t.Fatal("invoking-shell profile substituted")
	}
}

func TestClaudeKeychainRefusalAndUnattendedRepairStayLeft(t *testing.T) {
	for _, mode := range []string{"unapproved", "unattended", "declined", "cancelled", "failed"} {
		t.Run(mode, func(t *testing.T) {
			m, _, _ := claudeMachine(t, true)
			m.Look = func(string) (string, error) { return "", os.ErrNotExist }
			// No installation on disk is modified by this repair-engine test.
			m.Host.Run = func(context.Context, string, ...string) (string, error) { return "", os.ErrNotExist }
			called := false
			repair := &Repair{Remedy: AuthorizeClaudeKeychain, Command: "distributed-node claude-keychain authorize", Ask: &ask.Question{Kind: ask.Choice}, Apply: func(context.Context, Machine) error { called = true; return errors.New("authorization denied") }}
			plan := PlanFix(Report{Results: []Result{{Component: Node, Check: ClaudeKeychainCheck, Status: Warn, Repair: repair}}}, nil)
			options := Options{Confirm: func(FixPlan) bool { return mode != "unapproved" }}
			if mode != "unattended" {
				options.Answer = func(ask.Question) (string, error) {
					if mode == "cancelled" {
						return "", ask.ErrStopped
					}
					if mode == "failed" {
						return "authorize", nil
					}
					return "decline", nil
				}
			}
			fixed, err := Fix(t.Context(), m, plan, options)
			if err != nil {
				t.Fatal(err)
			}
			if len(fixed.Plan.Left) != 1 || fixed.Plan.Left[0].Check != ClaudeKeychainCheck {
				t.Fatalf("refusal disappeared: %+v", fixed)
			}
			if called != (mode == "failed") {
				t.Fatalf("authorization call in %s: %t", mode, called)
			}
		})
	}
}
