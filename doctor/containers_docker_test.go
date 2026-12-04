//go:build hostdocker

package doctor_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The doctor's container update against the machine's real Docker. The
// recorded tests elsewhere fix the commands the doctor runs; these prove
// those commands make what `docker inspect` then describes, for settings an
// operator gives `docker run`. Needs a docker daemon this user can reach, and
// fails without one: Docker is the thing under test.
//
// The images are built here from a static probe program, so nothing is
// pulled; only `docker pull` of the release image is answered as done, since
// the images exist only on this daemon.

// realDocker runs docker and fails the test with what it said.
func realDocker(t *testing.T, args ...string) string {
	t.Helper()

	output, err := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, output)
	}

	return strings.TrimSpace(string(output))
}

// realMachine is this machine, with the release image's pull answered and a
// home of the test's own.
func realMachine(t *testing.T) doctor.Machine {
	t.Helper()

	return realMachineAt(t, t.TempDir())
}

func realMachineAt(t *testing.T, home string) doctor.Machine {
	t.Helper()

	return doctor.Machine{Host: setup.Host{
		Home: home,
		Run: func(ctx context.Context, name string, args ...string) (string, error) {
			if name == "docker" && len(args) > 0 && args[0] == "pull" {
				return "", nil
			}
			output, err := exec.CommandContext(ctx, name, args...).CombinedOutput()

			return strings.TrimSpace(string(output)), err
		},
	}}
}

// probeImages builds the hub daemon's image at two versions, as a release
// would tag them, with no database in it, and answers with the two versions.
func probeImages(t *testing.T) (string, string) {
	t.Helper()

	return probeImagesOf(t, "hubd", "")
}

// probeImagesOf builds a kind's image at two versions, with more of the
// Dockerfile after its own lines.
func probeImagesOf(t *testing.T, kind, more string) (string, string) {
	t.Helper()

	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatalf("precondition: docker is not on the PATH: %v", err)
	}
	dir := t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(dir, "probe"), "./testdata/dockerprobe")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the probe: %v: %s", err, output)
	}

	// Versions of this run's own, so two runs on one daemon do not meet.
	run := os.Getpid()
	older, newer := fmt.Sprintf("%d.0.0", run), fmt.Sprintf("%d.0.1", run)
	for _, version := range []string{older, newer} {
		dockerfile := "FROM scratch\nCOPY probe /probe\nENV DISTRIBUTED_ADDR=0.0.0.0:29300\n" +
			"LABEL org.opencontainers.image.version=" + version + "\nENTRYPOINT [\"/probe\"]\nCMD [\"serve\"]\n" + more
		if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
			t.Fatal(err)
		}
		tag := doctor.Image(kind, version)
		realDocker(t, "build", "--quiet", "--tag", tag, dir)
		t.Cleanup(func() {
			exec.Command("docker", "image", "rm", "--force", tag).Run() //nolint:errcheck,noctx // cleanup after the test's context
		})
	}

	return older, newer
}

// inspectedContainer is what `docker inspect` says of one container.
func inspectedContainer(t *testing.T, name string) map[string]any {
	t.Helper()

	var found []map[string]any
	if err := json.Unmarshal([]byte(realDocker(t, "inspect", "--type", "container", name)), &found); err != nil || len(found) != 1 {
		t.Fatalf("read docker inspect of %s: %v", name, err)
	}

	return found[0]
}

func field(value map[string]any, path ...string) any {
	var at any = value
	for _, key := range path {
		object, ok := at.(map[string]any)
		if !ok {
			return nil
		}
		at = object[key]
	}

	return at
}

// update plans the release for this machine and carries out the one step
// about the test's own container. Any other container of this product on the
// machine fails the test before anything moves: it would be planned too, and
// it is somebody's real hub.
func update(t *testing.T, m doctor.Machine, version, container string) doctor.Updated {
	t.Helper()

	for _, found := range doctor.DiscoverContainers(t.Context(), m).Found {
		if found.Name != container {
			t.Fatalf("precondition: this machine runs %s, a container of this product the test must not touch; "+
				"run it where Docker has none", found.Name)
		}
	}
	plan := doctor.PlanUpdateWithHub(t.Context(), m, nil, doctor.Release{Tag: "v" + version, Version: version}, doctor.Hub{})
	plan.Steps = slices.DeleteFunc(plan.Steps, func(step doctor.Step) bool { return step.Container != container })
	updated, err := doctor.Update(t.Context(), m, nil, plan, doctor.UpdateOptions{Confirm: func(doctor.Plan) bool { return true }})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	return updated
}

