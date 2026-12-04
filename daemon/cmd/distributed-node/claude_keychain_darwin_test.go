//go:build darwin && cgo

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
)

func TestNativeClaudeKeychainCommandProfilesAndSafeOutput(t *testing.T) {
	for _, custom := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "custom"}[custom], func(t *testing.T) {
			env := []string{"HOME=" + t.TempDir(), "USER=synthetic"}
			if custom {
				env = append(env, "CLAUDE_CONFIG_DIR=/synthetic/custom")
			}
			profile, err := claudecredentials.ResolveProfile("/unused", env, "synthetic")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "Library", "Keychains", "isolated.keychain-db")
			const payload = `{"claudeAiOauth":{"accessToken":"diagnostic-secret-never-print"},"unrelated":true}`
			if err := createClaudeDiagnosticFixture(path, profile, payload); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := deleteClaudeDiagnosticFixture(path); err != nil {
					t.Error(err)
				}
			})
			probe := func(want string) {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeClaudeKeychainCommandChild$")
				cmd.Env = append(append([]string{}, env...), "DISTRIBUTED_DIAGNOSTIC_STORE="+path, "DISTRIBUTED_DIAGNOSTIC_WANT="+want)
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("native command child: %v: %s", err, output)
				}
				if strings.Contains(string(output), "diagnostic-secret") {
					t.Fatal("credential in child output")
				}
			}
			probe("readable")
			// A locked-store tool read may prompt. Exercise a real, noninteractive
			// malformed-data failure instead of asserting the removed no-UI policy.
			if err := writeClaudeDiagnosticFixture(path, profile, `{"secret":`); err != nil {
				t.Fatal(err)
			}
			probe("malformed")
		})
	}
}

