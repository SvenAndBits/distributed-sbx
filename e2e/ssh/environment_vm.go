//go:build sandboxvm

package sshproof

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/coder/websocket"
)

const environmentProbe = terraformGuestDir + "/bin/environment-probe"

func environmentProject(project *Project) {
	stage := project.Stage
	project.Stage = func(t *testing.T, ctx context.Context, checkout string) {
		stage(t, ctx, checkout)
		directory := filepath.Join(checkout, terraformProjectDir, "bin")
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		binary := filepath.Join(directory, "environment-probe")
		build := exec.CommandContext(ctx, "devbox", "run", "--", "env", "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH, "go", "build", "-trimpath", "-ldflags", "-s -w", "-o", binary, "./e2e/ssh/testdata/environmentclient")
		build.Dir, build.Env = Root(t), processEnvironment()
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build CI environment probe: %v\n%s", err, output)
		}
		if err := os.Chmod(binary, 0o755); err != nil {
			t.Fatal(err)
		}
		// Only the paid harness is replaced. The real node still selects its
		// adapter, creates the session, wraps its PTY and supplies its environment.
		if err := os.Link(binary, filepath.Join(directory, "claude")); err != nil {
			t.Fatal(err)
		}
		envrc := "printf '%s\\n%s\\n' \"$SSH_AUTH_SOCK\" \"$GIT_CONFIG_GLOBAL\" > .ssh-env-direnv-input\n" +
			"export SSH_AUTH_SOCK=/tmp/direnv-agent\nexport GIT_CONFIG_GLOBAL=/tmp/direnv-gitconfig\nexport XDG_CONFIG_HOME=/tmp/direnv-xdg\nexport SSH_ENV_ALLOWED=direnv-visited\n"
		file := filepath.Join(checkout, terraformProjectDir, "environment.envrc")
		if err := os.WriteFile(file, []byte(envrc), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(file, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	project.Env = map[string]string{
		"SSH_AUTH_SOCK":     "/tmp/project-agent",
		"GIT_CONFIG_GLOBAL": "/tmp/project-gitconfig",
		"XDG_CONFIG_HOME":   "/tmp/project-xdg",
		"PATH":              terraformGuestDir + "/bin:/opt/distributed/bin:/usr/local/bin:/usr/bin:/bin",
	}
	project.Setup = append(project.Setup, "command -v direnv >/dev/null && cp "+ShellQuote(terraformGuestDir+"/environment.envrc")+" .envrc && direnv allow .")
}

// CheckAPILaunchEnvironment observes an API-created topic terminal. SDK exec is
// not used to launch the observed process or supply its expected values.
func (p *ProductionSandbox) CheckAPILaunchEnvironment(t *testing.T, ctx context.Context) {
	t.Helper()
	globalConfig, err := p.Sandbox.FS().ReadString(ctx, vm.SSHGlobalGitConfigPathFile)
	if err != nil || !path.IsAbs(globalConfig) || strings.ContainsAny(globalConfig, "\r\n\x00") {
		t.Fatal("production provisioning did not publish an absolute Git entrypoint path")
	}
	var terminal protocol.TerminalCreationResult
	if err := json.Unmarshal(p.Hub.Request(t, ctx, http.MethodPost, "/api/topics/"+p.TopicID+"/terminals", nil, http.StatusCreated), &terminal); err != nil {
		t.Fatal(err)
	}
	if terminal.ID == "" || terminal.TopicID != p.TopicID || terminal.Launch.Shell.Executable == "" {
		t.Fatalf("operator terminal API returned no matching terminal and shell: id=%q topic=%q shell=%q", terminal.ID, terminal.TopicID, terminal.Launch.Shell.Executable)
	}
	defer func() {
		p.Hub.Request(t, context.WithoutCancel(ctx), http.MethodDelete, "/api/topics/"+p.TopicID+"/terminals/"+terminal.ID+"?force=true", nil, http.StatusNoContent)
	}()
	terminalSocket := p.attachProcess(t, ctx, "/terminals/"+terminal.ID+"/attach")
	defer func() {
		if err := terminalSocket.CloseNow(); err != nil {
			t.Error(err)
		}
	}()
	if err := terminalSocket.Write(ctx, websocket.MessageBinary, []byte(environmentProbe+" terminal\n")); err != nil {
		t.Fatal(err)
	}
	waitEnvironmentMarker(t, ctx, terminalSocket, "SSH_ENV_READY_terminal")
	p.environmentFacts(t, ctx, "terminal", globalConfig)
}

func (p *ProductionSandbox) environmentFacts(t *testing.T, ctx context.Context, mode, globalConfig string) {
	t.Helper()
	data, err := p.Sandbox.FS().Read(ctx, p.WorkDir+"/.ssh-env-"+mode+".json")
	if err != nil {
		t.Fatal(err)
	}
	var facts struct {
		Mode           string   `json:"mode"`
		UID            int      `json:"uid"`
		Socket         string   `json:"socket"`
		GitConfig      string   `json:"gitConfig"`
		Signed         bool     `json:"signed"`
		HostRuntimeEnv []string `json:"hostRuntimeEnv"`
	}
	if err := json.Unmarshal(data, &facts); err != nil {
		t.Fatal(err)
	}
	if facts.Mode != mode || facts.UID == 0 || facts.Socket != vm.SSHSocket || facts.GitConfig != globalConfig || !facts.Signed {
		t.Fatalf("node-created %s did not inherit the managed authority", mode)
	}
	if len(facts.HostRuntimeEnv) != 0 {
		t.Fatalf("node-created guest %s inherited host-only runtime settings: %v", mode, facts.HostRuntimeEnv)
	}
}

func (p *ProductionSandbox) nodeRequest(t *testing.T, ctx context.Context, method, route string, body []byte, want int) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, method, p.nodeEndpoint+route, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+p.nodeToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := p.Hub.Server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatal("node API response could not be read and closed")
	}
	if response.StatusCode != want {
		t.Fatalf("node %s %s returned %d", method, route, response.StatusCode)
	}
	return data
}

func (p *ProductionSandbox) attachProcess(t *testing.T, ctx context.Context, route string) *websocket.Conn {
	t.Helper()
	connection, response, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(p.nodeEndpoint, "http")+route, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + p.nodeToken}}})
	if err != nil && response != nil && response.Body != nil {
		if err := response.Body.Close(); err != nil {
			t.Error(err)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	connection.SetReadLimit(2 << 20)
	if err := connection.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":160,"rows":40}`)); err != nil {
		t.Fatal(err)
	}
	return connection
}

