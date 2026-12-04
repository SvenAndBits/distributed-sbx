package doctor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
)

// Containers on this machine's Docker, against recorded `docker` answers.
//
// Docker is not on every machine the suite runs on, and a test that started
// and replaced real containers would change the machine it runs on, so the
// doctor's container work is asserted as the sequence of docker commands it
// runs, the way its apt and systemctl work is.

const (
	hubdImage = "ghcr.io/svenandbits/distributed-sbx/distributed-hubd"
	// hubdName is the name the hub daemon's container goes by.
	hubdName = "distributed-hubd"
)

// container is one `docker inspect` entry, as much of it as the doctor reads.
type container struct {
	name, image, imageID string
	labels               map[string]string
	env                  []string
	cmd                  []string
	running              bool
	ports                map[string][]map[string]string
	mounts               []map[string]any
	restart              string
	network              string
	networks             []string
	privileged           bool
}

func (c container) json() map[string]any {
	networks := map[string]any{}
	for _, network := range c.networks {
		networks[network] = map[string]any{}
	}

	return map[string]any{
		"Id":    "0123456789ab" + c.name,
		"Name":  "/" + c.name,
		"Image": c.imageID,
		"State": map[string]any{"Running": c.running},
		"Config": map[string]any{
			"Image": c.image, "Env": c.env, "Cmd": c.cmd, "Labels": c.labels,
			"Entrypoint": []string{"/distributed-hubd"},
		},
		"HostConfig":      c.host(),
		"Mounts":          c.mounts,
		"NetworkSettings": map[string]any{"Networks": networks},
	}
}

// host is the container's HostConfig as Docker would report it, with a
// field the doctor does not carry, as Docker's has many.
func (c container) host() map[string]any {
	// What Docker records when no network was named.
	network := c.network
	if network == "" {
		network = "default"
	}

	return map[string]any{
		"NetworkMode":   network,
		"RestartPolicy": map[string]any{"Name": c.restart, "MaximumRetryCount": 0},
		"PortBindings":  c.ports,
		"Privileged":    c.privileged,
		"ShmSize":       67108864,
	}
}

func encoded(t *testing.T, value any) string {
	t.Helper()

	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	return string(raw)
}

// inspects is the `docker inspect` line for one container.
func inspects(name string) string {
	return "docker inspect --type container " + name
}

// docker puts Docker on the fixture's PATH, with these containers on it.
func docker(t *testing.T, f *fixture, containers ...container) {
	t.Helper()

	if f.onPath == nil {
		f.onPath = map[string]string{}
	}
	f.onPath["docker"] = "/usr/bin/docker"

	ids := make([]string, 0, len(containers))
	described := make([]map[string]any, 0, len(containers))
	for i, one := range containers {
		ids = append(ids, "id"+string(rune('a'+i)))
		described = append(described, one.json())
		f.says(inspects(one.name), encoded(t, []map[string]any{one.json()}))
	}
	f.says("docker ps --all --no-trunc --format {{.ID}}", strings.Join(ids, "\n"))
	if len(ids) > 0 {
		f.says(inspects(strings.Join(ids, " ")), encoded(t, described))
	}
}

// created records the new container Docker makes from a create line: no
// container of that name before it runs, and what `docker inspect` says of
// it afterwards, with these host settings.
func created(t *testing.T, f *fixture, name, create string, host map[string]any) {
	t.Helper()

	createdAs(t, f, name, create, host, nil)
}

// createdAs is created, with the Config Docker reports for the new container.
func createdAs(t *testing.T, f *fixture, name, create string, host, config map[string]any) {
	t.Helper()

	f.fails(inspects(name), "Error: No such container: "+name)
	described := encoded(t, []map[string]any{{
		"Id": "fedcba987654" + name, "Name": "/" + name, "HostConfig": host, "Config": config,
	}})
	before := f.effects[create]
	f.effect(create, func() {
		if before != nil {
			before()
		}
		delete(f.failures, inspects(name))
		f.says(inspects(name), described)
	})
}

// image records what `docker image inspect` says an image sets.
func image(t *testing.T, f *fixture, id string, env []string, cmd []string, labels map[string]string) {
	t.Helper()

	f.says("docker image inspect "+id, encoded(t, []map[string]any{{"Config": map[string]any{
		"Env": env, "Cmd": cmd, "Labels": labels, "Entrypoint": []string{"/distributed-hubd"},
	}}}))
}

// plainHubd is a hub daemon's container the doctor manages, published on a
// port and with no volume, whose database is not there yet: the subject of
// the updates whose backup is not what they test.
func plainHubd(version string) container {
	return container{
		name: hubdName, image: hubdImage + ":" + version, imageID: "sha256:hubd" + version,
		labels: map[string]string{
			doctor.ManagedLabel:                "hubd",
			"org.opencontainers.image.version": version,
		},
		// UNSET is what `docker run -e UNSET` records for a variable it did
		// not find: it sets nothing and is not carried.
		env:     []string{"PATH=/usr/bin", "DISTRIBUTED_ADDR=0.0.0.0:29300", "DISTRIBUTED_ORIGINS=https://app.example", "UNSET"},
		running: true,
		ports:   map[string][]map[string]string{"29300/tcp": {{"HostIp": "127.0.0.1", "HostPort": "8080"}}},
		restart: "unless-stopped",
	}
}

// plainHubdImage records the hub daemon image's own settings at a version.
func plainHubdImage(t *testing.T, f *fixture, version string) {
	t.Helper()

	image(t, f, "sha256:hubd"+version, []string{"PATH=/usr/bin", "DISTRIBUTED_ADDR=0.0.0.0:29300"}, nil,
		map[string]string{"org.opencontainers.image.version": version})
}

// state is the operator's doctor directory in the fixture.
func state(f *fixture) string {
	return filepath.Join(f.home, ".local", "state", "distributed-doctor")
}

