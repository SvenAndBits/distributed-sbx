package doctor_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Carrying an update out, against the fixture's machine.
//
// The release's files are published by the test on the fixture's loopback
// GitHub, and the update downloads them from there into the directory it is
// told to use. Every test ends by asking what the machine was told to run and
// in what order, because an update is a sequence and the sequence is the
// contract.

// staged publishes a release's files, with a SHA256SUMS that names them the
// way the release writes it — `./name` — and answers with an empty directory
// for the update to download into.
func staged(t *testing.T, f *fixture, tag string, names ...string) string {
	t.Helper()

	published := t.TempDir()

	var sums strings.Builder
	for _, name := range names {
		content := []byte("package " + name)
		if err := os.WriteFile(filepath.Join(published, name), content, 0o644); err != nil {
			t.Fatalf("publish %s: %v", name, err)
		}
		digest := sha256.Sum256(content)
		fmt.Fprintf(&sums, "%s  ./%s\n", hex.EncodeToString(digest[:]), name)
	}
	if err := os.WriteFile(filepath.Join(published, "SHA256SUMS"), []byte(sums.String()), 0o644); err != nil {
		t.Fatalf("publish the checksums: %v", err)
	}
	f.publishes(tag, published)

	return t.TempDir()
}

// packageSize is the size of a package staged publishes, which is what the
// recorded release says of it: a download is refused past the size GitHub gave.
func packageSize(name string) int64 {
	return int64(len("package " + name))
}

// downloadedLine is what an update reports of a download from the fixture's
// server, which it names because it is not GitHub.
func downloadedLine(f *fixture, packages string) string {
	return "downloaded " + packages + " from " + f.github.url + ", checked against SHA256SUMS"
}

// republish replaces one published file of a release, after staged computed
// the checksums: the file GitHub serves is then not the one SHA256SUMS names.
func republish(t *testing.T, f *fixture, tag, name string, content []byte) {
	t.Helper()

	f.github.mu.Lock()
	dir := f.github.published[tag]
	f.github.mu.Unlock()

	if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
		t.Fatalf("republish %s: %v", name, err)
	}
}

// aptInstall is the command line a .deb in the staging directory is installed
// with, as the operator with sudo.
func aptInstall(dir, name string) string {
	return "sudo -n apt-get install -y -o Dpkg::Options::=--force-confold " + filepath.Join(dir, name)
}

// updated carries the fixture's plan out and answers with what happened.
func updated(t *testing.T, f *fixture, options doctor.UpdateOptions) (doctor.Updated, error) {
	t.Helper()

	installations, err := doctor.Discover(t.Context(), f.machine())
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	target, err := doctor.ResolveRelease(t.Context(), f.machine(), "")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	plan := doctor.PlanUpdate(f.machine(), installations, target, nil)
	if !plan.Changes() {
		t.Fatalf("the plan changes nothing, so there is nothing to carry out: %+v", plan.Steps)
	}

	return doctor.Update(t.Context(), f.machine(), installations, plan, options)
}

// done is what happened to one component — the last thing reported of it —
// failing the test when it was not in the run at all.
func done(t *testing.T, u doctor.Updated, component doctor.Component) doctor.Done {
	t.Helper()

	all := doneTo(u, component)
	if len(all) == 0 {
		t.Fatalf("%s was not in the update at all: %+v", component, u.Done)
	}

	return all[len(all)-1]
}

// doneTo is everything reported of one component, in order.
func doneTo(u doctor.Updated, component doctor.Component) []doctor.Done {
	var all []doctor.Done
	for _, d := range u.Done {
		if d.Component == component {
			all = append(all, d)
		}
	}

	return all
}

// backedUp is what the update said about the hub's database, which it says
// before the hub itself moves.
func backedUp(t *testing.T, u doctor.Updated) doctor.Done {
	t.Helper()

	all := doneTo(u, doctor.Hubd)
	if len(all) < 2 {
		t.Fatalf("the hub's database was not reported before the hub: %+v", u.Done)
	}

	return all[0]
}