// The doctor package launches this real native process to verify the local
// diagnostic boundary without introducing cgo into the doctor executable.
func TestNativeClaudeKeychainDiagnosticProcess(t *testing.T) {
	path := os.Getenv("DISTRIBUTED_DIAGNOSTIC_SERVER_STORE")
	if path == "" {
		return
	}
	profile, err := claudeProfile()
	if err != nil {
		t.Fatal(err)
	}
	if err := createClaudeDiagnosticFixture(path, profile, `{"claudeAiOauth":{"accessToken":"diagnostic-server-secret"}}`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := deleteClaudeDiagnosticFixture(path); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			if scanner.Text() == "malform" {
				if err := writeClaudeDiagnosticFixture(path, profile, `{"secret":`); err != nil {
					t.Error(err)
					cancel()
					return
				}
				fmt.Println("native-diagnostic-malformed")
			}
		}
		if err := scanner.Err(); err != nil {
			t.Error(err)
		}
		cancel()
	}()
	var observation diag.ClaudeObservation
	k := claudecredentials.NewKeychain(path)
	server := diag.Server{Path: os.Getenv("DISTRIBUTED_DIAGNOSTIC_SERVER_SOCKET"), Listening: func() { fmt.Println("native-diagnostic-ready") }, Facts: func() diag.Report {
		access := observation.Observe(ctx, profile.Service, func() diag.ClaudeAccess { return claudeRead(k, profile) })
		return diag.Report{Version: "native-fixture", ClaudeKeychain: &access}
	}}
	if err := server.Serve(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestNativeClaudeKeychainCommandChild(t *testing.T) {
	path := os.Getenv("DISTRIBUTED_DIAGNOSTIC_STORE")
	if path == "" {
		return
	} // Only the parent supplies an owned temporary store.
	var stdout, stderr bytes.Buffer
	out := &output{stdout: &stdout}
	root := newRootWithOutput(out, &stderr, strings.NewReader(""))
	command, _, err := root.Find([]string{"claude-keychain"})
	if err != nil {
		t.Fatal(err)
	}
	root.RemoveCommand(command)
	root.AddCommand(newClaudeKeychainCommand(out, claudecredentials.NewKeychain(path)))
	root.SetArgs([]string{"claude-keychain", "check", "--json"})
	err = root.ExecuteContext(t.Context())
	var got diag.ClaudeAccess
	if decodeErr := json.Unmarshal(stdout.Bytes(), &got); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	profile, profileErr := claudeProfile()
	if profileErr != nil {
		t.Fatal(profileErr)
	}
	want := os.Getenv("DISTRIBUTED_DIAGNOSTIC_WANT")
	if got.Outcome != want || got.Context != "offline" || got.Profile != profile.Service || (err == nil) != (want == "readable") {
		t.Fatalf("native command: %+v, error %v", got, err)
	}
	if got.ReadAccess != (want == "readable" || want == "not-logged-in") {
		t.Fatalf("incorrect read-access claim: %+v", got)
	}
	if strings.Contains(stdout.String()+stderr.String(), "diagnostic-secret") {
		t.Fatal("credential in output")
	}
	if os.Getenv("DISTRIBUTED_DIAGNOSTIC_EMIT") == "1" {
		if _, writeErr := io.WriteString(os.Stdout, stdout.String()); writeErr != nil {
			t.Fatal(writeErr)
		}
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func TestNativeClaudeKeychainEmptyStorageIsNotLogin(t *testing.T) {
	profile := claudecredentials.Profile{Service: "Claude Code-credentials", Account: "synthetic"}
	path := filepath.Join(t.TempDir(), "Library", "Keychains", "empty.keychain-db")
	if err := createClaudeDiagnosticFixture(path, profile, `{}`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := deleteClaudeDiagnosticFixture(path); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeClaudeKeychainCommandChild$")
	cmd.Env = []string{"HOME=" + t.TempDir(), "USER=synthetic", "DISTRIBUTED_DIAGNOSTIC_STORE=" + path, "DISTRIBUTED_DIAGNOSTIC_WANT=not-logged-in"}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("empty native storage: %v: %s", err, output)
	}
}

func TestNativeClaudeKeychainForeignExecutableSharesToolIdentity(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	profile := claudecredentials.Profile{Service: "distributed-isolated-diagnostic", Account: "synthetic"}
	path := filepath.Join(t.TempDir(), "Library", "Keychains", "isolated.keychain-db")
	if err := createClaudeDiagnosticFixture(path, profile, `{"claudeAiOauth":{"accessToken":"foreign-secret-never-print"}}`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := deleteClaudeDiagnosticFixture(path); err != nil {
			t.Error(err)
		}
	}()
	k := claudecredentials.NewKeychain(path)
	if got := claudeRead(k, profile); got.Outcome != "readable" {
		t.Fatalf("creator read precondition: %+v", got)
	}
	source := filepath.Join(t.TempDir(), "foreign.go")
	program := `package main
import("encoding/json";"os";"errors";"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials";"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag")
func main(){p:=claudecredentials.Profile{Service:os.Args[2],Account:os.Args[3]};_,err:=claudecredentials.NewKeychain(os.Args[1]).ReadNative(p);r:=diag.ClaudeAccess{Context:"offline",Profile:p.Service,Outcome:"unavailable"};var failure *claudecredentials.Error;if errors.As(err,&failure){r.Outcome=string(failure.Kind)};if err==nil{r.Outcome="readable";r.ReadAccess=true};json.NewEncoder(os.Stdout).Encode(r)}`
	if err := os.WriteFile(source, []byte(program), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "foreign")
	if output, err := exec.CommandContext(ctx, "go", "build", "-o", binary, source).CombinedOutput(); err != nil {
		t.Fatalf("build foreign reader: %v: %s", err, output)
	}
	probeCtx, probeCancel := context.WithTimeout(ctx, 10*time.Second)
	defer probeCancel()
	output, err := exec.CommandContext(probeCtx, binary, path, profile.Service, profile.Account).CombinedOutput()
	if err != nil {
		t.Fatalf("foreign read: %v: %s", err, output)
	}
	var got diag.ClaudeAccess
	if err := json.Unmarshal(output, &got); err != nil {
		t.Fatal(err)
	}
	if got.Outcome != "readable" || !got.ReadAccess || strings.Contains(string(output), "foreign-secret") {
		t.Fatalf("foreign identity: %+v", got)
	}
	if got := claudeRead(k, profile); got.Outcome != "readable" {
		t.Fatal("foreign reader changed creator access")
	}
}