func TestDockerContainersOfThisProductAreFoundAndOthersAreNot(t *testing.T) {
	f := newFixture(t)
	docker(
		t, f,
		plainHubd("8.1.0"),
		// Started by hand from a version tag: found, not managed, its version
		// read from the tag because the image predates the version label.
		container{name: "my-hubd", image: hubdImage + ":8.0.0", imageID: "sha256:hubd", running: true},
		container{name: "web", image: "nginx:1.27", imageID: "sha256:nginx", running: true},
	)

	found := doctor.DiscoverContainers(t.Context(), f.machine())
	want := []doctor.DockerContainer{
		{Name: hubdName, Kind: "hubd", Component: doctor.Hubd, Image: hubdImage + ":8.1.0", Version: "8.1.0", Managed: true, Running: true},
		{Name: "my-hubd", Kind: "hubd", Component: doctor.Hubd, Image: hubdImage + ":8.0.0", Version: "8.0.0", Running: true},
	}
	if found.Trouble != "" || !slices.Equal(found.Found, want) {
		t.Errorf("found %+v (trouble %q), want %+v", found.Found, found.Trouble, want)
	}
}

func TestNoDockerIsNoContainersAndNoQuestion(t *testing.T) {
	f := newFixture(t)

	found := doctor.DiscoverContainers(t.Context(), f.machine())
	if len(found.Found) != 0 || found.Trouble != "" {
		t.Errorf("found %+v", found)
	}
	for _, line := range f.asked {
		if strings.HasPrefix(line, "docker ") {
			t.Errorf("Docker was asked on a machine without it: %s", line)
		}
	}
}

func TestADockerThatDoesNotAnswerIsSaidAndSkipped(t *testing.T) {
	f := newFixture(t)
	f.onPath = map[string]string{"docker": "/usr/bin/docker"}
	f.fails("docker ps --all --no-trunc --format {{.ID}}", "permission denied while trying to connect to the Docker daemon socket")

	report := f.check()
	finding := result(t, report, "install.docker.reachable")
	wantStatus(t, finding, doctor.Skip)
	if !strings.Contains(finding.Observed, "permission denied") {
		t.Errorf("the finding does not say what Docker said: %s", finding.Observed)
	}
}

// Under sudo the doctor runs itself again as the operator, so Docker is asked
// as them, not root. A refusal names that account and how to give it access.
func TestADockerThatRefusesTheOperatorNamesTheAccountAndTheRemedy(t *testing.T) {
	f := newFixture(t)
	f.operator = "evaluator"
	f.onPath = map[string]string{"docker": "/usr/bin/docker"}
	f.fails("docker ps --all --no-trunc --format {{.ID}}",
		"permission denied while trying to connect to the docker API at unix:///var/run/docker.sock")

	report := f.check()
	finding := result(t, report, "install.docker.reachable")
	wantStatus(t, finding, doctor.Skip)
	if !strings.Contains(finding.Observed, "did not answer evaluator:") {
		t.Errorf("the finding does not name the account Docker was asked as: %s", finding.Observed)
	}
	if !strings.Contains(finding.Expected, "also under sudo") {
		t.Errorf("the finding does not say sudo does not change the account: %s", finding.Expected)
	}
	if finding.Repair == nil || finding.Repair.Command != "sudo usermod -aG docker evaluator" || !finding.Repair.NeedsPrivilege {
		t.Fatalf("a refused account is not told how to get access: %+v", finding.Repair)
	}
	if !strings.Contains(finding.Repair.What, "only if a hubd container runs on this machine") {
		t.Errorf("the repair does not say when it applies: %s", finding.Repair.What)
	}
	if finding.Repair.Apply != nil {
		t.Error("fix would put the operator in the docker group without asking")
	}
}

func TestEachContainerIsReportedWithWhoUpdatesIt(t *testing.T) {
	f := newFixture(t)
	stopped := plainHubd("8.1.0")
	stopped.running = false
	mislabelled := container{
		name: "odd", image: hubdImage + ":8.1.0", imageID: "sha256:odd", running: true,
		labels: map[string]string{doctor.ManagedLabel: "other"},
	}
	docker(t, f, stopped, container{name: "my-hubd", image: hubdImage + ":8.0.0", imageID: "sha256:hubd", running: true}, mislabelled)

	report := f.check()
	managed := result(t, report, "hubd.container."+hubdName)
	wantStatus(t, managed, doctor.Warn)
	if managed.Repair == nil || managed.Repair.Command != "docker start "+hubdName {
		t.Errorf("a stopped managed container is not offered a start: %+v", managed.Repair)
	}
	foreign := result(t, report, "hubd.container.my-hubd")
	wantStatus(t, foreign, doctor.Pass)
	if !strings.Contains(foreign.Observed, "updates are yours") {
		t.Errorf("a container the doctor did not start is not said to be the operator's: %s", foreign.Observed)
	}
	odd := result(t, report, "hubd.container.odd")
	wantStatus(t, odd, doctor.Warn)
	if !strings.Contains(odd.Observed, `label is "other", which names no image`) {
		t.Errorf("a label naming another image is not said: %s", odd.Observed)
	}
	if len(report.Containers.Found) != 3 {
		t.Errorf("the report does not list every container: %+v", report.Containers)
	}

	var shown strings.Builder
	if err := doctor.RenderCheck(&shown, report, false); err != nil {
		t.Fatalf("render: %v", err)
	}
	for _, want := range []string{"container distributed-hubd", "container my-hubd, not the doctor's"} {
		if !strings.Contains(shown.String(), want) {
			t.Errorf("the check does not show %q:\n%s", want, shown.String())
		}
	}
}

