package node_test

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Real bash processes on node-owned PTYs cover terminal shells. A hub/browser
// e2e adds no environment construction, so this regression does not need a GUI
// or access to the operator's clipboard.
func TestTerminalLaunchesUseUTF8WithoutAServiceLocale(t *testing.T) {
	t.Parallel()
	const script = `text='—Grüße日本語😀'; printf 'locale=[%s|%s|%s] chars=[%s]\n' "$LANG" "$LC_CTYPE" "$LC_ALL" "${#text}"; exec cat`
	wantLocale := "C.UTF-8"
	if runtime.GOOS == "darwin" {
		wantLocale = "en_US.UTF-8"
	}
	for _, override := range []bool{false, true} {
		name := "unset"
		if override {
			name = "caller-LC_ALL"
		}
		t.Run(name, func(t *testing.T) {
			var env []string
			if override {
				env = append(env, "LC_ALL=C")
			}
			argv := []string{"bash", "--noprofile", "--norc", "-c", script}
			// A terminal runs in its topic's sandbox; the passthrough fake runs
			// the guest argv on this machine.
			n, _, _ := topicTerminalNode(t, "tpc_locale", env...)
			term, err := n.OpenTerminal(protocol.TerminalOpenCommand{
				TopicID: "tpc_locale", Shells: shellsOf(argv[0], argv[1:]...),
			})
			if err != nil {
				t.Fatal(err)
			}
			live, err := n.LiveTerminal(term.ID)
			if err != nil {
				t.Fatal(err)
			}
			a := live.Attach()
			defer a.Detach()
			seen := a.Snapshot().Data
			want := "locale=[" + wantLocale + "|" + wantLocale + "|] chars=[10]"
			const processTimeout = 10 * time.Second
			timer := time.NewTimer(processTimeout)
			defer timer.Stop()
			for !strings.Contains(seen, want) {
				select {
				case event, ok := <-a.Output():
					if !ok {
						t.Fatalf("process ended: %v; output %q", a.Err(), seen)
					}
					seen += string(event.Data)
				case <-timer.C:
					t.Fatalf("wanted %q; output %q", want, seen)
				}
			}
		})
	}
}
