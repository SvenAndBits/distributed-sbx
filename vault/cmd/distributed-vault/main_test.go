//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/creack/pty"
)

// Run the real CLI entry point in a subprocess, preserving os.Exit and signal
// behavior without compiling another binary during every individual test.
func TestCLIProcess(t *testing.T) {
	if os.Getenv("VAULT_CLI_PROCESS") != "1" {
		return
	}
	for index, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{"distributed-vault"}, os.Args[index+1:]...)
			main()
		}
	}
	t.Fatal("CLI subprocess requires an argument separator")
}

func TestCLIForwardsOriginalSignalAndCleansFiles(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprint(w, `{"profiles":[{"id":"pinned","name":"deploy","kind":"agent","gcp":{"serviceAccount":"deploy-agent@approved-project.iam.gserviceaccount.com"}}]}`); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	t.Setenv("DISTRIBUTED_ENDPOINT", server.URL)
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "private-vault-bearer")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	// A trapped signal arriving before Bash's blocking read can stay pending
	// until input arrives. wait handles the trap even before it starts waiting;
	// a child holds stdin open without blocking the shell's trap handling.
	command := exec.CommandContext(ctx, executable, "-test.run=^TestCLIProcess$", "--", "exec", "deploy", "--", "bash", "-c",
		`trap 'exit 43' INT; trap 'exit 42' TERM; exec 3<&0; bash -c 'read -r value' <&3 & printf '%s\n' "$GOOGLE_APPLICATION_CREDENTIALS"; wait`)
	command.Env = append(os.Environ(), "VAULT_CLI_PROCESS=1")
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	path, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := command.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 43 || stderr.Len() != 0 {
		t.Fatalf("original INT was not preserved: err=%v stderr=%s", err, &stderr)
	}
	if _, err := os.Stat(filepath.Dir(strings.TrimSuffix(path, "\n"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("signal leaked invocation files: %v", err)
	}
}

func cliProcess(t *testing.T, dir string, args ...string) (string, string, int) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), executable, append([]string{"-test.run=^TestCLIProcess$", "--"}, args...)...)
	command.Dir = dir
	command.Env = append(os.Environ(), "VAULT_CLI_PROCESS=1")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return stdout.String(), stderr.String(), exit.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return stdout.String(), stderr.String(), 0
}

func TestListReportsApprovedMetadataWithoutCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/vault/profiles" || r.Header.Get("Authorization") != "Bearer private-vault-bearer" {
			t.Error("list attempted issuance or used the wrong bearer")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if err := json.NewEncoder(w).Encode(struct {
			Profiles []vault.Grant `json:"profiles"`
		}{[]vault.Grant{{
			ID: "approved-grant", Kind: vault.AgentGrant, Name: "deploy",
			GCP: vault.GCPIdentity{ServiceAccount: "deploy-agent@approved-project.iam.gserviceaccount.com", DefaultProject: "approved-project"},
		}}}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	t.Setenv("DISTRIBUTED_ENDPOINT", server.URL)
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "private-vault-bearer")
	t.Setenv("DISTRIBUTED_TOKEN", "private-session-reporting-token")
	stdout, stderr, code := cliProcess(t, "", "list", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("list code=%d stderr=%s", code, stderr)
	}
	var listed struct {
		Profiles []listedProfile `json:"profiles"`
	}
	if err := json.Unmarshal([]byte(stdout), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Profiles) != 1 || listed.Profiles[0].Name != "deploy" || listed.Profiles[0].ServiceAccount != "deploy-agent@approved-project.iam.gserviceaccount.com" || listed.Profiles[0].DefaultProject != "approved-project" {
		t.Fatalf("wrong approved metadata: %s", stdout)
	}
	if strings.Contains(stdout+stderr, "private") {
		t.Fatal("list exposed a credential")
	}
	stdout, stderr, code = cliProcess(t, "", "list")
	if code != 0 || stderr != "" || !strings.Contains(stdout, listed.Profiles[0].ServiceAccount) || !strings.Contains(stdout, "approved-project") {
		t.Fatalf("human list code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
}

func TestExecCLISeparatorAndExitStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/vault/profiles" {
			t.Error("ordinary child unexpectedly requested credentials")
		}
		if _, err := fmt.Fprint(w, `{"profiles":[{"id":"pinned","name":"deploy","kind":"agent","gcp":{"serviceAccount":"deploy-agent@approved-project.iam.gserviceaccount.com"}}]}`); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	t.Setenv("DISTRIBUTED_ENDPOINT", server.URL)
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "private-vault-bearer")
	stdout, stderr, code := cliProcess(t, "", "exec", "deploy", "--", "bash", "-c", `printf '%s\n' "$1"; printf 'child stderr\n' >&2; exit 37`, "--", "--child-flag")
	if code != 37 || stdout != "--child-flag\n" || stderr != "child stderr\n" {
		t.Fatalf("child argv/streams/status changed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	_, stderr, code = cliProcess(t, "", "exec", "deploy", "bash")
	if code != 1 || !strings.Contains(stderr, "exec <profile> -- <command>") {
		t.Fatalf("missing separator accepted: code=%d stderr=%s", code, stderr)
	}
}

func TestEmptyListOutput(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/vault/profiles" {
			t.Error("empty list attempted token issuance")
		}
		if _, err := fmt.Fprint(w, `{"profiles":[]}`); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	t.Setenv("DISTRIBUTED_ENDPOINT", server.URL)
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "private-vault-bearer")
	stdout, stderr, code := cliProcess(t, "", "list", "--json")
	if code != 0 || stderr != "" || stdout != "{\"profiles\":[]}\n" {
		t.Fatalf("empty JSON list: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	stdout, stderr, code = cliProcess(t, "", "list")
	if code != 0 || stderr != "" || strings.TrimSpace(stdout) == "" || strings.Count(stdout, "\n") != 1 || !strings.Contains(stdout, "SERVICE ACCOUNT") {
		t.Fatalf("empty human list should contain only the header: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestTerraformCommandWritesHubRenderedFilesFromTheGitRoot(t *testing.T) {
	root := t.TempDir()
	git := exec.CommandContext(t.Context(), "git", "-C", root, "init", "--quiet")
	if output, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	nested := filepath.Join(root, "nested", "working directory")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	absolute := filepath.Join(t.TempDir(), "absolute-output.tf")
	rendered := []vault.TerraformFile{
		{Path: absolute, Content: "absolute resources\n"},
		{Path: "generated/relative-output.tf", Content: "relative resources\n"},
	}
	// The CLI subprocess orders the handler before the next step, but the race
	// detector cannot see ordering through another process.
	var refusal atomic.Pointer[string]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/vault/terraform" {
			t.Errorf("generation requested %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer private-vault-bearer" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if refused := refusal.Load(); refused != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			if err := json.NewEncoder(w).Encode(struct {
				Error string `json:"error"`
			}{*refused}); err != nil {
				t.Error(err)
			}
			return
		}
		if err := json.NewEncoder(w).Encode(vault.TerraformResult{Files: rendered}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	t.Setenv("DISTRIBUTED_ENDPOINT", server.URL)
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "private-vault-bearer")
	// The topic's Vault bearer is the only credential: no session token exists.
	t.Setenv("DISTRIBUTED_TOKEN", "")
	if err := os.Unsetenv("DISTRIBUTED_TOKEN"); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := cliProcess(t, nested, "generate-terraform")
	if code != 0 || stderr != "" {
		t.Fatalf("generation code=%d stderr=%s", code, stderr)
	}
	relative := filepath.Join(root, "generated", "relative-output.tf")
	if stdout != absolute+"\n"+relative+"\n" {
		t.Fatalf("printed paths = %q", stdout)
	}
	for path, want := range map[string]string{absolute: "absolute resources\n", relative: "relative resources\n"} {
		if got := readFile(t, path); got != want {
			t.Fatalf("%s = %q, want %q", path, got, want)
		}
	}
	problem := "Connect a Google account in the hub before generating Terraform"
	refusal.Store(&problem)
	_, stderr, code = cliProcess(t, nested, "generate-terraform")
	if code != 1 || stderr != "distributed-vault: generate Terraform: "+problem+"\n" {
		t.Fatalf("hubd refusal: code=%d stderr=%q", code, stderr)
	}
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "unknown-vault-bearer")
	_, stderr, code = cliProcess(t, nested, "generate-terraform")
	if code != 1 || !strings.Contains(stderr, "topic vault bearer was rejected") {
		t.Fatalf("unknown vault bearer: code=%d stderr=%s", code, stderr)
	}
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "")
	_, stderr, code = cliProcess(t, nested, "generate-terraform")
	if code != 1 || !strings.Contains(stderr, "DISTRIBUTED_VAULT_TOKEN must contain the topic-scoped vault bearer") {
		t.Fatalf("empty vault bearer: code=%d stderr=%s", code, stderr)
	}
}

func TestTerraformCommandRequiresRealRepository(t *testing.T) {
	_, stderr, code := cliProcess(t, t.TempDir(), "generate-terraform")
	if code != 1 || !strings.Contains(stderr, "Git working tree") {
		t.Fatalf("generation guessed a root outside git: code=%d stderr=%s", code, stderr)
	}
}

func TestWriteTerraformFilesReplacesOnlyGivenPaths(t *testing.T) {
	root := t.TempDir()
	external := filepath.Join(t.TempDir(), "external.tf")
	existing := filepath.Join(root, "infra", "iam.tf")
	untouched := filepath.Join(root, "old.tf")
	for _, path := range []string{existing, untouched} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("preexisting operator file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := writeTerraformFiles(root, []vault.TerraformFile{
		{Path: external, Content: "external\n"},
		{Path: filepath.Join("infra", "iam.tf"), Content: "relative\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(paths, []string{external, existing}) {
		t.Fatalf("written paths = %v", paths)
	}
	for path, want := range map[string]string{external: "external\n", existing: "relative\n", untouched: "preexisting operator file\n"} {
		if got := readFile(t, path); got != want {
			t.Fatalf("%s = %q, want %q", path, got, want)
		}
	}
	info, err := os.Stat(existing)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("replaced file mode = %v, want 0644", info.Mode().Perm())
	}
}

func TestWriteTerraformFilesRefusesOutputsResolvingToOneFile(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first.tf")
	paths, err := writeTerraformFiles(root, []vault.TerraformFile{
		{Path: "first.tf", Content: "first\n"},
		{Path: filepath.Join(root, "shared.tf"), Content: "absolute\n"},
		{Path: "shared.tf", Content: "relative\n"},
	})
	if err == nil || len(paths) != 0 || !strings.Contains(err.Error(), filepath.Join(root, "shared.tf")) {
		t.Fatalf("colliding outputs accepted: paths=%v error=%v", paths, err)
	}
	if _, err := os.Stat(first); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("collision was detected after writing: %v", err)
	}
}