func TestThePlanRecreatesOnlyContainersTheDoctorManages(t *testing.T) {
	f := newFixture(t)
	current := plainHubd("8.2.0")
	current.name = "current-hubd"
	docker(
		t, f,
		plainHubd("8.1.0"),
		container{name: "my-hubd", image: hubdImage + ":8.1.0", imageID: "sha256:hubd", running: true},
		current,
		container{
			name: "untagged", image: hubdImage + ":latest", imageID: "sha256:latest", running: true,
			labels: map[string]string{doctor.ManagedLabel: "hubd"},
		},
		container{
			name: "odd", image: hubdImage + ":8.1.0", imageID: "sha256:odd", running: true,
			labels: map[string]string{doctor.ManagedLabel: "other", "org.opencontainers.image.version": "8.1.0"},
		},
	)

	plan := doctor.PlanUpdateWithHub(t.Context(), f.machine(), nil, doctor.Release{Tag: "v8.2.0", Version: "8.2.0"}, doctor.Hub{})
	steps := map[string]doctor.Step{}
	for _, step := range plan.Steps {
		steps[step.Container] = step
	}

	managed := steps[hubdName]
	if !managed.Changes || managed.Owner != doctor.Docker || managed.Target != "8.2.0" ||
		managed.Action != "docker: recreate distributed-hubd from "+hubdImage+":8.2.0, keeping its settings and volumes" {
		t.Errorf("the doctor's container is not planned for recreation: %+v", managed)
	}
	if foreign := steps["my-hubd"]; foreign.Changes || !strings.Contains(foreign.Action, "started outside the doctor") {
		t.Errorf("a container the doctor did not start is planned: %+v", foreign)
	}
	if done := steps["current-hubd"]; done.Changes || !done.Current {
		t.Errorf("a current container is planned: %+v", done)
	}
	if unknown := steps["untagged"]; unknown.Changes || !strings.Contains(unknown.Action, "could not determine") {
		t.Errorf("a container of unknown version is planned: %+v", unknown)
	}
	if odd := steps["odd"]; odd.Changes || !strings.Contains(odd.Action, "left alone") {
		t.Errorf("a container whose label names another image is planned: %+v", odd)
	}

	var shown strings.Builder
	if err := doctor.RenderPlan(&shown, plan, true); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(shown.String(), "hub (distributed-hubd)  docker, restart container") {
		t.Errorf("the plan does not name the container and how it moves:\n%s", shown.String())
	}
}

// movePlainHubd arranges recreating a plainHubd container from 8.1.0 to
// 8.2.0, up to and including joining the new one's networks and finding no
// database to back up, and answers with the create line.
func movePlainHubd(t *testing.T, f *fixture, old container) string {
	t.Helper()

	release(t, f, "8.2.0")
	docker(t, f, old)
	plainHubdImage(t, f, "8.1.0")
	f.says("docker pull "+hubdImage+":8.2.0", "")
	f.fails("docker cp distributed-hubd:/var/lib/distributed-hubd/hub.db "+filepath.Join(state(f), "distributed-hubd-before-8.2.0.partial"),
		"Error response from daemon: Could not find the file /var/lib/distributed-hubd/hub.db in container distributed-hubd")

	// What the image sets is left to the new image; what the operator set
	// is carried, the environment through a file only they can read.
	// Docker's own defaults it filled when the old one was made, the shared
	// memory size here, are carried so a daemon reconfigured since does not
	// read as a difference.
	create := "docker create --env-file " + filepath.Join(state(f), "distributed-hubd-next.env") +
		" --label-file " + filepath.Join(state(f), "distributed-hubd-next.labels") +
		" --name distributed-hubd-next" +
		" --publish 127.0.0.1:8080:29300/tcp" +
		" --restart unless-stopped --shm-size 67108864 " + hubdImage + ":8.2.0"
	f.says(create, "")
	f.effect(create, func() {
		for file, want := range map[string]string{
			"distributed-hubd-next.env":    "DISTRIBUTED_ORIGINS=https://app.example\n",
			"distributed-hubd-next.labels": doctor.ManagedLabel + "=hubd\n",
		} {
			path := filepath.Join(state(f), file)
			written, err := os.ReadFile(path)
			if err != nil || string(written) != want {
				t.Errorf("%s holds %q (%v), want %q", file, written, err, want)
			}
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("%s is not the operator's alone: %v", file, info)
			}
		}
	})
	created(t, f, "distributed-hubd-next", create, old.host())

	return create
}

func containerPlan(t *testing.T, f *fixture) doctor.Plan {
	t.Helper()

	target, err := doctor.ResolveRelease(t.Context(), f.machine(), "")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	plan := doctor.PlanUpdateWithHub(t.Context(), f.machine(), nil, target, doctor.Hub{})
	if !plan.Changes() {
		t.Fatalf("precondition: the plan changes nothing: %+v", plan.Steps)
	}

	return plan
}

func TestAManagedContainerIsRecreatedFromTheReleaseKeepingItsSettings(t *testing.T) {
	f := newFixture(t)
	create := movePlainHubd(t, f, plainHubd("8.1.0"))
	steps := []string{
		"docker stop --time 10 " + hubdName,
		"docker rename distributed-hubd distributed-hubd-before-8.2.0",
		"docker rename distributed-hubd-next distributed-hubd",
		"docker start " + hubdName,
		"docker rm distributed-hubd-before-8.2.0",
	}
	for _, line := range steps {
		f.says(line, "")
	}

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	want := append([]string{"docker pull " + hubdImage + ":8.2.0", create}, steps...)
	if got := f.askedOf(want...); !slices.Equal(got, want) {
		t.Errorf("the machine was told, in order:\n  %v\nwant:\n  %v", got, want)
	}
	if got := done(t, u, doctor.Hubd); got.Did != doctor.Applied || got.Why != "distributed-hubd recreated from "+hubdImage+":8.2.0" {
		t.Errorf("done %+v", got)
	}
	for _, file := range []string{"distributed-hubd-next.env", "distributed-hubd-next.labels"} {
		if fileExists(filepath.Join(state(f), file)) {
			t.Errorf("%s was left behind", file)
		}
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)

	return err == nil
}

