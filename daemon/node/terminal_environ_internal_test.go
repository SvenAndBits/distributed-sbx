package node

import (
	"slices"
	"strings"
	"testing"
)

// A host terminal's environment is the node's configured one: the runtime
// home the daemon put there (or left out) reaches the shell unchanged, so a
// host msb sees the node's runtime home and nothing older.
func TestTerminalEnvironCarriesTheNodesRuntimeHome(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{"sandbox-capable", []string{"PATH=/usr/bin", "MSB_HOME=/data/runtime"}, "MSB_HOME=/data/runtime"},
		{"without sandbox support", []string{"PATH=/usr/bin"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, err := New(Config{ID: "nod_terminal_env", Env: tc.env, Cols: 80, Rows: 24})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = n.Close() })
			env := n.terminalEnviron()
			idx := slices.IndexFunc(env, func(e string) bool { return strings.HasPrefix(e, "MSB_HOME=") })
			switch {
			case tc.want == "" && idx >= 0:
				t.Fatalf("terminal environment has %s, want none", env[idx])
			case tc.want != "" && (idx < 0 || env[idx] != tc.want):
				t.Fatalf("terminal environment = %v, want %s", env, tc.want)
			}
		})
	}
}