// userNode is a .deb node running as the operator, answering on its socket,
// which is the recommended installation and the one an update has the most
// to do to.
func userNode(t *testing.T, f *fixture, version string) {
	t.Helper()

	path := f.installs(setup.Node, version)
	f.says("dpkg -S "+path, "distributed-node: "+path)
	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.unit(setup.Node, scope)
		f.turnedOn(setup.Node, scope, scope == setup.User)
		f.turnedOn(setup.Hub, scope, false)
	}
	f.env(setup.Node, setup.User, map[string]string{
		"DISTRIBUTED_PROJECT_DIR": f.home,
		"DISTRIBUTED_ADDR":        "127.0.0.1:29777",
	})
	serves(t, f, diag.Report{
		NodeID: "nod_abc", Version: version, StartedAt: time.Now(),
		Listener: "127.0.0.1:29777", Hub: "wss://hub.example/enroll",
		Connection: hublink.Connection{Connected: true, Since: time.Now(), Attempts: 1},
	})
}

func yes(doctor.Plan) bool { return true }

// The order is the contract: every file verified, then apt through sudo, then
// the user manager told about the new unit and the daemon restarted through
// it — never through sudo, which would restart root's.
func TestADebNodeIsMovedThroughAptAndRestarted(t *testing.T) {
	f := newFixture(t)
	userNode(t, f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")
	dir := staged(t, f, "v7.2.0", "distributed-node_7.2.0_amd64.deb")
	f.says(aptInstall(dir, "distributed-node_7.2.0_amd64.deb"), "")
	f.says("systemctl --user daemon-reload", "")
	f.says("systemctl --user restart distributed-node", "")

	var told []doctor.Done
	u, err := updated(t, f, doctor.UpdateOptions{
		Confirm: yes, Staging: dir, Progress: func(d doctor.Done) { told = append(told, d) },
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	// Said as it happened, and nothing but: the download, then the node.
	wantDone := []doctor.Done{
		{Did: doctor.Applied, Why: downloadedLine(f, "1 package")},
		{Component: doctor.Node, Did: doctor.Applied, Why: "7.2.0"},
	}
	if !slices.Equal(u.Done, wantDone) || !slices.Equal(told, wantDone) {
		t.Errorf("done %+v, told %+v, want %+v", u.Done, told, wantDone)
	}
	want := []string{
		aptInstall(dir, "distributed-node_7.2.0_amd64.deb"),
		"systemctl --user daemon-reload",
		"systemctl --user restart distributed-node",
	}
	if got := f.askedOf(want...); !slices.Equal(got, want) {
		t.Errorf("the machine was told, in order:\n  %v\nwant:\n  %v", got, want)
	}
	for _, line := range f.asked {
		if strings.HasPrefix(line, "sudo ") && strings.Contains(line, "systemctl") {
			t.Errorf("the operator's own unit was reached through sudo: %s", line)
		}
	}
	if u.Staging != "" {
		t.Errorf("a run that went through kept its files: %s", u.Staging)
	}
	if len(u.After.Results) == 0 {
		t.Error("no check ran afterwards, so there is nothing to conclude from")
	}
}

// A file that does not match the release's own word for it is never installed,
// and neither is anything else in the same plan — the machine is either moved
// or not.
func TestNothingIsInstalledWhenAnyFileFailsItsChecksum(t *testing.T) {
	f := newFixture(t)
	userNode(t, f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")
	dir := staged(t, f, "v7.2.0", "distributed-node_7.2.0_amd64.deb")
	republish(t, f, "v7.2.0", "distributed-node_7.2.0_amd64.deb", []byte("not the package"))

	_, err := updated(t, f, doctor.UpdateOptions{Confirm: yes, Staging: dir})
	if err == nil || !strings.Contains(err.Error(), "does not match SHA256SUMS") {
		t.Fatalf("a corrupt download was not refused by name: %v", err)
	}
	for _, line := range f.asked {
		if strings.Contains(line, "apt-get") || strings.Contains(line, "restart") {
			t.Errorf("something was installed after a checksum failed: %s", line)
		}
	}
}

// A file the release does not carry fails the update before anything is
// installed, names the file and GitHub's status, and leaves no directory
// behind that this run made.
func TestAFileTheReleaseDoesNotCarryFailsTheUpdate(t *testing.T) {
	f := newFixture(t)
	userNode(t, f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")
	// Published without the package the plan names.
	_ = staged(t, f, "v7.2.0")

	// A temporary directory of this test's own, so the directory the update
	// makes to download into is the only thing that could be left in it.
	temporary := t.TempDir()
	t.Setenv("TMPDIR", temporary)

	_, err := updated(t, f, doctor.UpdateOptions{Confirm: yes})
	if err == nil || !strings.Contains(err.Error(), "download distributed-node_7.2.0_amd64.deb from v7.2.0") ||
		!strings.Contains(err.Error(), "404") {
		t.Fatalf("a missing file was not refused by name and status: %v", err)
	}
	for _, line := range f.asked {
		if strings.Contains(line, "apt-get") || strings.Contains(line, "restart") {
			t.Errorf("something was installed after a download failed: %s", line)
		}
	}

	left, err := os.ReadDir(temporary)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("a failed download left %d entries behind, the first %s", len(left), left[0].Name())
	}
}

// A file GitHub serves longer than the size it gave for it is refused while
// it downloads, before its checksum is read.
func TestAFileLongerThanItsSizeIsRefused(t *testing.T) {
	f := newFixture(t)
	userNode(t, f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")
	dir := staged(t, f, "v7.2.0", "distributed-node_7.2.0_amd64.deb")
	longer := strings.Repeat("x", int(packageSize("distributed-node_7.2.0_amd64.deb"))+1)
	republish(t, f, "v7.2.0", "distributed-node_7.2.0_amd64.deb", []byte(longer))

	_, err := updated(t, f, doctor.UpdateOptions{Confirm: yes, Staging: dir})
	if err == nil || !strings.Contains(err.Error(), "more than the 40 bytes expected") {
		t.Fatalf("a file longer than its size was not refused: %v", err)
	}
}

// A plan step whose file is named as a path is refused before any request:
// the name becomes a file in the staging directory.
func TestAnAssetNamedAsAPathIsRefused(t *testing.T) {
	for _, name := range []string{"../distributed-node.deb", "sub/distributed-node.deb", "/etc/distributed-node.deb", ".."} {
		f := newFixture(t)
		plan := doctor.Plan{Release: "v7.2.0", Steps: []doctor.Step{
			{Component: doctor.Node, Owner: doctor.Deb, Changes: true, Asset: name},
		}}

		_, err := doctor.Update(t.Context(), f.machine(), nil, plan, doctor.UpdateOptions{Confirm: yes, Staging: t.TempDir()})
		if err == nil || !strings.Contains(err.Error(), "is not a file name") {
			t.Errorf("the asset %q was not refused: %v", name, err)
		}
		if got := f.requested(); len(got) != 0 {
			t.Errorf("the asset %q was asked for: %v", name, got)
		}
	}
}

func TestAFileTheChecksumsDoNotNameIsRefused(t *testing.T) {
	f := newFixture(t)
	userNode(t, f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")
	dir := staged(t, f, "v7.2.0", "distributed-node_7.2.0_amd64.deb")
	republish(t, f, "v7.2.0", "SHA256SUMS", nil)

	_, err := updated(t, f, doctor.UpdateOptions{Confirm: yes, Staging: dir})
	if err == nil || !strings.Contains(err.Error(), "has no entry for") {
		t.Fatalf("a file the checksums do not name was not refused: %v", err)
	}
}

// Nobody there is a no, and so is a no. A run under cron with no terminal must
// not end every terminal on the machine on the strength of nobody having said
// otherwise; it checks the machine and reports it, as fix does.
func TestAnUpdateNobodyAgreedToChangesNothing(t *testing.T) {
	for name, confirm := range map[string]func(doctor.Plan) bool{
		"nobody": nil,
		"no":     func(doctor.Plan) bool { return false },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			userNode(t, f, "7.1.0")
			release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")

			u, err := updated(t, f, doctor.UpdateOptions{Confirm: confirm})
			if err != nil {
				t.Fatalf("update: %v", err)
			}
			if len(u.Done) != 0 {
				t.Errorf("something was done: %+v", u.Done)
			}
			if len(u.After.Results) == 0 {
				t.Error("no check ran, so there is nothing to report")
			}
			if f.downloaded() {
				t.Errorf("something was fetched without a yes: %v", f.requested())
			}
			for _, line := range f.asked {
				if strings.Contains(line, "apt-get") {
					t.Errorf("something was installed without a yes: %s", line)
				}
			}
		})
	}
}

// With a terminal, sudo is told why before it asks, and asking is its own step:
// the install then runs on the credential just cached, as in every other test.
func TestWithATerminalSudoSaysWhyItIsAsking(t *testing.T) {
	f := newFixture(t)
	f.terminal = true
	userNode(t, f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")
	dir := staged(t, f, "v7.2.0", "distributed-node_7.2.0_amd64.deb")
	asking := "sudo -v -p distributed-doctor needs root to install distributed-node_7.2.0_amd64.deb.\n" +
		"[sudo] password for %p: "
	f.says(asking, "")
	f.says(aptInstall(dir, "distributed-node_7.2.0_amd64.deb"), "")
	f.says("systemctl --user daemon-reload", "")
	f.says("systemctl --user restart distributed-node", "")

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes, Staging: dir})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if d := done(t, u, doctor.Node); d.Did != doctor.Applied || !f.ran(asking) ||
		!f.ran(aptInstall(dir, "distributed-node_7.2.0_amd64.deb")) {
		t.Errorf("sudo was not asked with the reason: %s %s\n%v", d.Did, d.Why, f.asked)
	}
}

// The doctor moves first and hands over: the rest of the plan is the new
// doctor's to carry out, so this one stops with the node untouched.
func TestTheDoctorMovesFirstAndHandsOver(t *testing.T) {
	f := newFixture(t)
	userNode(t, f, "7.1.0")
	self := f.installs(setup.Daemon{Unit: "distributed-doctor"}, "7.1.0")
	f.says("dpkg -S "+self, "distributed-doctor: "+self)
	release(t, f, "7.2.0", "distributed-doctor_7.2.0_amd64.deb", "distributed-node_7.2.0_amd64.deb")
	dir := staged(t, f, "v7.2.0", "distributed-doctor_7.2.0_amd64.deb", "distributed-node_7.2.0_amd64.deb")
	f.says(aptInstall(dir, "distributed-doctor_7.2.0_amd64.deb"), "")
	f.effect(aptInstall(dir, "distributed-doctor_7.2.0_amd64.deb"), func() { f.says(self+" --version", "7.2.0") })

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes, Staging: dir})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	if u.Handoff != self {
		t.Errorf("the update did not hand over to %s: %q", self, u.Handoff)
	}
	if d := done(t, u, doctor.Doctor); d.Did != doctor.Applied || !strings.Contains(d.Why, "7.2.0") {
		t.Errorf("the doctor's own move: %s %s", d.Did, d.Why)
	}
	for _, d := range u.Done {
		if d.Component == doctor.Node {
			t.Errorf("the node was touched by the doctor that handed over: %+v", d)
		}
	}
	if f.ran(aptInstall(dir, "distributed-node_7.2.0_amd64.deb")) {
		t.Error("the old doctor installed the node instead of leaving it to the new one")
	}
}

// A doctor that apt installed and that still says the old version is not
// handed over to — that would hand over forever — and the rest of the plan is
// carried out by this one.
func TestADoctorThatDidNotChangeCarriesOnItself(t *testing.T) {
	f := newFixture(t)
	userNode(t, f, "7.1.0")
	self := f.installs(setup.Daemon{Unit: "distributed-doctor"}, "7.1.0")
	f.says("dpkg -S "+self, "distributed-doctor: "+self)
	release(t, f, "7.2.0", "distributed-doctor_7.2.0_amd64.deb", "distributed-node_7.2.0_amd64.deb")
	dir := staged(t, f, "v7.2.0", "distributed-doctor_7.2.0_amd64.deb", "distributed-node_7.2.0_amd64.deb")
	f.says(aptInstall(dir, "distributed-doctor_7.2.0_amd64.deb"), "")
	f.says(aptInstall(dir, "distributed-node_7.2.0_amd64.deb"), "")
	f.says("systemctl --user daemon-reload", "")
	f.says("systemctl --user restart distributed-node", "")

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes, Staging: dir})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	if u.Handoff != "" {
		t.Errorf("handed over to a doctor that did not change: %s", u.Handoff)
	}
	if d := done(t, u, doctor.Doctor); d.Did != doctor.Failed || !strings.Contains(d.Why, "still reports version 7.1.0") || !strings.Contains(d.Why, "continuing the v7.2.0 update with the current doctor") {
		t.Errorf("a doctor that did not change is not a failure by name: %s %s", d.Did, d.Why)
	}
	if d := done(t, u, doctor.Node); d.Did != doctor.Applied {
		t.Errorf("the node was not moved by the doctor that stayed: %s %s", d.Did, d.Why)
	}
	// A failure keeps the files, and says where.
	if u.Staging != dir {
		t.Errorf("the files were not kept after a step failed: %q", u.Staging)
	}
}