func TestANewContainerThatWillNotStartGivesTheOldOneBack(t *testing.T) {
	f := newFixture(t)
	movePlainHubd(t, f, plainHubd("8.1.0"))
	f.says("docker stop --time 10 "+hubdName, "")
	f.says("docker rename distributed-hubd distributed-hubd-before-8.2.0", "")
	f.says("docker rename distributed-hubd-next distributed-hubd", "")
	start := "docker start " + hubdName
	f.fails(start, "port is already allocated")
	remove := "docker rm --force " + hubdName
	f.says(remove, "")
	back := "docker rename distributed-hubd-before-8.2.0 distributed-hubd"
	f.says(back, "")
	// The old container starts again under its own name: the start that
	// failed was the new one's, and the fixture answers by line, so the
	// second start is arranged to succeed by the rename before it.
	f.effect(back, func() { delete(f.failures, start); f.says(start, "") })

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	got := done(t, u, doctor.Hubd)
	if got.Did != doctor.Failed || !strings.Contains(got.Why, "port is already allocated") ||
		!strings.Contains(got.Why, "previous container was started again") {
		t.Errorf("done %+v", got)
	}
	want := []string{start, remove, back, start}
	if got := f.askedOf(start, remove, back); !slices.Equal(got, want) {
		t.Errorf("the machine was told, in order:\n  %v\nwant:\n  %v", got, want)
	}
	if f.ran("docker rm distributed-hubd-before-8.2.0") {
		t.Error("the previous container was removed although the new one did not start")
	}
}

func TestARestoreThatFailsSaysWhereThePreviousContainerIs(t *testing.T) {
	f := newFixture(t)
	movePlainHubd(t, f, plainHubd("8.1.0"))
	f.says("docker stop --time 10 "+hubdName, "")
	f.says("docker rename distributed-hubd distributed-hubd-before-8.2.0", "")
	f.says("docker rename distributed-hubd-next distributed-hubd", "")
	f.fails("docker start "+hubdName, "port is already allocated")
	f.says("docker rm --force "+hubdName, "")
	f.fails("docker rename distributed-hubd-before-8.2.0 distributed-hubd", "name is in use")

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	got := done(t, u, doctor.Hubd)
	if got.Did != doctor.Failed || strings.Contains(got.Why, "started again") ||
		!strings.Contains(got.Why, "still named distributed-hubd-before-8.2.0") ||
		!strings.Contains(got.Why, "docker rename distributed-hubd-before-8.2.0 distributed-hubd") {
		t.Errorf("done %+v", got)
	}
}

func TestAContainerWithSettingsTheDoctorCannotCarryIsLeftRunning(t *testing.T) {
	f := newFixture(t)
	old := plainHubd("8.1.0")
	old.privileged = true
	create := movePlainHubd(t, f, old)
	// The new container is created without what the doctor does not carry,
	// and Docker reports the difference.
	fresh := old
	fresh.privileged = false
	created(t, f, "distributed-hubd-next", create, fresh.host())
	f.says("docker rm --force distributed-hubd-next", "")

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	got := done(t, u, doctor.Hubd)
	if got.Did != doctor.Failed || !strings.Contains(got.Why, "does not reproduce: Privileged") ||
		!strings.Contains(got.Why, "running container was not touched") {
		t.Errorf("done %+v", got)
	}
	if !f.ran("docker rm --force distributed-hubd-next") {
		t.Error("the new container was left behind")
	}
	for _, line := range f.asked {
		if strings.HasPrefix(line, "docker stop") || strings.HasPrefix(line, "docker rename") {
			t.Errorf("a container the doctor cannot reproduce was touched: %s", line)
		}
	}
}

// hubdContainer is a hub daemon's container the doctor manages, with its
// data on a named volume.
func hubdContainer(version string) container {
	return container{
		name: "distributed-hubd", image: hubdImage + ":" + version, imageID: "sha256:hubd" + version,
		labels: map[string]string{
			doctor.ManagedLabel:                "hubd",
			"org.opencontainers.image.version": version,
		},
		env:     []string{"DISTRIBUTED_DB=/var/lib/distributed-hubd/hub.db", "DISTRIBUTED_ORIGINS=https://app.example"},
		cmd:     []string{"serve"},
		running: true,
		mounts: []map[string]any{{
			"Type": "volume", "Name": "distributed-hubd", "Source": "/var/lib/docker/volumes/distributed-hubd/_data",
			"Destination": "/var/lib/distributed-hubd", "Mode": "z", "RW": true,
		}},
		restart:  "unless-stopped",
		network:  "hub-net",
		networks: []string{"hub-net", "proxy"},
	}
}

// moveHub arranges recreating the hub daemon's container from 8.1.0 to 8.2.0
// up to stopping it, and answers with the backup's path.
func moveHub(t *testing.T, f *fixture) string {
	t.Helper()

	return moveHubWith(t, f, nil)
}

// moveHubWith is moveHub for a container started with this command, or the
// image's own when nil.
func moveHubWith(t *testing.T, f *fixture, cmd []string) string {
	t.Helper()

	release(t, f, "8.2.0")
	old := hubdContainer("8.1.0")
	if cmd != nil {
		old.cmd = cmd
	}
	docker(t, f, old)
	image(t, f, "sha256:hubd8.1.0", []string{"DISTRIBUTED_DB=/var/lib/distributed-hubd/hub.db"}, []string{"serve"},
		map[string]string{"org.opencontainers.image.version": "8.1.0"})
	create := "docker create --env-file " + filepath.Join(state(f), "distributed-hubd-next.env") +
		" --label-file " + filepath.Join(state(f), "distributed-hubd-next.labels") +
		" --name distributed-hubd-next" +
		" --volume distributed-hubd:/var/lib/distributed-hubd:z --restart unless-stopped --network hub-net" +
		" --shm-size 67108864 " + hubdImage + ":8.2.0"
	if cmd != nil {
		create += " " + strings.Join(cmd, " ")
	}
	for _, line := range []string{
		"docker pull " + hubdImage + ":8.2.0",
		create,
		"docker network connect proxy distributed-hubd-next",
		"docker stop --time 10 distributed-hubd",
	} {
		f.says(line, "")
	}
	created(t, f, "distributed-hubd-next", create, old.host())

	return filepath.Join(state(f), "distributed-hubd-before-8.2.0")
}

