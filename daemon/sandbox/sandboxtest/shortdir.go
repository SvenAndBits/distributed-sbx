package sandboxtest

import (
	"os"
	"testing"
)

// shortTempBase is where ShortDir makes its directories. Not os.TempDir: on
// macOS that is a per-user path of about 50 bytes under /var/folders, which
// leaves no room for the runtime's sockets under a data root. /tmp is on
// both platforms the runtime supports.
const shortTempBase = "/tmp"

// ShortDir is a private temporary directory short enough to hold a data root:
// t.TempDir's path carries the test's name, and the runtime's socket paths
// under the root must fit sun_path (setup.DataRoot.CheckSocketPaths).
func ShortDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp(shortTempBase, "dr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}