// debHub is a .deb hub running as the operator at a version, keeping its
// database at the path given.
func debHub(f *fixture, version, db string) {
	hub(f, db)
	bin := filepath.Join(f.root, "usr", "bin", "distributed-hubd")
	f.says("dpkg -S "+bin, "distributed-hubd: "+bin)
	f.says(bin+" --version", version)
	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.turnedOn(setup.Node, scope, false)
	}
}

// The hub's database is copied aside before the hub is installed, every time
// the hub moves — including when the file is already at the schema this
// doctor knows, because this doctor may not be the one the release shipped,
// and whether the new hubd migrates is the new hubd's to know.
func TestTheDatabaseIsBackedUpBeforeTheHubMoves(t *testing.T) {
	for name, schema := range map[string]int{"behind": store.SchemaVersion() - 1, "current": store.SchemaVersion()} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.root, "hub.db")
			debHub(f, "7.1.0", path)
			database(t, path, schema)
			release(t, f, "7.2.0", "distributed-hubd_7.2.0_amd64.deb")
			dir := staged(t, f, "v7.2.0", "distributed-hubd_7.2.0_amd64.deb")
			install := aptInstall(dir, "distributed-hubd_7.2.0_amd64.deb")
			f.says(install, "")
			f.says("systemctl --user daemon-reload", "")
			f.says("systemctl --user restart distributed-hubd", "")

			backup := path + ".before-7.2.0"
			f.effect(install, func() {
				if _, err := os.Stat(backup); err != nil {
					t.Errorf("the hub was installed before its database was backed up: %v", err)
				}
			})

			u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes, Staging: dir})
			if err != nil {
				t.Fatalf("update: %v", err)
			}
			if d := backedUp(t, u); d.Did != doctor.Applied || d.Why != "database backed up to "+backup {
				t.Fatalf("the hub's move does not say where the backup went: %s %s", d.Did, d.Why)
			}
			if d := done(t, u, doctor.Hubd); d.Did != doctor.Applied || d.Why != "7.2.0" {
				t.Fatalf("the hub was not moved and restarted: %s %s", d.Did, d.Why)
			}
			if version := schemaOf(t, backup); version != schema {
				t.Errorf("the backup is at schema %d, want %d", version, schema)
			}

			// Again, with the backup already there from this run: it is kept,
			// never written over, and the move goes through saying so.
			again, err := updated(t, f, doctor.UpdateOptions{Confirm: yes, Staging: dir})
			if err != nil {
				t.Fatalf("update again: %v", err)
			}
			if d := backedUp(t, again); d.Did != doctor.Applied || !strings.Contains(d.Why, "earlier attempt is kept") {
				t.Errorf("an earlier attempt's backup was not kept by name: %s %s", d.Did, d.Why)
			}
		})
	}
}

