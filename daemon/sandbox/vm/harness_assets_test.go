package vm

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sharedir"
)

func TestGuestHarnessRefreshPreservesUserFiles(t *testing.T) {
	runnerHome := guestHarnessCIStartup(t)
	share := t.TempDir()
	t.Setenv(sharedir.Env, share)
	// Bundle contents are data to this installer; this fixture exercises quotes,
	// newlines and shell syntax without testing or changing prompt semantics.
	current := []byte("// new node bundle\nexport const value = '$HOME `literal` \\\"quoted\\\"';\n")
	writeGuestPackageFixture(t, share, current)
	for _, shape := range []string{"regular", "symlink", "hardlink"} {
		t.Run(shape, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "guest's home")
			dir := filepath.Join(home, ".config", "opencode")
			if err := os.MkdirAll(filepath.Join(dir, "plugins"), 0o700); err != nil {
				t.Fatal(err)
			}
			old := []byte("// previous node bundle\n")
			userFile := filepath.Join(home, "project-data")
			if err := os.WriteFile(userFile, old, 0o600); err != nil {
				t.Fatal(err)
			}
			asset := filepath.Join(dir, OpenCodeGuestPackageDirectory)
			var err error
			switch shape {
			case "regular":
				err = os.Mkdir(asset, 0o700)
				if err == nil {
					err = os.WriteFile(filepath.Join(asset, "index.js"), old, 0o600)
				}
			case "symlink":
				err = os.Symlink(userFile, asset)
			case "hardlink":
				err = os.Link(userFile, asset)
			}
			if err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(home, ".config", "opencode", "opencode.json")
			otherPlugin := filepath.Join(dir, "plugins", "user-plugin.js")
			userConfig := []byte(`{"model":"user-choice","plugin":["user-plugin"]}`)
			for _, file := range []string{config, otherPlugin} {
				if err := os.WriteFile(file, userConfig, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if shape != "regular" {
				assertHarnessAsset(t, asset, old)
			}
			for range 2 { // The next restart must be as safe as the upgrade restart.
				if output, err := runGuestInstall(t, home); err != nil {
					t.Fatalf("refresh: %v\n%s", err, output)
				}
				for _, name := range []string{"index.js", "package.json", "THIRD_PARTY_NOTICES.txt"} {
					assertHarnessAsset(t, filepath.Join(asset, name), current)
				}
				assertHarnessAsset(t, userFile, old)
				assertHarnessAsset(t, config, userConfig)
				assertHarnessAsset(t, otherPlugin, userConfig)
				assertHarnessRunnerHomeUntouched(t, runnerHome)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 3 {
				t.Fatalf("refresh left unexpected files: %v", entries)
			}
			info, err := os.Lstat(asset)
			if err != nil {
				t.Fatal(err)
			}
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				t.Fatal("node asset was not replaced as a package directory")
			}
		})
	}
}

func TestGuestHarnessRefreshRefusesUnsafeDestinationAndMissingBundle(t *testing.T) {
	runnerHome := guestHarnessCIStartup(t)
	share, home := t.TempDir(), t.TempDir()
	t.Setenv(sharedir.Env, share)
	if install, err := guestHarnessInstallScripts(guestConfigDir(home)); err == nil || len(install.Steps) != 0 {
		t.Fatal("missing current bundle produced an install script")
	}
	writeGuestPackageFixture(t, share, []byte("current"))
	target := filepath.Join(home, ".config", "opencode", OpenCodeGuestPackageDirectory)
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(target, "user-file")
	if err := os.WriteFile(marker, []byte("preserved"), 0o600); err != nil {
		t.Fatal(err)
	}
	const reason = "OpenCode package contains an unowned file"
	output, err := runGuestInstall(t, home)
	if err == nil || !strings.Contains(output, reason) {
		t.Fatalf("unsafe destination: err=%v output=%q, want %q", err, output, reason)
	}
	assertHarnessRunnerHomeUntouched(t, runnerHome)
	assertHarnessAsset(t, marker, []byte("preserved"))
}