func TestAHubContainerIsBackedUpBeforeItMoves(t *testing.T) {
	f := newFixture(t)
	backup := moveHub(t, f)
	copyDB := "docker cp distributed-hubd:/var/lib/distributed-hubd/hub.db " + backup + ".partial"
	f.says(copyDB, "")
	for _, sidecar := range []string{"-wal", "-shm"} {
		f.fails("docker cp distributed-hubd:/var/lib/distributed-hubd/hub.db"+sidecar+" "+backup+".partial",
			"Error response from daemon: Could not find the file /var/lib/distributed-hubd/hub.db"+sidecar+" in container distributed-hubd")
	}
	for _, line := range []string{
		"docker rename distributed-hubd distributed-hubd-before-8.2.0",
		"docker rename distributed-hubd-next distributed-hubd",
		"docker start distributed-hubd",
		"docker rm distributed-hubd-before-8.2.0",
	} {
		f.says(line, "")
	}

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	all := doneTo(u, doctor.Hubd)
	if len(all) != 2 || all[0].Why != "hub database copied to "+backup || all[1].Did != doctor.Applied {
		t.Errorf("done %+v", all)
	}
	order := []string{"docker stop --time 10 distributed-hubd", copyDB, "docker rename distributed-hubd distributed-hubd-before-8.2.0"}
	if got := f.askedOf(order...); !slices.Equal(got, order) {
		t.Errorf("the hub was not stopped, copied and set aside in that order: %v", got)
	}
}