// A hub that has never started has no database, and the move says so rather
// than saying it backed something up.
func TestAHubWithNoDatabaseYetHasNothingToBackUp(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "hub.db")
	debHub(f, "7.1.0", path)
	release(t, f, "7.2.0", "distributed-hubd_7.2.0_amd64.deb")
	dir := staged(t, f, "v7.2.0", "distributed-hubd_7.2.0_amd64.deb")
	f.says(aptInstall(dir, "distributed-hubd_7.2.0_amd64.deb"), "")
	f.says("systemctl --user daemon-reload", "")
	f.says("systemctl --user restart distributed-hubd", "")

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes, Staging: dir})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if d := backedUp(t, u); d.Did != doctor.Applied || !strings.Contains(d.Why, "no database yet") {
		t.Errorf("a hub with no database is not said to have none: %s %s", d.Did, d.Why)
	}
	if exists, _ := filepath.Glob(path + ".before-*"); len(exists) != 0 {
		t.Errorf("a backup was written of a database that is not there: %v", exists)
	}
}

// A protected system database is the sudo helper's to inspect, including the
// missing-file and retry checks. If sudo refuses, no hub package or unit moves.
func TestSystemHubBackupPrivilegeFailureStopsOnlyTheHub(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "protected", "hub.db")
	debHub(f, "7.1.0", path)
	f.turnedOn(setup.Hub, setup.User, false)
	f.turnedOn(setup.Hub, setup.System, true)
	f.env(setup.Hub, setup.System, map[string]string{
		"DISTRIBUTED_ADDR":       hello(t, "7.1.0"),
		"DISTRIBUTED_DB":         path,
		"DISTRIBUTED_ORIGINS":    "https://app.example",
		"DISTRIBUTED_PUBLIC_URL": "https://hub.example",
	})
	userNode(t, f, "7.1.0")
	// userNode leaves the hub off; restore the system hub for this mixed-scope
	// installation, the reason update itself must remain unprivileged.
	f.turnedOn(setup.Hub, setup.System, true)
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb", "distributed-hubd_7.2.0_amd64.deb")
	dir := staged(t, f, "v7.2.0", "distributed-node_7.2.0_amd64.deb", "distributed-hubd_7.2.0_amd64.deb")
	f.says(aptInstall(dir, "distributed-node_7.2.0_amd64.deb"), "")
	f.says("systemctl --user daemon-reload", "")
	f.says("systemctl --user restart distributed-node", "")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := "sudo -n " + self + " backup-hub-database -- " + path + " v7.2.0"
	f.fails(helper, "sudo: permission denied")
	// The checks afterwards read the system hub as root; what they find there
	// is not this test's subject.
	f.says("sudo -n "+self+" check-system --json", "{}")

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes, Staging: dir})
	if err != nil {
		t.Fatal(err)
	}
	if d := done(t, u, doctor.Hubd); d.Did != doctor.Failed || !strings.Contains(d.Why, "sudo: permission denied") {
		t.Fatalf("system database was not delegated before inspecting the missing source: %+v", d)
	}
	if !f.ran(helper) {
		t.Fatal("the running executable was not invoked through sudo")
	}
	if f.ran(aptInstall(dir, "distributed-hubd_7.2.0_amd64.deb")) || f.ran("sudo -n systemctl restart distributed-hubd") {
		t.Fatal("the hub moved without a backup")
	}
	if d := done(t, u, doctor.Node); d.Did != doctor.Applied {
		t.Fatalf("the user-scope node was not updated: %+v", d)
	}
	if u.Staging != dir {
		t.Fatalf("failed update discarded its packages: %q", u.Staging)
	}
}