func TestGuestHarnessShellUsesGuestHomeDespiteCIStartup(t *testing.T) {
	runnerHome := guestHarnessCIStartup(t)
	guestHome := filepath.Join(t.TempDir(), "guest's home")
	const probe = `printf '%s' "$HOME"`
	for _, tc := range []struct {
		name, program string
		args          []string
		readsStartup  bool
	}{
		{"previous fixture", "bash", []string{"-c", probe}, true},
		{"CI step flags", "/bin/bash", []string{"--noprofile", "--norc", "-e", "-o", "pipefail", "-c", probe}, true},
		{"SDK Sandbox.Shell", "/bin/sh", []string{"-c", probe}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, suppliedHome := range []string{guestHome, ""} {
				cmd := exec.CommandContext(t.Context(), tc.program, tc.args...)
				cmd.Env = append(os.Environ(), "HOME="+suppliedHome)
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("probe %s: %v\n%s", tc.program, err, output)
				}
				want := suppliedHome
				if tc.readsStartup {
					want = runnerHome
				}
				if string(output) != want {
					t.Fatalf("%s HOME=%q, want %q", tc.name, output, want)
				}
			}
		})
	}
	assertHarnessRunnerHomeUntouched(t, runnerHome)
}

func assertHarnessRunnerHomeUntouched(t *testing.T, home string) {
	t.Helper()
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("guest asset operation wrote into the CI runner home: %v", entries)
	}
}

// CI's runner image sets BASH_ENV to devbox-env.sh, whose exports restore the
// image's baked-in HOME even for `bash --noprofile --norc -c`. Use a temporary
// runner home so reproducing that boundary never writes into the operator's home.
func guestHarnessCIStartup(t *testing.T) string {
	t.Helper()
	runnerHome := t.TempDir()
	startup := filepath.Join(t.TempDir(), "devbox-env.sh")
	// devbox shellenv emits HOME as a literal captured when the image is built.
	content := "export HOME='" + strings.ReplaceAll(runnerHome, "'", "'\\''") + "';\n"
	if err := os.WriteFile(startup, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASH_ENV", startup)
	return runnerHome
}

func assertHarnessAsset(t *testing.T, file string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s changed unexpectedly", file)
	}
}

// runGuestInstall runs the install the way a guest does: one shell per step,
// in order, and the cleanup step when one of them fails.
//
// Sandbox.Shell in the pinned SDK executes /bin/sh -c, not bash -c. The latter
// sources the host runner's BASH_ENV.
func runGuestInstall(t *testing.T, home string) (string, error) {
	t.Helper()

	install, err := guestHarnessInstallScripts(guestConfigDir(home))
	if err != nil {
		t.Fatal(err)
	}
	run := func(script string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
		cmd.Env = append(os.Environ(), "HOME="+home)
		output, err := cmd.CombinedOutput()

		return string(output), err
	}
	for _, step := range install.Steps {
		// The bound this is split for: one argv string, capped by the kernel
		// well below what the whole bundle needs.
		if len(step) > guestArgumentBytes {
			t.Fatalf("an install step is %d bytes, and one argument may be %d", len(step), guestArgumentBytes)
		}
		output, err := run(step)
		if err != nil {
			if _, cleanupErr := run(install.Cleanup); cleanupErr != nil {
				t.Fatalf("cleaning up a failed install: %v", cleanupErr)
			}

			return output, err
		}
	}

	return "", nil
}

// guestArgumentBytes is Linux's MAX_ARG_STRLEN: thirty-two pages, the most one
// argument of an exec may be however much room the rest of the list has. It is
// spelt out here rather than read from the kernel because it is the number the
// install is split against, and a test that asked the kernel would pass on a
// machine whose kernel agreed with a bug.
const guestArgumentBytes = 32 * 4096

