package stats

import (
	"errors"
	"maps"
	"testing"
)

// Recorded `lsof -a -d cwd -Fpn -p 501,502,503` on macOS: lsof selects the
// descriptor field whether asked or not, and a pid that exited in between is
// simply absent from what it printed.
func TestLsofCwdOutputIsReadPerProcess(t *testing.T) {
	for name, test := range map[string]struct {
		out  string
		want map[int]string
	}{
		"two processes": {
			out:  "p501\nfcwd\nn/Users/op/work/web\np503\nfcwd\nn/\n",
			want: map[int]string{501: "/Users/op/work/web", 503: "/"},
		},
		"nothing printed": {out: "", want: map[int]string{}},
		"a path with spaces": {
			out:  "p77\nfcwd\nn/Users/op/My Work\n",
			want: map[int]string{77: "/Users/op/My Work"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := lsofCwds([]byte(test.out))
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got, test.want) {
				t.Errorf("cwds = %v, want %v", got, test.want)
			}
		})
	}
	if _, err := lsofCwds([]byte("pnope\nn/\n")); err == nil {
		t.Error("a process line that is not a pid was accepted")
	}
}

func TestEveryPortOfAHolderGetsItsCwd(t *testing.T) {
	var asked []int
	ports, err := withCwds([]Port{
		{Port: 80, Protocol: "tcp", PID: 7},
		{Port: 80, Protocol: "tcp6", PID: 7},
		{Port: 90, Protocol: "tcp", PID: 8},
	}, func(pids []int) (map[int]string, error) {
		asked = pids
		return map[int]string{7: "/w"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 {
		t.Errorf("asked for %v, want each holder once", asked)
	}
	if ports[0].Cwd != "/w" || ports[1].Cwd != "/w" || ports[2].Cwd != "" {
		t.Errorf("ports = %+v", ports)
	}

	failure := errors.New("no lsof")
	if _, err := withCwds([]Port{{PID: 1}}, func([]int) (map[int]string, error) { return nil, failure }); !errors.Is(err, failure) {
		t.Errorf("err = %v, want the reader's", err)
	}
}