func TestALabelledContainerKeepsWhatItWasStartedWith(t *testing.T) {
	older, newer := probeImages(t)
	suffix := fmt.Sprint(os.Getpid())
	name := "doctor-plain-" + suffix
	primary, extra, volume := "doctor-a-"+suffix, "doctor-b-"+suffix, "doctor-data-"+suffix
	// A directory the daemon sees, wherever this test runs: in CI it runs in
	// a container driving the host's daemon, which would make a path of the
	// test's own into a new empty directory on the host.
	const bound = "/etc"
	anonymous := ""
	t.Cleanup(func() {
		for _, args := range [][]string{
			{"rm", "--force", "--volumes", name, name + "-next", name + "-before-" + newer},
			// Recreated, the anonymous volume is mounted by its name, which
			// `docker rm --volumes` keeps.
			{"volume", "rm", "--force", volume, anonymous},
			{"network", "rm", primary, extra},
		} {
			exec.Command("docker", slices.DeleteFunc(args, func(arg string) bool { return arg == "" })...).Run() //nolint:errcheck,noctx // cleanup after the test's context
		}
	})
	realDocker(t, "network", "create", primary)
	realDocker(t, "network", "create", extra)

	realDocker(t, "run", "--detach", "--name", name,
		"--label", doctor.ManagedLabel+"=hubd", "--label", "operator.note=kept",
		"--restart", "unless-stopped",
		"--publish", "127.0.0.1::29300",
		"--volume", volume+":/data", "--volume", "/anon", "--volume", bound+":/bound:ro",
		"--network", primary, "--network-alias", "hub-a",
		"--add-host", "example.test:10.1.2.3",
		"--user", "0:0", "--hostname", "hubhost", "--workdir", "/data",
		"--log-opt", "max-size=1m", "--stop-timeout", "7",
		"--env", "EXTRA=yes", "--env", "DISTRIBUTED_ORIGINS=https://app.example",
		doctor.Image("hubd", older), "serve", "--slowly")
	realDocker(t, "network", "connect", "--alias", "hub-b", extra, name)
	realDocker(t, "exec", name, "/probe", "write", "/anon/kept", "the anonymous volume's data")
	before := inspectedContainer(t, name)
	mountsBefore, _ := field(before, "Mounts").([]any)
	for _, one := range mountsBefore {
		if mount, _ := one.(map[string]any); mount["Destination"] == "/anon" {
			anonymous, _ = mount["Name"].(string)
		}
	}
	if anonymous == "" {
		t.Fatal("precondition: the anonymous volume is not among the container's mounts")
	}

	updated := update(t, realMachine(t), newer, name)
	var moved *doctor.Done
	for i := range updated.Done {
		if updated.Done[i].Component == doctor.Hubd {
			moved = &updated.Done[i]
		}
	}
	if moved == nil || moved.Did != doctor.Applied {
		t.Fatalf("the container was not recreated: %+v", updated.Done)
	}

	after := inspectedContainer(t, name)
	if got := field(after, "Config", "Image"); got != doctor.Image("hubd", newer) {
		t.Errorf("image %v", got)
	}
	if running := field(after, "State", "Running"); running != true {
		t.Errorf("the new container is not running")
	}
	for _, path := range [][]string{
		{"Config", "User"},
		{"Config", "Hostname"},
		{"Config", "WorkingDir"},
		{"Config", "StopTimeout"},
		{"Config", "Cmd"},
		{"HostConfig", "RestartPolicy"},
		{"HostConfig", "PortBindings"},
		{"HostConfig", "ExtraHosts"},
		{"HostConfig", "LogConfig"},
		{"HostConfig", "NetworkMode"},
	} {
		if was, is := fmt.Sprint(field(before, path...)), fmt.Sprint(field(after, path...)); was != is {
			t.Errorf("%s was %s and is %s", strings.Join(path, "."), was, is)
		}
	}
	env := fmt.Sprint(field(after, "Config", "Env"))
	for _, want := range []string{"EXTRA=yes", "DISTRIBUTED_ORIGINS=https://app.example"} {
		if !strings.Contains(env, want) {
			t.Errorf("the environment lost %s: %s", want, env)
		}
	}
	if label := field(after, "Config", "Labels", "operator.note"); label != "kept" {
		t.Errorf("the operator's label is %v", label)
	}
	if version := field(after, "Config", "Labels", "org.opencontainers.image.version"); version != newer {
		t.Errorf("the image's own label is the old image's: %v", version)
	}

	mounts := func(container map[string]any) []string {
		var described []string
		list, _ := field(container, "Mounts").([]any)
		for _, one := range list {
			mount, _ := one.(map[string]any)
			described = append(described, fmt.Sprint(mount["Type"], " ", mount["Name"], " ", mount["Destination"], " ", mount["RW"]))
		}
		slices.Sort(described)

		return described
	}
	if was, is := mounts(before), mounts(after); !slices.Equal(was, is) {
		t.Errorf("mounts were %v and are %v", was, is)
	}
	if got := realDocker(t, "exec", name, "/probe", "read", "/anon/kept"); got != "the anonymous volume's data" {
		t.Errorf("the anonymous volume's data is %q", got)
	}
	for network, alias := range map[string]string{primary: "hub-a", extra: "hub-b"} {
		aliases := fmt.Sprint(field(after, "NetworkSettings", "Networks", network, "Aliases"))
		if !strings.Contains(aliases, alias) {
			t.Errorf("on %s the aliases are %s, want %s among them", network, aliases, alias)
		}
	}

	left := realDocker(t, "ps", "--all", "--filter", "name="+name, "--format", "{{.Names}}")
	if left != name {
		t.Errorf("the update left containers behind: %q", left)
	}
}