// A daemon nothing runs is installed and left that way: starting a unit the
// operator never turned on is the decision the packages leave to them.
func TestADaemonNothingRunsIsNotStarted(t *testing.T) {
	f := newFixture(t)
	debNode(f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")
	dir := staged(t, f, "v7.2.0", "distributed-node_7.2.0_amd64.deb")
	f.says(aptInstall(dir, "distributed-node_7.2.0_amd64.deb"), "")

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes, Staging: dir})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if d := done(t, u, doctor.Node); d.Did != doctor.Applied || !strings.Contains(d.Why, "left stopped") {
		t.Errorf("the node was not installed, or the report does not say it was left alone: %s %s", d.Did, d.Why)
	}
	for _, line := range f.asked {
		if strings.Contains(line, "restart") || strings.Contains(line, " start ") {
			t.Errorf("a daemon nothing runs was started: %s", line)
		}
	}
}

// apt failing is one step failing, by name, with the verified file kept for
// the operator; the rest of the plan is not attempted against it.
func TestAptFailingIsTheStepFailing(t *testing.T) {
	f := newFixture(t)
	userNode(t, f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")
	dir := staged(t, f, "v7.2.0", "distributed-node_7.2.0_amd64.deb")
	f.fails(aptInstall(dir, "distributed-node_7.2.0_amd64.deb"), "E: Unable to lock the administration directory")

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes, Staging: dir})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	d := done(t, u, doctor.Node)
	if d.Did != doctor.Failed || !strings.Contains(d.Why, "Unable to lock") ||
		!strings.Contains(d.Why, filepath.Join(dir, "distributed-node_7.2.0_amd64.deb")) {
		t.Errorf("apt's own words and the file's place are not in the failure: %s %s", d.Did, d.Why)
	}
	if f.ran("systemctl --user restart distributed-node") {
		t.Error("the node was restarted after its package failed to install")
	}
	if u.Staging != dir {
		t.Errorf("the files were not kept: %q", u.Staging)
	}
}

