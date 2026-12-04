//go:build sandboxvm

package smoke

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
)

// This credential is test data, registered host-side and never given to the guest.
const placeholderDummyToken = "npm-smoke-dummy-credential-4e71b6"

func placeholderAllow() map[string][]string {
	return map[string][]string{"NPM_TOKEN": {"registry.npmjs.org:443"}}
}

type modelBody struct {
	method, path, contentType, body string
	err                             error
}

// The receiver is HTTP so the body traverses runtime secret scanning on its
// ephemeral port. TLS on that port would bypass the default 443 interception
// and could succeed even without placeholder passthrough. Intercepted TLS
// passthrough is the pinned runtime's proof, not this smoke's. curl uses IPv4
// because httptest's listener is IPv4; the guest still addresses it through the
// runtime host alias.
func startModelReceiver(t *testing.T) (string, chan modelBody) {
	t.Helper()
	bodies := make(chan modelBody, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		bodies <- modelBody{r.Method, r.URL.Path, r.Header.Get("Content-Type"), string(raw), err}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	port := strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)
	return "http://" + net.JoinHostPort(vm.RuntimeHostAlias, port), bodies
}

// The model receiver is an allowed network route but not an NPM_TOKEN
// substitution destination. The existing prepare step still proves that clone
// credentials are substituted at their authorized destination.
func stepPlaceholderPassthrough(t *testing.T, s *smoke) {
	placeholder := vm.StaticPlaceholder(smokeTopic, "NPM_TOKEN")
	env := s.guestEnv()
	env["NPM_TOKEN"] = vm.StaticPlaceholders(smokeTopic, placeholderAllow())["NPM_TOKEN"]
	sb := s.sandbox(t)
	echo, err := sb.Shell(s.ctx, `printf %s "$NPM_TOKEN"`, microsandbox.WithExecEnv(env))
	if err != nil || echo.ExitCode() != 0 || echo.Stdout() != placeholder {
		t.Fatal("guest environment did not contain only the NPM_TOKEN placeholder")
	}
	const modelPath = "/tmp/placeholder-model.json"
	body := `{"model":"smoke-model","messages":[{"role":"user","content":"NPM_TOKEN=` + placeholder + `"}],"stream":false}`
	if err := sb.FS().Write(s.ctx, modelPath, []byte(body)); err != nil {
		t.Fatal(err)
	}
	status := s.must(t, "curl -4 --fail --silent --show-error --max-time 15 -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' --data-binary @"+modelPath+" "+s.modelEndpoint+"/v1/chat/completions")
	if status != "204" {
		t.Fatalf("model receiver status = %q, want 204", status)
	}
	select {
	case got := <-s.modelBodies:
		if got.err != nil || got.method != http.MethodPost || got.path != "/v1/chat/completions" || got.contentType != "application/json" || got.body != body {
			t.Fatal("HTTP receiver did not receive the unchanged placeholder-bearing model body")
		}
	case <-time.After(terminalWait):
		t.Fatal("placeholder-bearing model request never reached the HTTP receiver")
	}
}