func TestAPrivilegedContainerIsRefusedAndKeepsRunning(t *testing.T) {
	older, newer := probeImages(t)
	name := fmt.Sprintf("doctor-privileged-%d", os.Getpid())
	t.Cleanup(func() {
		exec.Command("docker", "rm", "--force", name, name+"-next").Run() //nolint:errcheck,noctx // cleanup after the test's context
	})
	realDocker(t, "run", "--detach", "--name", name, "--privileged",
		"--label", doctor.ManagedLabel+"=hubd", doctor.Image("hubd", older))

	updated := update(t, realMachine(t), newer, name)
	var moved *doctor.Done
	for i := range updated.Done {
		if updated.Done[i].Component == doctor.Hubd {
			moved = &updated.Done[i]
		}
	}
	// The settings that differ, and no others: privileged mode, and the
	// security options Docker adds to a privileged container when it starts,
	// which the new one has not. A container made without a host name of its
	// own also proves the default one is not taken for one.
	if moved == nil || moved.Did != doctor.Failed {
		t.Fatalf("a privileged container was not refused: %+v", updated.Done)
	}
	differs := strings.TrimPrefix(moved.Why, name+": it carries settings the doctor does not reproduce: ")
	differs, _, _ = strings.Cut(differs, ";")
	if differs != "Privileged" && differs != "Privileged and SecurityOpt" {
		t.Errorf("refused for %q, want privileged mode and nothing else", differs)
	}
	after := inspectedContainer(t, name)
	if field(after, "State", "Running") != true || field(after, "Config", "Image") != doctor.Image("hubd", older) {
		t.Errorf("the container was touched: running %v, image %v", field(after, "State", "Running"), field(after, "Config", "Image"))
	}
	if left := realDocker(t, "ps", "--all", "--filter", "name="+name+"-next", "--format", "{{.Names}}"); left != "" {
		t.Errorf("the new container was left behind: %q", left)
	}
}

func TestAHubContainersDatabaseIsCopiedOutBeforeItMoves(t *testing.T) {
	// The hub image's own shape: its database on an anonymous volume, where
	// DISTRIBUTED_DB says.
	older, newer := probeImagesOf(t, "hubd",
		"ENV DISTRIBUTED_DB=/var/lib/distributed-hubd/hub.db\nVOLUME /var/lib/distributed-hubd\n")
	name := fmt.Sprintf("doctor-hubd-%d", os.Getpid())
	anonymous := ""
	t.Cleanup(func() {
		exec.Command("docker", "rm", "--force", name, name+"-next", name+"-before-"+newer).Run() //nolint:errcheck,noctx // cleanup after the test's context
		if anonymous != "" {
			exec.Command("docker", "volume", "rm", "--force", anonymous).Run() //nolint:errcheck,noctx // as above
		}
	})
	realDocker(t, "run", "--detach", "--name", name, "--label", doctor.ManagedLabel+"=hubd", doctor.Image("hubd", older))
	realDocker(t, "exec", name, "/probe", "write", "/var/lib/distributed-hubd/hub.db", "the hub's database")
	mounts, _ := field(inspectedContainer(t, name), "Mounts").([]any)
	for _, one := range mounts {
		if mount, _ := one.(map[string]any); mount["Destination"] == "/var/lib/distributed-hubd" {
			anonymous, _ = mount["Name"].(string)
		}
	}
	if anonymous == "" {
		t.Fatal("precondition: the hub's data is not on a volume")
	}

	home := t.TempDir()
	updated := update(t, realMachineAt(t, home), newer, name)
	backup := filepath.Join(home, ".local", "state", "distributed-doctor", name+"-before-"+newer)
	var said []string
	for _, done := range updated.Done {
		if done.Component == doctor.Hubd {
			said = append(said, done.Did+": "+done.Why)
		}
	}
	want := []string{
		doctor.Applied + ": hub database copied to " + backup,
		doctor.Applied + ": " + name + " recreated from " + doctor.Image("hubd", newer),
	}
	if !slices.Equal(said, want) {
		t.Fatalf("the update said %q, want %q", said, want)
	}
	if copied, err := os.ReadFile(filepath.Join(backup, "hub.db")); err != nil || string(copied) != "the hub's database" {
		t.Errorf("the backup holds %q (%v)", copied, err)
	}
	if entries, err := os.ReadDir(backup); err != nil || len(entries) != 1 {
		t.Errorf("the backup holds more than the database, or cannot be read: %v (%v)", entries, err)
	}
	if got := realDocker(t, "exec", name, "/probe", "read", "/var/lib/distributed-hubd/hub.db"); got != "the hub's database" {
		t.Errorf("the recreated hub sees %q", got)
	}
}
