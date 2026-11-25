package vm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The tools the preparation links take the same script, so all are run
// through every shape of destination a guest's own local bin may be in.
func TestGuestToolLinkPreservesExistingFiles(t *testing.T) {
	for _, tool := range []string{guestVaultCommand, guestBrowserCommand, guestDockerCredentialCommand} {
		for _, shape := range []string{"absent", "ours", "file", "directory", "symlink", "hardlink", "missing source"} {
			t.Run(filepath.Base(tool)+"/"+shape, func(t *testing.T) {
				linkShape(t, tool, shape)
			})
		}
	}
}

func linkShape(t *testing.T, tool, shape string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "guest's local bin")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The installer links an executable; its bytes are not interpreted.
	// Use a real shell to exercise execution through the resulting link.
	source := "/bin/sh"
	name := filepath.Base(tool)
	target := filepath.Join(dir, name)
	userFile := filepath.Join(t.TempDir(), "user-file")
	if err := os.WriteFile(userFile, []byte("preserved"), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	switch shape {
	case "ours":
		err = os.Symlink(source, target)
	case "file":
		err = os.WriteFile(target, []byte("preserved"), 0o600)
	case "directory":
		err = os.Mkdir(target, 0o700)
	case "symlink":
		err = os.Symlink(userFile, target)
	case "hardlink":
		err = os.Link(userFile, target)
	case "missing source":
		source = filepath.Join(dir, "missing")
	}
	if err != nil {
		t.Fatal(err)
	}
	before, statErr := os.Lstat(target)
	if statErr != nil && !os.IsNotExist(statErr) {
		t.Fatal(statErr)
	}
	for range 2 {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", guestToolLinkScript, name, source, target)
		output, err := cmd.CombinedOutput()
		if shape == "absent" || shape == "ours" {
			if err != nil {
				t.Fatalf("install: %v: %s", err, output)
			}
			resolved, err := os.Readlink(target)
			if err != nil || resolved != source {
				t.Fatalf("command link = %q, %v", resolved, err)
			}
			command := exec.CommandContext(t.Context(), "/bin/sh", "-c", name+` -c 'exit 23'`)
			command.Env = append(os.Environ(), "PATH="+dir)
			if err := command.Run(); err == nil || command.ProcessState.ExitCode() != 23 {
				t.Fatalf("execution through command lookup: %v", err)
			}
		} else {
			reason := "command path is occupied"
			if shape == "missing source" {
				reason = "mounted " + name + " executable is unavailable"
			}
			if err == nil || !strings.Contains(string(output), reason) {
				t.Fatalf("install error = %v, output = %q; want %q", err, output, reason)
			}
		}
	}
	if before != nil {
		after, err := os.Lstat(target)
		if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
			t.Fatalf("existing destination was changed: %v", err)
		}
	}
	content, err := os.ReadFile(userFile)
	if err != nil || string(content) != "preserved" {
		t.Fatalf("user file was changed: %q, %v", content, err)
	}
}