func TestAHubContainerIsCopiedAfreshBesideAnEarlierAttemptsBackup(t *testing.T) {
	f := newFixture(t)
	backup := moveHub(t, f)
	// An earlier attempt rolled back, and the old hub went on writing.
	if err := os.MkdirAll(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backup, "hub.db"), []byte("SQLite format 3, days old"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := backup + ".2"
	f.says("docker cp distributed-hubd:/var/lib/distributed-hubd/hub.db "+fresh+".partial", "")
	for _, sidecar := range []string{"-wal", "-shm"} {
		f.fails("docker cp distributed-hubd:/var/lib/distributed-hubd/hub.db"+sidecar+" "+fresh+".partial",
			"Error response from daemon: Could not find the file /var/lib/distributed-hubd/hub.db"+sidecar+" in container distributed-hubd")
	}
	for _, line := range []string{
		"docker rename distributed-hubd distributed-hubd-before-8.2.0",
		"docker rename distributed-hubd-next distributed-hubd",
		"docker start distributed-hubd",
		"docker rm distributed-hubd-before-8.2.0",
	} {
		f.says(line, "")
	}

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	all := doneTo(u, doctor.Hubd)
	if len(all) != 2 || all[0].Why != "hub database copied to "+fresh || all[1].Did != doctor.Applied {
		t.Errorf("done %+v", all)
	}
	if kept, err := os.ReadFile(filepath.Join(backup, "hub.db")); err != nil || string(kept) != "SQLite format 3, days old" {
		t.Errorf("the earlier backup was not kept as it was: %q (%v)", kept, err)
	}
}

func TestAHubThatHasNeverStartedHasNothingToBackUp(t *testing.T) {
	f := newFixture(t)
	backup := moveHub(t, f)
	f.fails("docker cp distributed-hubd:/var/lib/distributed-hubd/hub.db "+backup+".partial",
		"Error response from daemon: Could not find the file /var/lib/distributed-hubd/hub.db in container distributed-hubd")
	for _, line := range []string{
		"docker rename distributed-hubd distributed-hubd-before-8.2.0",
		"docker rename distributed-hubd-next distributed-hubd",
		"docker start distributed-hubd",
		"docker rm distributed-hubd-before-8.2.0",
	} {
		f.says(line, "")
	}

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	all := doneTo(u, doctor.Hubd)
	if len(all) != 2 || !strings.Contains(all[0].Why, "no database at /var/lib/distributed-hubd/hub.db yet") ||
		all[1].Did != doctor.Applied {
		t.Errorf("done %+v", all)
	}
	if fileExists(backup + ".partial") {
		t.Error("an empty partial backup was left behind")
	}
}

func TestAHubContainerWhoseDatabaseCannotBeCopiedIsStartedAgain(t *testing.T) {
	f := newFixture(t)
	backup := moveHub(t, f)
	f.fails("docker cp distributed-hubd:/var/lib/distributed-hubd/hub.db "+backup+".partial", "no space left on device")
	f.says("docker rm --force distributed-hubd-next", "")
	f.says("docker start distributed-hubd", "")

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	got := done(t, u, doctor.Hubd)
	if got.Did != doctor.Failed || !strings.Contains(got.Why, "no space left") || !strings.Contains(got.Why, "started again") {
		t.Errorf("done %+v", got)
	}
	if fileExists(backup) || fileExists(backup+".partial") {
		t.Error("a partial backup was left behind")
	}
	for _, line := range f.asked {
		if strings.HasPrefix(line, "docker rename") {
			t.Errorf("the hub was moved without its backup: %s", line)
		}
	}
}

func TestContainersLeftByAnInterruptedUpdateAreReportedNotUpdated(t *testing.T) {
	f := newFixture(t)
	next := plainHubd("8.1.0")
	next.name, next.running = "distributed-hubd-next", false
	before := plainHubd("8.0.0")
	before.name, before.running = "distributed-hubd-before-8.1.0", false
	docker(t, f, plainHubd("8.1.0"), next, before)

	report := f.check()
	for _, name := range []string{next.name, before.name} {
		finding := result(t, report, "hubd.container."+name)
		wantStatus(t, finding, doctor.Warn)
		if finding.Repair == nil || finding.Repair.Command != "docker rm "+name {
			t.Errorf("%s is not offered removal: %+v", name, finding.Repair)
		}
	}

	plan := doctor.PlanUpdateWithHub(t.Context(), f.machine(), nil, doctor.Release{Tag: "v8.2.0", Version: "8.2.0"}, doctor.Hub{})
	for _, step := range plan.Steps {
		if step.Container != hubdName && step.Changes {
			t.Errorf("a leftover is planned for recreation: %+v", step)
		}
	}
}

func TestAStoppedLeftoverOfTheDoctorsIsClearedBeforeTheNewContainer(t *testing.T) {
	f := newFixture(t)
	create := movePlainHubd(t, f, plainHubd("8.1.0"))
	leftover := plainHubd("8.1.0")
	leftover.name, leftover.running = "distributed-hubd-next", false
	// There before the create, and gone once removed.
	delete(f.failures, inspects(leftover.name))
	f.says(inspects(leftover.name), encoded(t, []map[string]any{leftover.json()}))
	remove := "docker rm " + leftover.name
	f.says(remove, "")
	f.effect(remove, func() {
		delete(f.answers, inspects(leftover.name))
		f.fails(inspects(leftover.name), "Error: No such container: "+leftover.name)
	})
	for _, line := range []string{
		"docker stop --time 10 " + hubdName,
		"docker rename distributed-hubd distributed-hubd-before-8.2.0",
		"docker rename distributed-hubd-next distributed-hubd",
		"docker start " + hubdName,
		"docker rm distributed-hubd-before-8.2.0",
	} {
		f.says(line, "")
	}

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	if got := done(t, u, doctor.Hubd); got.Did != doctor.Applied {
		t.Errorf("done %+v", got)
	}
	if got := f.askedOf(remove, create); !slices.Equal(got, []string{remove, create}) {
		t.Errorf("the leftover was not removed before the create: %v", got)
	}
}

func TestAContainerThatWillNotStopIsLeftRunning(t *testing.T) {
	f := newFixture(t)
	movePlainHubd(t, f, plainHubd("8.1.0"))
	f.fails("docker stop --time 10 "+hubdName, "timeout")
	f.says("docker rm --force distributed-hubd-next", "")
	f.says("docker inspect --type container --format {{.State.Running}} "+hubdName, "true")

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	got := done(t, u, doctor.Hubd)
	if got.Did != doctor.Failed || !strings.Contains(got.Why, "still running") {
		t.Errorf("done %+v", got)
	}
	if !f.ran("docker rm --force distributed-hubd-next") {
		t.Error("the new container was left behind")
	}
}

func TestACancelledUpdateStillPutsThePreviousContainerBack(t *testing.T) {
	f := newFixture(t)
	movePlainHubd(t, f, plainHubd("8.1.0"))
	f.says("docker stop --time 10 "+hubdName, "")
	f.says("docker rename distributed-hubd distributed-hubd-before-8.2.0", "")
	f.says("docker rename distributed-hubd-next distributed-hubd", "")
	start := "docker start " + hubdName
	f.fails(start, "interrupted")
	// The Ctrl-C kills the rename it lands in, so the new container still
	// has its own name when it is taken away.
	f.says("docker rm --force distributed-hubd-next", "")
	back := "docker rename distributed-hubd-before-8.2.0 distributed-hubd"
	f.says(back, "")
	f.effect(back, func() { delete(f.failures, start); f.says(start, "") })

	ctx, cancel := context.WithCancel(t.Context())
	// The operator's Ctrl-C lands as the new container fails to start.
	f.effect("docker rename distributed-hubd-next distributed-hubd", cancel)

	var told []doctor.Done
	_, err := doctor.Update(ctx, f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{
		Confirm: yes, Progress: func(d doctor.Done) { told = append(told, d) },
	})
	// The checks after the update run under the cancelled context, and may
	// say so; what the update did is said as it happens either way.
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("update: %v", err)
	}
	if len(told) == 0 || !strings.Contains(told[len(told)-1].Why, "previous container was started again") {
		t.Errorf("told %+v", told)
	}
	want := []string{"docker rm --force distributed-hubd-next", back, start}
	if got := f.askedOf(want...); !slices.Equal(got[len(got)-3:], want) {
		t.Errorf("the previous container was not put back after the cancel: %v", f.asked)
	}
}

func TestAContainerWithAFixedAddressIsLeftAlone(t *testing.T) {
	f := newFixture(t)
	release(t, f, "8.2.0")
	fixed := plainHubd("8.1.0")
	fixed.network = "hub-net"
	fixed.networks = []string{"hub-net"}
	described := fixed.json()
	described["NetworkSettings"] = map[string]any{"Networks": map[string]any{
		"hub-net": map[string]any{"IPAMConfig": map[string]any{"IPv4Address": "172.20.0.5"}},
	}}
	docker(t, f, fixed)
	f.says(inspects(fixed.name), encoded(t, []map[string]any{described}))
	plainHubdImage(t, f, "8.1.0")

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	got := done(t, u, doctor.Hubd)
	if got.Did != doctor.Failed || !strings.Contains(got.Why, "fixed address on hub-net") {
		t.Errorf("done %+v", got)
	}
	for _, line := range f.asked {
		if strings.HasPrefix(line, "docker pull") || strings.HasPrefix(line, "docker stop") {
			t.Errorf("a container the doctor cannot reproduce was touched: %s", line)
		}
	}
}

