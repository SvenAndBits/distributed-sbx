package vm

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The named path wins over everything, and is used as given.
func TestLocateGuestImagePrefersTheNamedPath(t *testing.T) {
	named := filepath.Join(t.TempDir(), "somewhere-else.img")
	if err := os.WriteFile(named, []byte("image"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	t.Setenv(GuestImageEnv, named)

	got, err := LocateGuestImage()
	if err != nil {
		t.Fatalf("LocateGuestImage: %v", err)
	}
	if got != named {
		t.Errorf("located %s, want the named %s", got, named)
	}
}

// A named path that is not there is an error, not a reason to fall back:
// somebody who names a file means that file, and quietly mounting a different
// one is the failure that takes an afternoon to find.
func TestLocateGuestImageRefusesAnAbsentNamedPath(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "not-there.img")
	t.Setenv(GuestImageEnv, absent)

	_, err := LocateGuestImage()
	if err == nil {
		t.Fatal("a named path that is not there was accepted")
	}
	if !strings.Contains(err.Error(), absent) {
		t.Errorf("error %q does not name %s", err, absent)
	}
}

// The development tree is the last rung, and it is what makes `make sandbox-smoke`
// work in a checkout with nothing installed and nothing exported. The working
// directory here is the package directory, several levels below the go.mod, so
// this also proves the walk up to the repository root.
func TestLocateGuestImageFindsTheDevelopmentTree(t *testing.T) {
	name := GuestImageName(runtime.GOARCH)
	dev := devTreeImage(name)
	if dev == "" {
		t.Fatal("no repository root above the package directory, so the dev rung cannot be tested")
	}
	if !strings.HasSuffix(dev, filepath.Join("dist", "guest-image", name)) {
		t.Errorf("the dev rung is %s, want it under dist/guest-image", dev)
	}

	if err := os.MkdirAll(filepath.Dir(dev), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, err := os.Stat(dev); err != nil {
		if err := os.WriteFile(dev, []byte("image"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		t.Cleanup(func() { _ = os.Remove(dev) })
	}

	// The packaged rung and the beside-the-binary rung pointed at empty
	// directories, so the development tree is the first place anything is.
	// Through the real machine instead, a machine with the node's package
	// installed answers with the packaged image and this asserted nothing about
	// the rung it is named for.
	got, err := GuestImageSearch{
		Name:     name,
		Packaged: t.TempDir(),
		Beside:   t.TempDir(),
		Dev:      dev,
	}.Locate()
	if err != nil {
		t.Fatalf("locate: %v", err)
	}
	if got != dev {
		t.Errorf("located %s, want the development tree's %s", got, dev)
	}
}

// And the packaged image wins over the development tree when both are there,
// which is the order an installed node relies on: the package's image is the
// one built for the runtime the package carries.
func TestThePackagedImageWinsOverTheDevelopmentTree(t *testing.T) {
	name := GuestImageName(runtime.GOARCH)
	packaged := t.TempDir()
	dev := filepath.Join(t.TempDir(), "dist", "guest-image", name)

	for _, path := range []string{filepath.Join(packaged, name), dev} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("image"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, err := GuestImageSearch{Name: name, Packaged: packaged, Beside: t.TempDir(), Dev: dev}.Locate()
	if err != nil {
		t.Fatalf("locate: %v", err)
	}
	if got != filepath.Join(packaged, name) {
		t.Errorf("located %s, want the packaged image", got)
	}
}

// The name carries the architecture because a macOS package will carry two of
// them: the guest is always Linux, on whichever architecture the host
// virtualizes.
func TestGuestImageNameCarriesTheArchitecture(t *testing.T) {
	if got, want := GuestImageName("arm64"), "distributed-guest_linux_arm64.img"; got != want {
		t.Errorf("GuestImageName(arm64) = %q, want %q", got, want)
	}
}

// The layout the image is built with and the layout the guest is pointed at are
// the same two paths, in two languages. The build script is the only thing that
// decides where the files land inside the image; these constants are the only
// thing that decides where the guest looks for them.
func TestGuestImageScriptUsesTheLayerLayout(t *testing.T) {
	script := readPackagingScript(t, "guest-image.sh")

	for _, path := range []string{LayerBinary, LayerMCP, LayerBrowser, LayerVault, LayerSSHAgent, LayerFleet, LayerFleetAgent, LayerDockerCredential} {
		// The script stages into a directory that becomes the root of the
		// image, so what it writes is the mount-relative half of these.
		inside := strings.TrimPrefix(path, LayerMount+"/")
		if !strings.Contains(script, inside) {
			t.Errorf("packaging/guest-image.sh never writes %s, which the guest reaches at %s", inside, path)
		}
	}
}

// readPackagingScript is a packaging script's text, read from the repository
// root the tests are run from a few directories below.
func readPackagingScript(t *testing.T, name string) string {
	t.Helper()

	root := repoRoot()
	if root == "" {
		t.Fatal("no repository root above the package directory")
	}

	body, err := os.ReadFile(filepath.Join(root, "packaging", name))
	if err != nil {
		t.Fatalf("reading packaging/%s: %v", name, err)
	}
	return string(body)
}