// On a machine with no units the daemon is a Homebrew service, moved through
// brew and restarted through brew — and only if it was running.
func TestAFormulaIsMovedThroughBrew(t *testing.T) {
	f := newFixture(t)
	f.machineGOOS, f.machineArch = "darwin", "arm64"
	// Homebrew exposes a stable bin symlink to its versioned Cellar binary.
	prefix := filepath.Join(f.root, "opt", "homebrew")
	target := filepath.Join(prefix, "Cellar", "distributed-node", "7.1.0", "bin", "distributed-node")
	f.write(target, "#!/bin/sh\n")
	path := filepath.Join(prefix, "bin", "distributed-node")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../Cellar/distributed-node/7.1.0/bin/distributed-node", path); err != nil {
		t.Fatal(err)
	}
	f.onPath = map[string]string{"distributed-node": path}
	f.says(path+" --version", "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_darwin_arm64.tar.gz")
	f.says("brew trust svenandbits/distributed-sbx", "")
	f.says("brew upgrade distributed-node", "")
	f.says("brew services info distributed-node --json", `[{"name":"distributed-node","running":true}]`)
	f.says("brew services restart distributed-node", "")

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if d := done(t, u, doctor.Node); d.Did != doctor.Applied {
		t.Errorf("the formula was not moved: %s %s", d.Did, d.Why)
	}
	want := []string{"brew upgrade distributed-node", "brew services info distributed-node --json", "brew services restart distributed-node"}
	if got := f.askedOf(want...); !slices.Equal(got, want) {
		t.Errorf("brew was told, in order:\n  %v\nwant:\n  %v", got, want)
	}
	if f.downloaded() {
		t.Errorf("a brew move downloaded something itself: %v", f.requested())
	}
}