func TestASettingTheOperatorGaveThatComesOutDifferentIsRefusedByName(t *testing.T) {
	f := newFixture(t)
	old := plainHubd("8.1.0")
	described := old.json()
	config, _ := described["Config"].(map[string]any)
	// Set on `docker run`, not inherited from the image, which sets no user.
	config["User"] = "1000"
	create := movePlainHubd(t, f, old)
	f.says(inspects(old.name), encoded(t, []map[string]any{described}))
	// The create line carries the user, and Docker is made to report the
	// new container without it, as if the flag had been lost.
	withUser := strings.Replace(create, " ghcr.io/", " --user 1000 ghcr.io/", 1)
	f.says(withUser, "")
	createdAs(t, f, "distributed-hubd-next", withUser, old.host(), map[string]any{"User": ""})
	f.says("docker rm --force distributed-hubd-next", "")

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	got := done(t, u, doctor.Hubd)
	if got.Did != doctor.Failed || !strings.Contains(got.Why, "does not reproduce: User;") {
		t.Errorf("done %+v", got)
	}
	if !f.ran(withUser) {
		t.Errorf("the user was not carried: %v", f.asked)
	}
}

func TestAContainerMountedWithOptionsIsLeftAlone(t *testing.T) {
	f := newFixture(t)
	release(t, f, "8.2.0")
	old := plainHubd("8.1.0")
	described := old.json()
	host, _ := described["HostConfig"].(map[string]any)
	host["Mounts"] = []map[string]any{{
		"Type": "volume", "Source": "data", "Target": "/data",
		"VolumeOptions": map[string]any{"Subpath": "hub"},
	}}
	docker(t, f, old)
	f.says(inspects(old.name), encoded(t, []map[string]any{described}))
	plainHubdImage(t, f, "8.1.0")

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	got := done(t, u, doctor.Hubd)
	if got.Did != doctor.Failed || !strings.Contains(got.Why, "mounts /data with options") {
		t.Errorf("done %+v", got)
	}
	for _, line := range f.asked {
		if strings.HasPrefix(line, "docker pull") || strings.HasPrefix(line, "docker stop") {
			t.Errorf("a container the doctor cannot reproduce was touched: %s", line)
		}
	}
}

func TestAContainerSetAsideByAnUnfinishedUpdateGetsItsNameBack(t *testing.T) {
	f := newFixture(t)
	aside := hubdContainer("8.1.0")
	aside.name, aside.running = "distributed-hubd-before-8.2.0", false
	next := hubdContainer("8.2.0")
	next.name, next.running = "distributed-hubd-next", false
	docker(t, f, aside, next)

	report := f.check()
	finding := result(t, report, "hubd.container."+aside.name)
	wantStatus(t, finding, doctor.Warn)
	want := "docker rename distributed-hubd-before-8.2.0 distributed-hubd && docker start distributed-hubd"
	if finding.Repair == nil || finding.Repair.Command != want {
		t.Errorf("the set-aside container is not given its name back: %+v", finding.Repair)
	}
	other := result(t, report, "hubd.container."+next.name)
	if other.Repair == nil || other.Repair.Command != "docker rm "+next.name {
		t.Errorf("the unfinished new container is not offered removal: %+v", other.Repair)
	}
}

// refused runs an update of a plainHubd container described as given, and
// answers with why it was refused, failing when anything was touched.
func refused(t *testing.T, change func(described map[string]any)) string {
	t.Helper()

	f := newFixture(t)
	release(t, f, "8.2.0")
	old := plainHubd("8.1.0")
	described := old.json()
	change(described)
	docker(t, f, old)
	f.says(inspects(old.name), encoded(t, []map[string]any{described}))
	plainHubdImage(t, f, "8.1.0")

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	for _, line := range f.asked {
		if strings.HasPrefix(line, "docker pull") || strings.HasPrefix(line, "docker create") {
			t.Errorf("a container the doctor will not reproduce was touched: %s", line)
		}
	}
	got := done(t, u, doctor.Hubd)
	if got.Did != doctor.Failed {
		t.Fatalf("done %+v", got)
	}

	return got.Why
}

func TestALogOptionThatLooksLikeACredentialIsRefused(t *testing.T) {
	for option, value := range map[string]string{
		"splunk-token": "abc123",
		"loki-url":     "https://user:secret@loki.example/push",
	} {
		why := refused(t, func(described map[string]any) {
			host, _ := described["HostConfig"].(map[string]any)
			host["LogConfig"] = map[string]any{"Type": "json-file", "Config": map[string]string{option: value}}
		})
		if !strings.Contains(why, "log option "+option+" looks like a credential") {
			t.Errorf("%s: %s", option, why)
		}
	}
}

func TestALabelWithALineBreakIsRefused(t *testing.T) {
	why := refused(t, func(described map[string]any) {
		config, _ := described["Config"].(map[string]any)
		labels, _ := config["Labels"].(map[string]string)
		labels["note"] = "two\nlines"
	})
	if !strings.Contains(why, "label note holds a line break") {
		t.Error(why)
	}
}

func TestAHubWhoseDatabasePathIsRelativeIsNotMoved(t *testing.T) {
	f := newFixture(t)
	moveHubWith(t, f, []string{"serve", "--db", "hub.db"})
	f.says("docker rm --force distributed-hubd-next", "")
	f.says("docker start distributed-hubd", "")

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	got := done(t, u, doctor.Hubd)
	if got.Did != doctor.Failed || !strings.Contains(got.Why, "database path hub.db is relative") ||
		!strings.Contains(got.Why, "started again") {
		t.Errorf("done %+v", got)
	}
}

