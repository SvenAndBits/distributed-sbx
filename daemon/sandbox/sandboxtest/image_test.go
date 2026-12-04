package sandboxtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
)

// TestTheGuestImageVariableIsTheNodes: the variable the suites are told to set
// is the one the manager reads, so naming an image here names what boots.
func TestTheGuestImageVariableIsTheNodes(t *testing.T) {
	if guestImageEnv != vm.GuestImageEnv {
		t.Errorf("sandboxtest reads %s, the manager %s", guestImageEnv, vm.GuestImageEnv)
	}
}

// The refusal is the whole point of the helper, so it is proven here rather
// than only on a machine with a hypervisor: these run in `make ci`, untagged,
// against no VM at all.

// TestAnUnnamedGuestImageIsRefused is the case the sandbox suites exist to
// avoid — a run on a machine with the node's package installed, discovering
// that package's image and proving the release instead of the tree.
func TestAnUnnamedGuestImageIsRefused(t *testing.T) {
	t.Setenv(guestImageEnv, "")

	if _, err := UseGuestImage(); err == nil {
		t.Fatal("UseGuestImage accepted a run that named no image")
	} else if !strings.Contains(err.Error(), guestImageEnv) {
		t.Errorf("the refusal does not name %s: %v", guestImageEnv, err)
	}
}

// TestTheNamedGuestImageIsWhatComesBack is the accepting half: the file named
// is the file handed to the manager, so a suite mounts what it asked for.
func TestTheNamedGuestImageIsWhatComesBack(t *testing.T) {
	named := filepath.Join(t.TempDir(), vm.GuestImageName("amd64"))
	if err := os.WriteFile(named, []byte("not really an ext4 image"), 0o600); err != nil {
		t.Fatalf("writing the stand-in image: %v", err)
	}
	t.Setenv(guestImageEnv, named)

	image, err := UseGuestImage()
	if err != nil {
		t.Fatalf("UseGuestImage: %v", err)
	}
	if image != named {
		t.Errorf("UseGuestImage = %s, want the named %s", image, named)
	}
}

// TestAnImageThatIsNotThereIsRefused: a named path nobody built is an error and
// not a reason to fall back to a packaged image.
func TestAnImageThatIsNotThereIsRefused(t *testing.T) {
	absent := filepath.Join(t.TempDir(), vm.GuestImageName("amd64"))
	t.Setenv(guestImageEnv, absent)

	if _, err := UseGuestImage(); err == nil {
		t.Fatalf("UseGuestImage accepted %s, which is not there", absent)
	}
}