// On macOS the hub is Homebrew's service and names no database, so it keeps
// the daemon's default under the operator's home — and that is what is copied
// aside before brew moves it.
func TestABrewHubsDatabaseIsBackedUpBeforeItMoves(t *testing.T) {
	f := newFixture(t)
	f.machineGOOS = "darwin"
	path := filepath.Join(f.root, "opt", "homebrew", "Cellar", "distributed-hubd", "7.1.0", "bin", "distributed-hubd")
	f.write(path, "#!/bin/sh\n")
	f.onPath = map[string]string{"distributed-hubd": path}
	f.says(path+" --version", "7.1.0")
	db := filepath.Join(f.home, ".distributed", "hub.db")
	f.write(db, "")
	database(t, db, store.SchemaVersion())
	release(t, f, "7.2.0", "distributed-hubd_7.2.0_darwin_amd64.tar.gz")
	f.says("brew trust svenandbits/distributed-sbx", "")
	f.says("brew upgrade distributed-hubd", "")
	f.says("brew services info distributed-hubd --json", `[{"name":"distributed-hubd","running":true}]`)
	f.says("brew services restart distributed-hubd", "")

	backup := db + ".before-7.2.0"
	f.effect("brew upgrade distributed-hubd", func() {
		if _, err := os.Stat(backup); err != nil {
			t.Errorf("the hub was upgraded before its database was backed up: %v", err)
		}
	})

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if d := backedUp(t, u); d.Did != doctor.Applied || !strings.Contains(d.Why, "backed up to "+backup) {
		t.Errorf("the brew hub's move does not say where the backup went: %s %s", d.Did, d.Why)
	}
	if !f.ran("brew services restart distributed-hubd") {
		t.Error("the running hub was not restarted on its new binary")
	}
}

// askedOf is the command lines the machine was asked to run, restricted to
// the ones named, in the order they were run.
func (f *fixture) askedOf(lines ...string) []string {
	var got []string
	for _, asked := range f.asked {
		for _, line := range lines {
			if asked == line {
				got = append(got, asked)
			}
		}
	}

	return got
}