func TestAHubsDatabaseIsCopiedFromWhereItsCommandPutsIt(t *testing.T) {
	f := newFixture(t)
	backup := moveHubWith(t, f, []string{"serve", "--db=/data/hub.db"})
	f.says("docker cp distributed-hubd:/data/hub.db "+backup+".partial", "")
	for _, sidecar := range []string{"-wal", "-shm"} {
		// The words a Docker 20.10 client puts in place of the daemon's.
		f.fails("docker cp distributed-hubd:/data/hub.db"+sidecar+" "+backup+".partial",
			"Error: No such container:path: distributed-hubd:/data/hub.db"+sidecar)
	}
	for _, line := range []string{
		"docker rename distributed-hubd distributed-hubd-before-8.2.0",
		"docker rename distributed-hubd-next distributed-hubd",
		"docker start distributed-hubd",
		"docker rm distributed-hubd-before-8.2.0",
	} {
		f.says(line, "")
	}

	u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	all := doneTo(u, doctor.Hubd)
	if len(all) != 2 || all[0].Why != "hub database copied to "+backup || all[1].Did != doctor.Applied {
		t.Errorf("done %+v", all)
	}
}

func TestAContainerOnTheHostsNetworkKeepsTheHostsName(t *testing.T) {
	f := newFixture(t)
	old := plainHubd("8.1.0")
	old.network = "host"
	described := old.json()
	config, _ := described["Config"].(map[string]any)
	config["Hostname"] = "the-machine"
	create := movePlainHubd(t, f, old)
	f.says(inspects(old.name), encoded(t, []map[string]any{described}))
	hostCreate := strings.Replace(create, " --shm-size", " --network host --shm-size", 1)
	f.says(hostCreate, "")
	createdAs(t, f, "distributed-hubd-next", hostCreate, old.host(), map[string]any{"Hostname": "the-machine"})
	f.says("docker rm --force distributed-hubd-next", "")
	f.fails("docker stop --time 10 "+hubdName, "stop here: the test has seen the create")
	f.says("docker inspect --type container --format {{.State.Running}} "+hubdName, "true")

	if _, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes}); err != nil {
		t.Fatalf("update: %v", err)
	}

	if !f.ran(hostCreate) {
		t.Errorf("the container was not made on the host's network without a host name: %v", f.asked)
	}
	for _, line := range f.asked {
		if strings.Contains(line, "--hostname") {
			t.Errorf("a host name was given on the host's network: %s", line)
		}
	}
}

func TestAHandedOverUpdateLeavesContainersTheAgreedPlanDidNotName(t *testing.T) {
	plan := doctor.Plan{Release: "v8.2.0", Steps: []doctor.Step{
		{Component: doctor.Node, Owner: doctor.Deb, Changes: true, Action: "sudo apt install ./node.deb"},
		{Component: doctor.Hubd, Owner: doctor.Docker, Container: "distributed-hubd", Changes: true, Target: "8.2.0"},
	}}
	if !doctor.ChangesContainers(plan) {
		t.Fatal("precondition: the plan changes a container")
	}

	left := doctor.WithoutContainerChanges(plan)
	if doctor.ChangesContainers(left) || !left.Steps[0].Changes {
		t.Errorf("the plan is now %+v", left.Steps)
	}
	if !strings.Contains(left.Steps[1].Action, "left for the next update") {
		t.Errorf("the container's step says %q", left.Steps[1].Action)
	}
	if !plan.Steps[1].Changes {
		t.Error("the plan handed in was changed")
	}
}

func TestAContainerIsGivenItsOwnStopTimeout(t *testing.T) {
	for _, tc := range []struct {
		timeout int
		refused bool
	}{{7, false}, {-1, true}} {
		f := newFixture(t)
		old := plainHubd("8.1.0")
		described := old.json()
		config, _ := described["Config"].(map[string]any)
		config["StopTimeout"] = tc.timeout
		create := movePlainHubd(t, f, old)
		f.says(inspects(old.name), encoded(t, []map[string]any{described}))
		withTimeout := strings.Replace(create, " ghcr.io/", fmt.Sprintf(" --stop-timeout %d ghcr.io/", tc.timeout), 1)
		f.says(withTimeout, "")
		createdAs(t, f, "distributed-hubd-next", withTimeout, old.host(), map[string]any{"StopTimeout": tc.timeout})
		f.says("docker rm --force distributed-hubd-next", "")
		stop := fmt.Sprintf("docker stop --time %d %s", tc.timeout, hubdName)
		f.fails(stop, "stop here: the test has seen the stop")
		f.says("docker inspect --type container --format {{.State.Running}} "+hubdName, "true")

		u, err := doctor.Update(t.Context(), f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{Confirm: yes})
		if err != nil {
			t.Fatalf("update: %v", err)
		}

		got := done(t, u, doctor.Hubd)
		switch {
		case tc.refused:
			if !strings.Contains(got.Why, "stop timeout is unlimited") || f.ran(stop) {
				t.Errorf("an unlimited stop timeout was waited on: %+v", got)
			}
		case !f.ran(stop):
			t.Errorf("the container was not stopped with its own timeout: %v", f.asked)
		}
	}
}

func TestACtrlCWhileTheContainerStopsStillPutsItBack(t *testing.T) {
	f := newFixture(t)
	movePlainHubd(t, f, plainHubd("8.1.0"))
	ctx, cancel := context.WithCancel(t.Context())
	stop := "docker stop --time 10 " + hubdName
	f.says(stop, "")
	f.effect(stop, cancel)
	f.says("docker rm --force distributed-hubd-next", "")
	f.says("docker start "+hubdName, "")
	// Asked the moment a stop fails, Docker still says it is running: it
	// stops it all the same, so the update must not leave it there.
	f.says("docker inspect --type container --format {{.State.Running}} "+hubdName, "true")

	var told []doctor.Done
	_, err := doctor.Update(ctx, f.machine(), nil, containerPlan(t, f), doctor.UpdateOptions{
		Confirm: yes, Progress: func(d doctor.Done) { told = append(told, d) },
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("update: %v", err)
	}

	if len(told) == 0 || !strings.Contains(told[len(told)-1].Why, "previous container was started again") {
		t.Errorf("told %+v", told)
	}
	if !f.ran("docker start " + hubdName) {
		t.Error("the stopped container was left stopped")
	}
}
