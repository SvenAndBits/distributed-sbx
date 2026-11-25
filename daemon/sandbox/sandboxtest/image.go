package sandboxtest

import (
	"fmt"
	"os"
)

// guestImageEnv is vm.GuestImageEnv, spelled out rather than imported: the vm
// package's own tests call Require, and a test in package vm cannot import a
// package that imports vm. TestTheGuestImageVariableIsTheNodes holds the two
// together.
const guestImageEnv = "DISTRIBUTED_GUEST_IMAGE"

// UseGuestImage is the raw /opt/distributed guest filesystem image the real-VM
// suites mount, or says why this process must not boot one.
//
// The image has to be named outright. `vm.LocateGuestImage` prefers the
// packaged image under /usr/lib/distributed to the development tree's, which is
// right for a node an operator installed and wrong for a test run: on a machine
// with the node's package installed an unset variable means every suite here
// boots whichever guest binary that release shipped and proves the release
// instead of the tree. So the suites name the image the tree just built, and
// this refuses when nothing named it. That a named path is what the manager
// then mounts is vm.TestLocateGuestImagePrefersTheNamedPath's to hold.
//
// An error and not a t.Fatal, for the same reason UseRuntime returns one:
// Require reports it, once per process, to every test that asks.
func UseGuestImage() (string, error) {
	named := os.Getenv(guestImageEnv)
	if named == "" {
		return "", fmt.Errorf(
			"%s is unset: set it to the image this tree built (dist/guest-image/, from `make guest-image`),"+
				" because unset an installed package's image would be booted"+
				" and this suite would prove that release instead of this tree."+
				" The sandbox make targets set it",
			guestImageEnv,
		)
	}
	if _, err := os.Stat(named); err != nil {
		return "", fmt.Errorf("%s names %s, and it is not there: %w — run `make guest-image`", guestImageEnv, named, err)
	}

	return named, nil
}
