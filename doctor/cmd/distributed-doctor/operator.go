package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"syscall"
)

// Started under sudo, the doctor becomes the operator who typed it.
//
// Everything it looks at is theirs: their user manager answers which unit is
// on, their home holds the user-scope configuration and the app's profile. As
// root it would ask root's manager and read root's home, and report a machine
// that is not this one. So it runs itself again as them, before anything is
// looked at, and asks sudo again for the one read that needs root — which sudo,
// having just been answered, does not ask twice for.
//
// Real root with nobody behind it — a container, the CI job — has nobody to
// become and checks everything directly. The hidden verbs are the privileged
// children of an operator's run and stay root.

// invocation is what decides whether this process runs itself again.
type invocation struct {
	euid     int
	sudoUser string
	goos     string

	// runUser is where user managers keep their runtime directories.
	runUser string

	lookup func(name string) (*user.User, error)

	// getenv reads this process's environment.
	getenv func(name string) (string, bool)
}

// carried is the environment the operator's terminal set that sudo's
// env_reset drops and the report reads: whether to colour it, and how.
var carried = []string{"NO_COLOR", "TERM", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"}

// thisInvocation is the process as it was started.
func thisInvocation() invocation {
	return invocation{
		euid:     os.Geteuid(),
		sudoUser: os.Getenv("SUDO_USER"),
		goos:     runtime.GOOS,
		runUser:  "/run/user",
		lookup:   user.Lookup,
		getenv:   os.LookupEnv,
	}
}

// underSudo is whether this is root started by an operator through sudo, on a
// machine whose user managers are systemd's.
func (i invocation) underSudo() bool {
	return i.euid == 0 && i.sudoUser != "" && i.sudoUser != "root" && i.goos == "linux"
}

// operatorArgv is the command line that runs this doctor as the operator, or
// nil when it runs as it is.
//
// The re-run sees SUDO_USER=root, because root started it, and so does not run
// itself again. XDG_RUNTIME_DIR is what `systemctl --user` finds the operator's
// manager by; sudo's env_reset drops it and sets HOME, and with no runtime
// directory there is no manager to reach, so it is set only when there is one.
// env_reset drops the carried settings too, so they are handed on as they were.
func (i invocation) operatorArgv(self string, hidden bool, args []string) ([]string, error) {
	if !i.underSudo() || hidden {
		return nil, nil
	}

	operator, err := i.lookup(i.sudoUser)
	if err != nil {
		return nil, fmt.Errorf("find %s, who started this with sudo: %w", i.sudoUser, err)
	}

	var env []string
	if runtimeDir := filepath.Join(i.runUser, operator.Uid); isDir(runtimeDir) {
		env = append(env, "XDG_RUNTIME_DIR="+runtimeDir)
	}
	for _, name := range carried {
		if value, set := i.getenv(name); set {
			env = append(env, name+"="+value)
		}
	}

	argv := []string{"sudo", "-u", i.sudoUser, "--"}
	if len(env) > 0 {
		argv = append(append(argv, "env"), env...)
	}

	return append(append(argv, self), args...), nil
}

// becomeOperator runs this doctor again as the operator when it was started
// under sudo. Nothing comes back from a successful exec.
func becomeOperator(args []string) error {
	// Asked first, so an ordinary run builds nothing to find out it has nobody
	// to become.
	invoked := thisInvocation()
	if !invoked.underSudo() {
		return nil
	}

	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find this program: %w", err)
	}

	argv, err := invoked.operatorArgv(self, hiddenVerb(args), args)
	if err != nil || argv == nil {
		return err
	}

	sudo, err := exec.LookPath(argv[0])
	if err != nil {
		return fmt.Errorf("find sudo to run this again as %s: %w", argv[2], err)
	}
	if err := syscall.Exec(sudo, argv, os.Environ()); err != nil {
		return fmt.Errorf("run this again as %s: %w", argv[2], err)
	}

	return nil
}

// hiddenVerb is whether these arguments name one of the privileged children.
// The tree is only asked which verb it is; nothing it holds is used.
func hiddenVerb(args []string) bool {
	verb, _, err := newRoot(machine(), os.Stdout, os.Stdin, os.Stderr).Find(args)

	return err == nil && verb.Hidden
}

func isDir(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.IsDir()
}