// environmentProbeFailed is what testdata/environmentclient prints before it
// exits non-zero. A shell stays open after it, so only this says the marker
// will never come.
const environmentProbeFailed = "environment launch proof failed:"

func waitEnvironmentMarker(t *testing.T, ctx context.Context, connection *websocket.Conn, marker string) {
	t.Helper()
	var output string
	for !strings.Contains(output, marker) {
		// The whole failure line, so the reason after the prefix is quoted.
		if _, reason, failed := strings.Cut(output, environmentProbeFailed); failed && strings.Contains(reason, "\n") {
			t.Fatalf("%s never came\nPTY output:\n%q", marker, output)
		}
		kind, data, err := connection.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %s: %v\nPTY output:\n%q", marker, err, output)
		}
		if kind == websocket.MessageBinary {
			output += string(data)
		} else {
			var frame struct {
				Type protocol.FrameType `json:"type"`
				Data string             `json:"data"`
				Code int                `json:"code"`
			}
			if err := json.Unmarshal(data, &frame); err != nil {
				t.Fatal(err)
			}
			if frame.Type == protocol.FrameExit {
				t.Fatalf("API-created process exited %d before %s\nPTY output:\n%q", frame.Code, marker, output)
			}
			output += frame.Data
		}
		const retainedOutput = 64 << 10
		if len(output) > retainedOutput {
			output = output[len(output)-retainedOutput:]
		}
	}
}
