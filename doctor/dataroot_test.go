package doctor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func TestTheDefaultDataDirectoryIsCreatedUnderTheNodesHome(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})

	got := result(t, f.check(), "node.config.data-dir")
	wantStatus(t, got, doctor.Pass)
	want := filepath.Join(f.home, ".distributed", "data")
	if !strings.Contains(got.Observed, want) || !strings.Contains(got.Observed, "which the node creates under "+f.home) {
		t.Errorf("observed %q, want the default %s, created under %s", got.Observed, want, f.home)
	}
}

func TestAConfiguredDataDirectoryThatExistsPasses(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "mnt", "sandboxes")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home, setup.DataDirEnv: dir})

	got := result(t, f.check(), "node.config.data-dir")
	wantStatus(t, got, doctor.Pass)
	if got.Observed != "Sandbox data goes in "+dir+"." {
		t.Errorf("observed %q", got.Observed)
	}
}

func TestARelativeDataDirectoryFails(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home, setup.DataDirEnv: "sandboxes"})

	got := result(t, f.check(), "node.config.data-dir")
	wantStatus(t, got, doctor.Fail)
	if !strings.Contains(got.Observed, setup.DataDirEnv) || !strings.Contains(got.Observed, "absolute") {
		t.Errorf("observed %q, want the requirement stated", got.Observed)
	}
}

// A configured data directory must exist: the node does not start without it,
// and the doctor says which one.
func TestAConfiguredDataDirectoryThatIsNotThereFails(t *testing.T) {
	for name, parent := range map[string]func(f *fixture) string{
		"missing": func(f *fixture) string { return filepath.Join(f.root, "mnt") },
		"under a file": func(f *fixture) string {
			file := filepath.Join(f.root, "mnt")
			f.write(file, "not a directory\n")
			return file
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			dir := filepath.Join(parent(f), "sandboxes")
			node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home, setup.DataDirEnv: dir})

			got := result(t, f.check(), "node.config.data-dir")
			wantStatus(t, got, doctor.Fail)
			if !strings.Contains(got.Observed, dir) || !strings.Contains(got.Observed, "does not exist") || !strings.Contains(got.Observed, "will not start") {
				t.Errorf("observed %q, want the missing directory named", got.Observed)
			}
			if got.Repair == nil || !strings.HasPrefix(got.Repair.Command, "Create "+dir) || got.Repair.Apply != nil {
				t.Errorf("repair = %+v, want the directory named, reported only", got.Repair)
			}
		})
	}
}

func TestADataDirectoryTheNodeCannotWriteFails(t *testing.T) {
	f := newFixture(t)
	locked := filepath.Join(f.root, "mnt")
	if err := os.Mkdir(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home, setup.DataDirEnv: locked})

	got := result(t, f.check(), "node.config.data-dir")
	wantStatus(t, got, doctor.Fail)
	if !strings.Contains(got.Observed, "cannot write "+locked) {
		t.Errorf("observed %q, want the unwritable directory named", got.Observed)
	}
}

// The runtime's sockets live under the data directory; one too long for
// sun_path stops a sandbox-capable node, and the doctor names the limit. A
// warning: a node without sandbox support starts with it.
func TestADataDirectoryTooLongForTheRuntimesSocketsWarns(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "mnt", strings.Repeat("d", 50))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home, setup.DataDirEnv: dir})

	got := result(t, f.check(), "node.config.data-dir")
	wantStatus(t, got, doctor.Warn)
	// What the machine sees: /mnt/<50 bytes>, 55 bytes, whose longest socket is 115.
	for _, want := range []string{"115 bytes", "shorter than 108 bytes", "at most 47 bytes"} {
		if !strings.Contains(got.Observed, want) {
			t.Errorf("observed %q, want %q", got.Observed, want)
		}
	}
}

func TestAnMSBHomeSettingIsReportedAsIgnored(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home, setup.RuntimeHomeEnv: "/srv/msb"})

	got := result(t, f.check(), "node.config.msb-home")
	wantStatus(t, got, doctor.Warn)
	if !strings.Contains(got.Observed, "MSB_HOME=/srv/msb") || got.Repair == nil || !strings.Contains(got.Repair.What, setup.DataDirEnv) {
		t.Errorf("finding = %+v", got)
	}
}

// The system unit mounts everything but its home read-only; a data directory
// elsewhere needs a drop-in naming it in ReadWritePaths=.
func TestASystemDataDirectoryOutsideTheUnitsHomeNeedsADropIn(t *testing.T) {
	f := newFixture(t)
	root := 0
	f.uid = &root
	dir := filepath.Join(f.root, "mnt", "sandboxes")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	node(f, setup.System, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home, setup.DataDirEnv: dir})

	got := result(t, f.check(), "node.config.data-dir")
	wantStatus(t, got, doctor.Fail)
	if !strings.Contains(got.Observed, "no drop-in names it") || got.Repair == nil || !strings.Contains(got.Repair.Command, "systemctl edit") {
		t.Fatalf("finding = %+v", got)
	}

	f.write(filepath.Join(f.root, "etc", "systemd", "system", "distributed-node.service.d", "data.conf"),
		"[Service]\nReadWritePaths=-"+filepath.Dir(dir)+"\n")
	got = result(t, f.check(), "node.config.data-dir")
	if strings.Contains(got.Observed, "no drop-in names it") {
		t.Fatalf("a drop-in naming the directory's parent still reported: %+v", got)
	}
}

func TestTheDefaultSystemDataDirectoryIsInsideTheUnitsHome(t *testing.T) {
	f := newFixture(t)
	root := 0
	f.uid = &root
	node(f, setup.System, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})

	if got := result(t, f.check(), "node.config.data-dir"); strings.Contains(got.Observed, "no drop-in names it") {
		t.Fatalf("the default system data directory was reported: %+v", got)
	}
}

// ProtectHome=true hides /home, /root and /run/user from the system unit, and a
// ReadWritePaths= drop-in does not bring them back.
func TestASystemDataDirectoryUnderAHiddenHomeFails(t *testing.T) {
	f := newFixture(t)
	root := 0
	f.uid = &root
	dir := filepath.Join(f.root, "home", "op", "sandboxes")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(f.root, "etc", "systemd", "system", "distributed-node.service.d", "data.conf"),
		"[Service]\nReadWritePaths="+dir+"\n")
	node(f, setup.System, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home, setup.DataDirEnv: dir})

	got := result(t, f.check(), "node.config.data-dir")
	wantStatus(t, got, doctor.Fail)
	if !strings.Contains(got.Observed, "hides /home") || !strings.Contains(got.Observed, "ProtectHome") {
		t.Fatalf("finding = %+v", got)
	}
}