func TestWriteTerraformFilesReportsPartialWritesAndCleansTemporaryFiles(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "b.tf")
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(blocked, "keep")
	if err := os.WriteFile(marker, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := writeTerraformFiles(root, []vault.TerraformFile{
		{Path: "a.tf", Content: "a\n"}, {Path: "b.tf", Content: "b\n"}, {Path: "c.tf", Content: "c\n"},
	})
	if err == nil || !strings.Contains(err.Error(), blocked) {
		t.Fatalf("expected failure naming destination: %v", err)
	}
	if !reflect.DeepEqual(paths, []string{filepath.Join(root, "a.tf")}) {
		t.Fatalf("wrong completed paths: %v", paths)
	}
	if readFile(t, paths[0]) != "a\n" || readFile(t, marker) != "unchanged" {
		t.Fatal("partial failure corrupted a completed output or failed destination")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !reflect.DeepEqual(names, []string{"a.tf", "b.tf"}) {
		t.Fatalf("temporary file leaked or later output written: %v", names)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestExecKeepsInteractiveTerminalUsable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprint(w, `{"profiles":[{"id":"pinned","name":"deploy","kind":"agent","gcp":{"serviceAccount":"deploy-agent@approved-project.iam.gserviceaccount.com"}}]}`); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	t.Setenv("DISTRIBUTED_ENDPOINT", server.URL)
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "private-vault-bearer")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, executable, "-test.run=^TestCLIProcess$", "--", "exec", "deploy", "--", "bash", "-c",
		`read -r value; printf 'received:%s\n' "$value"`)
	command.Env = append(os.Environ(), "VAULT_CLI_PROCESS=1")
	terminal, err := pty.Start(command)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := terminal.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := fmt.Fprintln(terminal, "interactive input"); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(terminal)
	var lines []string
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		lines = append(lines, line)
		if line == "received:interactive input" {
			break
		}
	}
	if err := command.Wait(); err != nil {
		t.Fatalf("interactive command or foreground restoration failed: %v; output=%q", err, lines)
	}
	if len(lines) == 0 || lines[len(lines)-1] != "received:interactive input" {
		t.Fatalf("interactive stdin unavailable: output=%q error=%v", lines, scanner.Err())
	}
}
