package main

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"testing"
)

// operator is an invocation under sudo by uid 1000, with the user managers'
// runtime directories under a temporary directory.
func operator(t *testing.T) invocation {
	t.Helper()

	return invocation{
		euid:     0,
		sudoUser: "alice",
		goos:     "linux",
		runUser:  t.TempDir(),
		lookup: func(name string) (*user.User, error) {
			if name != "alice" {
				return nil, errors.New("no such user")
			}

			return &user.User{Username: name, Uid: "1000"}, nil
		},
		getenv: func(string) (string, bool) { return "", false },
	}
}

func TestUnderSudoTheDoctorRunsItselfAgainAsTheOperator(t *testing.T) {
	i := operator(t)
	runtimeDir := filepath.Join(i.runUser, "1000")
	if err := os.Mkdir(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	argv, err := i.operatorArgv("/usr/bin/distributed-doctor", false, []string{"check", "--json"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"sudo", "-u", "alice", "--", "env", "XDG_RUNTIME_DIR=" + runtimeDir,
		"/usr/bin/distributed-doctor", "check", "--json",
	}
	if !slices.Equal(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
}

// sudo's env_reset drops what the report's colour is read from, so it is handed
// on as it was set, empty included.
func TestTheTerminalsColourSettingsSurviveTheRerun(t *testing.T) {
	i := operator(t)
	i.getenv = func(name string) (string, bool) {
		value, set := map[string]string{
			"NO_COLOR": "1", "TERM": "xterm-256color", "XDG_CONFIG_HOME": "",
			"XDG_STATE_HOME": "/operator/state", "XDG_DATA_HOME": "/operator/data",
		}[name]
		return value, set
	}

	argv, err := i.operatorArgv("/usr/bin/distributed-doctor", false, []string{"check"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"sudo", "-u", "alice", "--", "env", "NO_COLOR=1", "TERM=xterm-256color",
		"XDG_CONFIG_HOME=", "XDG_STATE_HOME=/operator/state", "XDG_DATA_HOME=/operator/data",
		"/usr/bin/distributed-doctor", "check",
	}
	if !slices.Equal(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
}

// With no runtime directory there is no user manager to reach, so none is named.
func TestWithNoUserManagerNoRuntimeDirectoryIsNamed(t *testing.T) {
	argv, err := operator(t).operatorArgv("/usr/bin/distributed-doctor", false, []string{"check"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sudo", "-u", "alice", "--", "/usr/bin/distributed-doctor", "check"}
	if !slices.Equal(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
}

func TestTheDoctorRunsAsItIsWhenThereIsNobodyToBecome(t *testing.T) {
	for name, change := range map[string]func(*invocation){
		// The re-run itself: root started it, so SUDO_USER is root.
		"the re-run":         func(i *invocation) { i.sudoUser = "root" },
		"real root, no sudo": func(i *invocation) { i.sudoUser = "" },
		"the operator":       func(i *invocation) { i.euid = 1000 },
		"macOS":              func(i *invocation) { i.goos = "darwin" },
		"a privileged child": nil,
	} {
		t.Run(name, func(t *testing.T) {
			i := operator(t)
			hidden := change == nil
			if change != nil {
				change(&i)
			}

			argv, err := i.operatorArgv("/usr/bin/distributed-doctor", hidden, []string{"check"})
			if err != nil || argv != nil {
				t.Errorf("argv = %q, %v; want this process to run as it is", argv, err)
			}
		})
	}
}

func TestThePrivilegedChildrenAreTheHiddenVerbs(t *testing.T) {
	for args, want := range map[string]bool{
		"check-system":              true,
		"backup-hub-database":       true,
		"restore-hub-configuration": true,
		"wait-system":               true,
		"fix":                       false,
		"check":                     false,
		"update":                    false,
		"install":                   false,
	} {
		if got := hiddenVerb([]string{args}); got != want {
			t.Errorf("%s hidden = %v, want %v", args, got, want)
		}
	}
}
