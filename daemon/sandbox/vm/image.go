package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// GuestImageEnv names the raw guest filesystem image outright, overriding both
// the packaged path and the development tree. It is what a machine running a
// node from somewhere other than a package sets, and what the sandbox suites
// set so a test run mounts the image the tree just built.
const GuestImageEnv = "DISTRIBUTED_GUEST_IMAGE"

// GuestImageDir is where a package puts the image: beside the other files the
// node's own package installs rather than under /usr/bin, because it is data
// the node reads and not a program anything execs from the host.
const GuestImageDir = "/usr/lib/distributed"

// GuestImageName is the image's filename for a Linux guest of the given
// architecture. The architecture is in the name because a macOS package will
// carry two of them — the guest is always Linux, on whichever architecture the
// host virtualizes — and a name that did not say which would make that package
// unbuildable rather than merely absent.
func GuestImageName(goarch string) string {
	return "distributed-guest_linux_" + goarch + ".img"
}

// LocateGuestImage finds the raw read-only filesystem image mounted at
// LayerMount in every sandboxed topic's VM, and says where every place it
// looked was when there is none.
//
// The image is built once, at the node's build time, and carried by the node's
// package (packaging/guest-image.sh). It is not staged, not assembled and not
// written by the running node: what a topic mounts is a file the package put on
// disk, byte for byte, and the node only has to find it.
//
// Four places, in order:
//
//  1. GuestImageEnv, when it is set. An explicit path always wins, and an
//     explicit path that is not there is an error rather than a reason to look
//     somewhere else — somebody who names a file means that file.
//  2. GuestImageDir, where the .deb puts it.
//  3. Beside this executable, where the release tarball puts it: a tarball is
//     untarred onto a PATH by hand, so the image travels with the binary and
//     has to be found relative to it rather than at an absolute path nobody
//     created. Symlinks are resolved first — Homebrew's `bin` is a directory of
//     links into its Cellar, and the link's own directory holds no image.
//  4. dist/guest-image in the development tree, so `make sandbox-smoke` and its
//     siblings run against what the tree just built without anybody exporting
//     anything. Found by walking up from the working directory for the go.mod
//     at the repository root, because `go test` runs in the package directory
//     rather than at the root.
//
// The architecture is the host's, not a parameter: microsandbox virtualizes the
// native architecture rather than emulating one, so a guest of any other
// architecture would never run.
func LocateGuestImage() (string, error) {
	name := GuestImageName(runtime.GOARCH)

	return GuestImageSearch{
		Name:     name,
		Named:    os.Getenv(GuestImageEnv),
		Packaged: GuestImageDir,
		Beside:   executableDir(),
		Dev:      devTreeImage(name),
	}.Locate()
}

// GuestImageSearch is the four places a guest image is looked for, as values.
//
// LocateGuestImage fills it in from the machine. It is a type for the same
// reason setup.RuntimeSearch is: the resolution order is what a test has to
// prove, and on a machine with the node's package installed the packaged rung
// wins before the development tree is ever reached — so a test that assumed
// the package absent failed on exactly the machines this product is installed
// on.
type GuestImageSearch struct {
	// Name is the image's filename for this architecture.
	Name string

	// Named is an image named outright — GuestImageEnv on the real machine.
	Named string

	// Packaged is the directory the .deb puts the image in.
	Packaged string

	// Beside is the directory the node binary lives in. Empty is "unknown".
	Beside string

	// Dev is the development tree's image, or empty outside a checkout.
	Dev string
}

// Locate is LocateGuestImage over the places given, in the order given.
func (s GuestImageSearch) Locate() (string, error) {
	if s.Named != "" {
		if _, err := os.Stat(s.Named); err != nil {
			return "", fmt.Errorf("cannot access %s=%s: %w", GuestImageEnv, s.Named, err)
		}
		return s.Named, nil
	}

	tried := []string{filepath.Join(s.Packaged, s.Name)}
	if s.Beside != "" {
		tried = append(tried, filepath.Join(s.Beside, s.Name))
	}
	if s.Dev != "" {
		tried = append(tried, s.Dev)
	}

	for _, path := range tried {
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}

	return "", fmt.Errorf(
		"the guest filesystem image %s is not on this machine: looked at %s."+
			" It is built by packaging/guest-image.sh and carried by the node's package;"+
			" run `make guest-image`, or set %s to one",
		s.Name, strings.Join(tried, ", "), GuestImageEnv,
	)
}

// executableDir is the directory this binary actually lives in, with symlinks
// resolved, or empty when it cannot be determined. The same resolution
// setup.LocateRuntime does, and for the same Homebrew-shaped reason.
func executableDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe)
}

// devTreeImage is where `make guest-image` leaves the image in a checkout, or
// empty when the working directory is not inside one.
func devTreeImage(name string) string {
	root := repoRoot()
	if root == "" {
		return ""
	}
	return filepath.Join(root, "dist", "guest-image", name)
}

// repoRoot is the checkout the working directory is inside, or empty when it is
// not inside one: the nearest ancestor holding a go.mod. Walked rather than
// assumed, because `go test` runs in the package's own directory and a path
// relative to the working directory would only ever be right for one caller.
func repoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}