// The bundle that ships is bigger than one argument, which is the whole reason
// the install is a sequence. This is that fact, checked against the artifact
// rather than against a fixture: a step that grew past the bound would fail
// inside a guest, minutes into preparing a topic, saying only "Argument list
// too long".
func TestTheGuestInstallFitsInTheArgumentsAGuestAccepts(t *testing.T) {
	share := t.TempDir()
	t.Setenv(sharedir.Env, share)
	// Larger than one argument, as the shipped bundle is.
	bundle := bytes.Repeat([]byte("// the opencode plugin, as big as it really is\n"), 8000)
	writeGuestPackageFixture(t, share, bundle)
	install, err := guestHarnessInstallScripts(guestConfigDir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if len(install.Steps) < 3 {
		t.Fatalf("a bundle of %d bytes was staged in %d steps", len(bundle), len(install.Steps))
	}
	for i, step := range install.Steps {
		if len(step) > guestArgumentBytes {
			t.Errorf("step %d is %d bytes, and one argument may be %d", i, len(step), guestArgumentBytes)
		}
	}

	// And it arrives whole.
	home := filepath.Join(t.TempDir(), "guest home")
	if output, err := runGuestInstall(t, home); err != nil {
		t.Fatalf("install: %v\n%s", err, output)
	}
	for _, name := range []string{"index.js", "package.json", "THIRD_PARTY_NOTICES.txt"} {
		assertHarnessAsset(t, filepath.Join(home, ".config", "opencode", OpenCodeGuestPackageDirectory, name), bundle)
	}
}

// guestConfigDir is the configuration directory `opencode-seed --config-dir`
// reports for a guest user with home and no OpenCode environment overrides.
func guestConfigDir(home string) string {
	return filepath.Join(home, ".config", "opencode")
}

func writeGuestPackageFixture(t *testing.T, share string, content []byte) {
	t.Helper()
	dir := filepath.Join(share, OpenCodeLoginDirectory)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"index.js", "package.json", "THIRD_PARTY_NOTICES.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGuestPairedPackageInterruptedChunksPreservePublishedPackage(t *testing.T) {
	share, home := t.TempDir(), t.TempDir()
	t.Setenv(sharedir.Env, share)
	writeGuestPackageFixture(t, share, []byte("old complete package"))
	if output, err := runGuestInstall(t, home); err != nil {
		t.Fatalf("initial install: %v %s", err, output)
	}
	target := filepath.Join(home, ".config", "opencode", OpenCodeGuestPackageDirectory)
	routing := []byte(`{"anthropicGrant":"DISTRIBUTED_OAUTH_access_` + strings.Repeat("a", 64) + `"}`)
	if err := os.WriteFile(filepath.Join(target, "oauth-routing.json"), routing, 0o600); err != nil {
		t.Fatal(err)
	}
	writeGuestPackageFixture(t, share, bytes.Repeat([]byte("new complete package"), guestChunkBytes))
	install, err := guestHarnessInstallScripts(guestConfigDir(home))
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range install.Steps[:4] {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", step)
		cmd.Env = append(os.Environ(), "HOME="+home)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("staging: %v %s", err, output)
		}
		for _, name := range []string{"index.js", "package.json", "THIRD_PARTY_NOTICES.txt"} {
			assertHarnessAsset(t, filepath.Join(target, name), []byte("old complete package"))
		}
	}
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", install.Cleanup)
	cmd.Env = append(os.Environ(), "HOME="+home)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cleanup: %v %s", err, output)
	}
	assertHarnessAsset(t, filepath.Join(target, "oauth-routing.json"), routing)
	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil || len(entries) != 1 {
		t.Fatal("interrupted install left staging", err)
	}
	if output, err := runGuestInstall(t, home); err != nil {
		t.Fatalf("complete refresh: %v %s", err, output)
	}
	assertHarnessAsset(t, filepath.Join(target, "oauth-routing.json"), routing)
}
