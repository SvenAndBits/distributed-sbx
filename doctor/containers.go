package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// ManagedLabel marks a container the doctor started, or one an operator
// handed to it. Its value names the image's kind: `hubd`. A container
// that carries it is the doctor's to update; one that does not is reported and
// left alone, because the doctor cannot know what its operator meant by the
// way they started it.
const ManagedLabel = "io.github.svenandbits.distributed-sbx.managed"

// versionLabel is the version an image was built at, which every image carries
// (packaging/docker/*.Dockerfile). A tag can be `latest`; this cannot.
const versionLabel = "org.opencontainers.image.version"

// imageRepository is where a release pushes each image this doctor manages.
const imageRepository = "ghcr.io/svenandbits/distributed-sbx/distributed-"

// containerKinds maps a managed label's value, and an image's name after
// imageRepository, to the component it runs.
var containerKinds = map[string]Component{
	"hubd": Hubd,
}

// Image is the image of a kind, at a version.
func Image(kind, version string) string {
	return imageRepository + kind + ":" + version
}

// DockerContainer is one container on this machine's Docker that runs one of
// this product's images, or carries the doctor's label.
type DockerContainer struct {
	// Name is the container's name, without Docker's leading slash.
	Name string `json:"name"`

	// Kind is `hubd`, and Component the part of the product it runs.
	Kind      string    `json:"kind"`
	Component Component `json:"component"`

	// Image is the image reference the container was started from.
	Image string `json:"image"`

	// Version is the image's version label, or the reference's tag when the
	// image carries no label; empty when neither says.
	Version string `json:"version,omitempty"`

	// Managed is whether it carries the doctor's label.
	Managed bool `json:"managed"`

	// Running is whether Docker says it is running.
	Running bool `json:"running"`

	// Problem is why the doctor will not update a labelled container: a label
	// that names another image than the one it runs, or no image at all.
	Problem string `json:"problem,omitempty"`

	// LeftoverOf is the container an interrupted update made this one for:
	// the new one it never put in place, or the old one it never removed.
	LeftoverOf string `json:"leftoverOf,omitempty"`
}

// The names an update gives the containers beside the one it moves: the new
// one while it is checked, and the old one until the new one runs.
const (
	nextSuffix   = "-next"
	beforeSuffix = "-before-"
)

// leftoverOf is the container name an update made this name from, or "".
func leftoverOf(name string) string {
	if base, found := strings.CutSuffix(name, nextSuffix); found && base != "" {
		return base
	}
	if at := strings.LastIndex(name, beforeSuffix); at > 0 && semver.IsValid("v"+name[at+len(beforeSuffix):]) {
		return name[:at]
	}

	return ""
}

// Containers is what discovery found on Docker, and why it found nothing when
// it could not ask.
type Containers struct {
	// Found is every container running one of this product's images.
	Found []DockerContainer `json:"found,omitempty"`

	// Trouble is why Docker could not be asked, when it is installed.
	Trouble string `json:"trouble,omitempty"`

	// User is the account Docker was asked as: whoever runs the doctor, which
	// under sudo is the operator who typed it, not root (see becomeOperator).
	User string `json:"user,omitempty"`
}

// inspected is the part of `docker inspect` the doctor reads to build a
// container's successor. What it carries is compared afterwards with what
// Docker made of it (settingsDifferences).
type inspected struct {
	ID     string                 `json:"Id"`
	Name   string                 `json:"Name"`
	Image  string                 `json:"Image"`
	State  struct{ Running bool } `json:"State"`
	Config struct {
		Image       string            `json:"Image"`
		Env         []string          `json:"Env"`
		Cmd         []string          `json:"Cmd"`
		Labels      map[string]string `json:"Labels"`
		User        string            `json:"User"`
		Hostname    string            `json:"Hostname"`
		Domainname  string            `json:"Domainname"`
		WorkingDir  string            `json:"WorkingDir"`
		StopSignal  string            `json:"StopSignal"`
		StopTimeout *int              `json:"StopTimeout"`
		Tty         bool              `json:"Tty"`
		OpenStdin   bool              `json:"OpenStdin"`
		// Entrypoint is compared with the image's, never carried.
		Entrypoint []string `json:"Entrypoint"`
	} `json:"Config"`
	HostConfig struct {
		NetworkMode   string `json:"NetworkMode"`
		CgroupnsMode  string `json:"CgroupnsMode"`
		IpcMode       string `json:"IpcMode"`
		ShmSize       int64  `json:"ShmSize"`
		Runtime       string `json:"Runtime"`
		RestartPolicy struct {
			Name              string `json:"Name"`
			MaximumRetryCount int    `json:"MaximumRetryCount"`
		} `json:"RestartPolicy"`
		PortBindings map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"PortBindings"`
		ExtraHosts []string `json:"ExtraHosts"`
		LogConfig  struct {
			Type   string            `json:"Type"`
			Config map[string]string `json:"Config"`
		} `json:"LogConfig"`
		// Mounts are the ones `--mount` made, read for the options
		// `--volume` cannot say.
		Mounts []struct {
			Target        string          `json:"Target"`
			VolumeOptions json.RawMessage `json:"VolumeOptions"`
			BindOptions   json.RawMessage `json:"BindOptions"`
			TmpfsOptions  json.RawMessage `json:"TmpfsOptions"`
		} `json:"Mounts"`
	} `json:"HostConfig"`
	Mounts []struct {
		Type        string `json:"Type"`
		Name        string `json:"Name"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
		Mode        string `json:"Mode"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
	NetworkSettings struct {
		Networks map[string]endpoint `json:"Networks"`
	} `json:"NetworkSettings"`
}

// endpoint is a container on one network: the names others reach it by, and
// an address it was given rather than handed.
type endpoint struct {
	Aliases    []string `json:"Aliases"`
	Links      []string `json:"Links"`
	IPAMConfig *struct {
		IPv4Address string `json:"IPv4Address"`
		IPv6Address string `json:"IPv6Address"`
	} `json:"IPAMConfig"`
}

// settings is a container's or an image's Config, and a container's
// HostConfig, field by field: compared whole, so a setting Docker gains later
// is refused rather than dropped without a word.
type settings struct {
	ID         string                     `json:"Id"`
	Config     map[string]json.RawMessage `json:"Config"`
	HostConfig map[string]json.RawMessage `json:"HostConfig"`
}

// imageConfig is the part of `docker image inspect` the doctor reads: what
// the image itself sets, which a recreated container must not freeze.
type imageConfig struct {
	Config struct {
		Env        []string          `json:"Env"`
		Cmd        []string          `json:"Cmd"`
		Entrypoint []string          `json:"Entrypoint"`
		Labels     map[string]string `json:"Labels"`
		User       string            `json:"User"`
		WorkingDir string            `json:"WorkingDir"`
		StopSignal string            `json:"StopSignal"`
	} `json:"Config"`
}

// DiscoverContainers lists the containers on this machine's Docker that run
// one of this product's images, or carry the doctor's label.
//
// No Docker is an empty answer, not trouble: most machines have none. A
// Docker that is installed and does not answer — no daemon, or an operator
// outside the docker group — is trouble, reported rather than guessed past.
//
// Docker is asked as whoever runs the doctor, because update recreates the
// containers as that account and keeps the hub's backup in its home. Under
// sudo that is the operator, not root.
func DiscoverContainers(ctx context.Context, m Machine) Containers {
	if _, err := m.look("docker"); err != nil {
		return Containers{}
	}

	listed, err := m.run(ctx, "docker", "ps", "--all", "--no-trunc", "--format", "{{.ID}}")
	if err != nil {
		// The account is named only to say whose access failed; without it
		// the finding is still made.
		user, _ := m.operator()

		return Containers{Trouble: said(listed, err), User: user}
	}
	ids := strings.Fields(listed)
	if len(ids) == 0 {
		return Containers{}
	}

	described, err := m.run(ctx, "docker", append([]string{"inspect", "--type", "container"}, ids...)...)
	if err != nil {
		return Containers{Trouble: said(described, err)}
	}
	var all []inspected
	if err := json.Unmarshal([]byte(described), &all); err != nil {
		return Containers{Trouble: "could not read docker inspect: " + err.Error()}
	}

	var found Containers
	for _, one := range all {
		if container, ours := ofProduct(one); ours {
			found.Found = append(found.Found, container)
		}
	}

	return found
}

// ofProduct is a container as the doctor describes it, and whether it is one
// of this product's at all.
func ofProduct(one inspected) (DockerContainer, bool) {
	label, managed := one.Config.Labels[ManagedLabel]
	runs := imageKind(one.Config.Image)
	if !managed && runs == "" {
		return DockerContainer{}, false
	}

	container := DockerContainer{
		Name:    strings.TrimPrefix(one.Name, "/"),
		Kind:    runs,
		Image:   one.Config.Image,
		Managed: managed,
		Running: one.State.Running,
	}
	// The label decides who updates it, and the image what it is. A label
	// that names nothing, or an image that is not this product's, is
	// reported rather than acted on.
	switch _, known := containerKinds[label]; {
	case managed && !known:
		container.Problem = fmt.Sprintf("its %s label is %q, which names no image", ManagedLabel, label)
	case managed && runs == "":
		container.Kind = label
		container.Problem = fmt.Sprintf("it runs %s, which is not this product's %s image", one.Config.Image, label)
	}
	if managed {
		container.LeftoverOf = leftoverOf(container.Name)
	}
	container.Component = containerKinds[container.Kind]
	if container.Component == "" {
		container.Component = Install
	}

	container.Version = one.Config.Labels[versionLabel]
	if container.Version == "" {
		if tag := imageTag(one.Config.Image); semver.IsValid("v" + tag) {
			container.Version = tag
		}
	}

	return container, true
}

// imageKind is `hubd` for one of this product's image references,
// and "" for any other.
func imageKind(reference string) string {
	name, found := strings.CutPrefix(reference, imageRepository)
	if !found {
		return ""
	}
	name, _, _ = strings.Cut(name, "@")
	name, _, _ = strings.Cut(name, ":")
	if _, known := containerKinds[name]; !known {
		return ""
	}

	return name
}

// imageTag is the tag of an image reference, or "".
func imageTag(reference string) string {
	reference, _, _ = strings.Cut(reference, "@")
	last := reference[strings.LastIndex(reference, "/")+1:]
	_, tag, _ := strings.Cut(last, ":")

	return tag
}

// said is a failed command's error with what the command printed, which is
// where Docker says why.
func said(output string, err error) string {
	if output == "" {
		return err.Error()
	}

	return err.Error() + ": " + output
}

// containerChecks report each container of this product, and Docker's own
// trouble when it could not be asked.
func containerChecks(containers Containers) []Result {
	var results []Result
	if containers.Trouble != "" {
		// Skipped rather than warned about: a docker CLI with no daemon
		// behind it is an ordinary machine, and nothing about this product
		// is wrong because of it.
		user := containers.User
		if user == "" {
			user = "this user"
		}
		reachable := Result{
			Check: "install.docker.reachable", Component: Install, Status: Skip,
			Observed: "Docker is installed and did not answer " + user + ": " + containers.Trouble,
			Expected: "Docker answers " + user + ", the account the doctor checks and updates containers as, also under sudo",
		}
		// Docker's CLI says "permission denied" when the account cannot open
		// the daemon's socket: the account is outside the docker group.
		if containers.User != "" && strings.Contains(strings.ToLower(containers.Trouble), "permission denied") {
			reachable.Repair = &Repair{
				What: fmt.Sprintf("only if a hubd container runs on this machine: add %s to the docker group, then log in again as %s",
					containers.User, containers.User),
				Command:        "sudo usermod -aG docker " + containers.User,
				NeedsPrivilege: true,
			}
		}
		results = append(results, reachable)
	}

	names := map[string]bool{}
	for _, container := range containers.Found {
		names[container.Name] = true
	}
	for _, container := range containers.Found {
		check := fmt.Sprintf("%s.container.%s", container.Component, container.Name)
		version := container.Version
		if version == "" {
			version = "an unknown version"
		}
		state := "stopped"
		if container.Running {
			state = "running"
		}
		observed := fmt.Sprintf("container %s, %s, %s", container.Name, version, state)

		switch {
		case container.LeftoverOf != "" && !names[container.LeftoverOf] && strings.Contains(container.Name, beforeSuffix):
			// The update stopped between setting the old container aside
			// and naming the new one: the old one is the container, and may
			// be all that still refers to its volumes.
			results = append(results, warn(container.Component, check,
				observed+"; set aside by an update that did not finish, and nothing holds the name "+container.LeftoverOf,
				"the container the update moved keeps its name",
				&Repair{
					What:    "give it its name back and start it",
					Command: fmt.Sprintf("docker rename %s %s && docker start %s", container.Name, container.LeftoverOf, container.LeftoverOf),
				}))
		case container.LeftoverOf != "":
			results = append(results, warn(container.Component, check,
				observed+"; left over from an update of "+container.LeftoverOf,
				"an update leaves only the container it moved",
				&Repair{What: "remove it", Command: "docker rm " + container.Name}))
		case container.Problem != "":
			results = append(results, warn(container.Component, check, observed+"; "+container.Problem,
				"the label names the image the container runs",
				&Repair{What: "set the label to the image's kind, hubd, by recreating the container"}))
		case !container.Managed:
			results = append(results, pass(container.Component, check,
				observed+"; started outside the doctor, so updates are yours to make",
				"a container the doctor updates carries the label "+ManagedLabel))
		case !container.Running:
			results = append(results, warn(container.Component, check, observed,
				"a container the doctor started is running",
				&Repair{What: "start it", Command: "docker start " + container.Name}))
		default:
			results = append(results, pass(container.Component, check, observed+", updated by the doctor",
				"a container the doctor started is running"))
		}
	}

	return results
}

// containerSteps are the update plan's steps for containers: a recreation
// from the release's image for each the doctor manages, and a sentence for
// each it does not.
func containerSteps(containers Containers, release Release) []Step {
	var steps []Step
	for _, container := range containers.Found {
		step := Step{
			Component: container.Component,
			Container: container.Name,
			Installed: container.Version,
			Owner:     Docker,
		}
		image := Image(container.Kind, release.Version)

		switch {
		case container.LeftoverOf != "":
			step.Action = "left alone: left over from an update of " + container.LeftoverOf
		case container.Problem != "":
			step.Action = "left alone: " + container.Problem
		case container.Version == "":
			step.Action = "skipped: could not determine the image's version"
		case !semver.IsValid("v" + container.Version):
			step.Action = fmt.Sprintf("%q is not a version", container.Version)
		case semver.Compare("v"+container.Version, "v"+release.Version) == 0:
			step.Current = true
			step.Action = "already at " + release.Version
		case semver.Compare("v"+container.Version, "v"+release.Version) > 0:
			step.Action = fmt.Sprintf("newer than %s, and a downgrade is not planned", release.Version)
		case !container.Managed:
			step.Action = fmt.Sprintf("started outside the doctor: run a new one from %s yourself", image)
		default:
			step.Target = release.Version
			step.Changes = true
			step.Action = fmt.Sprintf("docker: recreate %s from %s, keeping its settings and volumes", container.Name, image)
			if container.Running {
				step.Restarts = "container"
			}
			if container.Component == Hubd {
				step.Cost = "database backed up first"
			}
		}

		steps = append(steps, step)
	}

	return steps
}

// ChangesContainers is whether a plan recreates any container.
func ChangesContainers(plan Plan) bool {
	return slices.ContainsFunc(plan.Steps, func(step Step) bool { return step.Owner == Docker && step.Changes })
}

// WithoutContainerChanges is a plan with its container recreations left for
// the next update: what a doctor handed over to does when the doctor before
// it showed the operator a plan without them.
func WithoutContainerChanges(plan Plan) Plan {
	steps := slices.Clone(plan.Steps)
	for i, step := range steps {
		if step.Owner == Docker && step.Changes {
			steps[i].Changes, steps[i].Target, steps[i].Restarts, steps[i].Cost = false, "", "", ""
			steps[i].Action = "left for the next update: the plan agreed to did not include it"
		}
	}
	plan.Steps = steps

	return plan
}

// recreate moves a container the doctor manages to the release's image,
// keeping what it was started with.
//
// The new container is created under a name of its own and compared with the
// old one, as Docker describes both, before the old one is touched: a setting
// the doctor did not carry is refused by name with the old container still
// running. Only then is the old one stopped, set aside under another name and
// the new one given its name and started. If that fails, the new one goes and
// the old one comes back under its own name. Volumes belong to neither
// container and are reused as they are. A hub's database is copied out first,
// as a hub on a package is backed up before it moves.
//
// "Fails" is `docker start` failing. A container that starts and then exits
// is not caught here; the check that follows the update reports it.
func (m Machine) recreate(ctx context.Context, step Step, report func(Done)) {
	failed := func(why string) {
		report(Done{Component: step.Component, Did: Failed, Why: step.Container + ": " + why})
	}

	current, image, err := m.inspectContainer(ctx, step.Container)
	if err != nil {
		failed(err.Error())

		return
	}
	kind := current.Config.Labels[ManagedLabel]
	if containerKinds[kind] != step.Component || imageKind(current.Config.Image) != kind {
		failed("its label no longer names the image it runs")

		return
	}
	target := Image(kind, step.Target)
	next := step.Container + nextSuffix
	create, given, err := recreation(current, image, next, target)
	if err != nil {
		failed(err.Error() + "; recreate it yourself from " + target)

		return
	}
	// A negative stop timeout is Docker's "however long it takes", which the
	// doctor does not offer: it would wait without end for the stop below.
	if timeout := current.Config.StopTimeout; timeout != nil && *timeout < 0 {
		failed("its stop timeout is unlimited, so the doctor cannot say when it has stopped")

		return
	}

	if output, err := m.ask(ctx, installTimeout, "docker", "pull", target); err != nil {
		failed("could not pull " + target + ": " + said(output, err))

		return
	}
	if why := m.prepareNext(ctx, current, create, given, next); why != "" {
		failed(why + "; the running container was not touched")

		return
	}

	// From here the old container is down. The steps that put it back run
	// whatever happens to the context: an operator's Ctrl-C must not leave
	// a hub stopped under another name.
	restore := context.WithoutCancel(ctx)
	if current.State.Running {
		// Docker's own wait before it kills the container, given and waited
		// for in full: a CLI cut off first leaves a container that stops
		// anyway, while the update has given up on it.
		grace := defaultStopTimeout
		if current.Config.StopTimeout != nil {
			grace = *current.Config.StopTimeout
		}
		stop := []string{"stop", "--time", strconv.Itoa(grace), step.Container}
		// Under the restore context: once asked, Docker stops the container
		// whatever happens to the CLI, and a stop cut short by Ctrl-C would
		// be reported as still running while it went down.
		if output, err := m.ask(restore, controlTimeout+time.Duration(grace)*time.Second, "docker", stop...); err != nil {
			why := "could not stop it: " + said(output, err) + m.discard(restore, next)
			if m.running(restore, step.Container) {
				failed(why + "; it is still running")
			} else {
				failed(why + m.putBack(restore, step.Container, "", true))
			}

			return
		}
	}

	if step.Component == Hubd {
		note, err := m.backUpHubContainer(ctx, current, step.Target)
		if err != nil {
			failed("could not back up the hub's database, so it was not moved: " + err.Error() +
				m.discard(restore, next) + m.putBack(restore, step.Container, "", current.State.Running))

			return
		}
		report(Done{Component: step.Component, Did: Applied, Why: note})
	}

	previous := step.Container + beforeSuffix + step.Target
	if output, err := m.run(ctx, "docker", "rename", step.Container, previous); err != nil {
		failed("could not set it aside: " + said(output, err) +
			m.discard(restore, next) + m.putBack(restore, step.Container, "", current.State.Running))

		return
	}
	if output, err := m.run(ctx, "docker", "rename", next, step.Container); err != nil {
		failed("could not name the new container: " + said(output, err) +
			m.discard(restore, next) + m.putBack(restore, step.Container, previous, current.State.Running))

		return
	}
	if current.State.Running {
		if output, err := m.ask(ctx, controlTimeout, "docker", "start", step.Container); err != nil {
			discarded := m.discard(restore, step.Container)
			back := "; the new container is still named " + step.Container + ", so the previous one keeps the name " + previous
			if discarded == "" {
				back = m.putBack(restore, step.Container, previous, true)
			}
			failed("could not start the new container: " + said(output, err) + discarded + back)

			return
		}
	}

	if output, err := m.run(ctx, "docker", "rm", previous); err != nil {
		report(Done{Component: step.Component, Did: Applied, Why: fmt.Sprintf(
			"%s recreated from %s; the previous container %s could not be removed: %s",
			step.Container, target, previous, said(output, err),
		)})

		return
	}
	report(Done{Component: step.Component, Did: Applied, Why: step.Container + " recreated from " + target})
}

// defaultStopTimeout is Docker's wait, in seconds, between asking a
// container to stop and killing it, when the container names none.
const defaultStopTimeout = 10

// prepareNext creates the new container under its own name, checks Docker
// made it the way the old one was made, and joins it to the old one's other
// networks, saying why when any of that fails.
func (m Machine) prepareNext(ctx context.Context, current inspected, create []string, given files, next string) string {
	restore := context.WithoutCancel(ctx)
	if why := m.clearLeftover(ctx, next); why != "" {
		return why
	}

	// The environment and the labels go through files only the operator can
	// read rather than the command line, which every user on the machine
	// can, and the files go as soon as Docker has read them.
	var written []string
	for _, file := range []struct {
		flag, suffix string
		lines        []string
	}{{"--env-file", ".env", given.env}, {"--label-file", ".labels", given.labels}} {
		if len(file.lines) == 0 {
			continue
		}
		path, err := m.writeStateFile(next+file.suffix, file.lines)
		if err != nil {
			m.removeStateFiles(written)
			return err.Error()
		}
		written = append(written, path)
		create = slices.Insert(create, slices.Index(create, "--name"), file.flag, path)
	}
	output, err := m.ask(ctx, controlTimeout, "docker", create...)
	if why := m.removeStateFiles(written); why != "" {
		return why + m.discard(restore, next)
	}
	if err != nil {
		return "could not create the new container: " + said(output, err) + m.discard(restore, next)
	}

	differs, err := m.settingsDifferences(ctx, current, next)
	if err != nil {
		return err.Error() + m.discard(restore, next)
	}
	if len(differs) > 0 {
		return "it carries settings the doctor does not reproduce: " + list(differs) + m.discard(restore, next)
	}

	for _, network := range extraNetworks(current) {
		args := []string{"network", "connect"}
		for _, alias := range ownAliases(current, network) {
			args = append(args, "--alias", alias)
		}
		args = append(args, network, next)
		if output, err := m.run(ctx, "docker", args...); err != nil {
			return "could not connect the new container to " + network + ": " + said(output, err) + m.discard(restore, next)
		}
	}

	return ""
}

// clearLeftover makes way for the new container: a stopped container of the
// doctor's left under its name by an interrupted update is removed, and
// anything else under it is reported.
func (m Machine) clearLeftover(ctx context.Context, next string) string {
	described, err := m.run(ctx, "docker", "inspect", "--type", "container", next)
	if err != nil {
		// Docker's answer for a name nobody has: the ordinary case.
		if strings.Contains(described, "No such container") || strings.Contains(described, "No such object") {
			return ""
		}

		return "could not ask whether " + next + " exists: " + said(described, err)
	}
	var found []inspected
	if json.Unmarshal([]byte(described), &found) != nil || len(found) != 1 {
		return "could not read docker inspect of " + next
	}
	if _, ours := found[0].Config.Labels[ManagedLabel]; !ours || found[0].State.Running {
		return "a container named " + next + " is in the way; remove or rename it"
	}
	if output, err := m.run(ctx, "docker", "rm", next); err != nil {
		return "could not remove " + next + ", left over from an earlier update: " + said(output, err)
	}

	return ""
}

// notCompared are the settings checked some other way, or not the
// container's own: mounts from the container's Mounts, which name anonymous
// volumes the HostConfig does not; the size of the terminal whoever ran
// `docker run` had; and the paths the daemon masks or makes read-only, which
// it writes from its own defaults when a container is made, changes between
// Docker releases, and no `docker create` flag sets. What moves those —
// privileged mode and security options — is compared.
var notCompared = []string{"Binds", "Mounts", "ConsoleSize", "MaskedPaths", "ReadonlyPaths"}

// configCompared are the Config fields an operator sets on `docker run`
// rather than inherits from the image, and the doctor carries. Each must
// come out the same when the old container's differed from its image's.
// Environment, labels and command are not here: the new image's defaults for
// those apply by design.
var configCompared = []string{
	"Hostname", "Domainname", "User", "WorkingDir", "Healthcheck", "StopSignal", "StopTimeout",
	"Tty", "OpenStdin", "StdinOnce", "AttachStdin", "MacAddress", "Entrypoint", "ExposedPorts",
}

// settingsDifferences names the settings Docker reports differently for the
// new container than for the old one.
//
// Compared as Docker reports them rather than against a list of settings the
// doctor knows, so a setting added to Docker later is refused rather than
// dropped without a word.
func (m Machine) settingsDifferences(ctx context.Context, current inspected, next string) ([]string, error) {
	described := func(args ...string) (settings, error) {
		output, err := m.run(ctx, "docker", args...)
		if err != nil {
			return settings{}, fmt.Errorf("could not inspect %s: %s", args[len(args)-1], said(output, err))
		}
		var found []settings
		if err := json.Unmarshal([]byte(output), &found); err != nil || len(found) != 1 {
			return settings{}, fmt.Errorf("could not read docker inspect of %s", args[len(args)-1])
		}

		return found[0], nil
	}

	old, err := described("inspect", "--type", "container", strings.TrimPrefix(current.Name, "/"))
	if err != nil {
		return nil, err
	}
	fresh, err := described("inspect", "--type", "container", next)
	if err != nil {
		return nil, err
	}
	image, err := described("image", "inspect", current.Image)
	if err != nil {
		return nil, err
	}

	var differs []string
	for _, key := range sortedKeys(old.HostConfig) {
		if !slices.Contains(notCompared, key) && !jsonEqual(old.HostConfig[key], fresh.HostConfig[key]) {
			differs = append(differs, key)
		}
	}
	for _, key := range configCompared {
		inherited := jsonEqual(old.Config[key], image.Config[key])
		// Docker names a container's host after the container unless told
		// otherwise, so the default hostname is the container's own.
		if key == "Hostname" {
			inherited = shortID(old.ID) != "" && jsonEqual(old.Config[key], quoted(shortID(old.ID)))
		}
		if !inherited && !jsonEqual(old.Config[key], fresh.Config[key]) {
			differs = append(differs, key)
		}
	}

	return differs, nil
}

// shortIDLength is how much of a container's ID Docker uses as its default
// hostname and its short ID.
const shortIDLength = 12

// shortID is a container's short ID, or "" for an ID too short to have one.
func shortID(id string) string {
	if len(id) < shortIDLength {
		return ""
	}

	return id[:shortIDLength]
}

// quoted is a string as JSON says it.
func quoted(text string) json.RawMessage {
	encoded, err := json.Marshal(text)
	if err != nil {
		// A Go string always encodes.
		panic(err)
	}

	return encoded
}

// jsonEqual is whether two JSON values say the same, whitespace aside. An
// absent value and a zero one — null, false, 0, "", an empty list or object —
// say the same: Docker reports a setting the CLI sent empty and one an API
// client left out differently, and fills some, such as OomKillDisable, only
// when a container starts, while the container compared against has not.
func jsonEqual(a, b json.RawMessage) bool {
	var compactA, compactB bytes.Buffer
	if json.Compact(&compactA, a) != nil || json.Compact(&compactB, b) != nil {
		return bytes.Equal(a, b)
	}

	return slices.Equal(emptied(compactA.Bytes()), emptied(compactB.Bytes()))
}

// emptied is a compact JSON value, with every way of saying nothing as one.
func emptied(value []byte) []byte {
	switch string(value) {
	case "", "null", "[]", "{}", "false", "0", `""`:
		return nil
	}

	return value
}

// discard removes a container this update made, and says so only when it
// could not, so the report never leaves out a container still there.
func (m Machine) discard(ctx context.Context, name string) string {
	if output, err := m.ask(ctx, controlTimeout, "docker", "rm", "--force", name); err != nil {
		return fmt.Sprintf("; the new container %s could not be removed: %s; remove it with `docker rm --force %s`",
			name, said(output, err), name)
	}

	return ""
}

// running is whether a container is running now, by Docker's own word, and
// false when Docker cannot say.
func (m Machine) running(ctx context.Context, name string) bool {
	output, err := m.run(ctx, "docker", "inspect", "--type", "container", "--format", "{{.State.Running}}", name)

	return err == nil && strings.TrimSpace(output) == "true"
}

// putBack gives the previous container its name again when it was set aside,
// and starts it when it was running, and says how that went, so the report
// never claims a restore that did not happen.
func (m Machine) putBack(ctx context.Context, name, previous string, running bool) string {
	if previous != "" {
		if output, err := m.run(ctx, "docker", "rename", previous, name); err != nil {
			return fmt.Sprintf("; the previous container is still named %s and could not be renamed back: %s; "+
				"rename it with `docker rename %s %s`", previous, said(output, err), previous, name)
		}
	}
	if !running {
		return "; the previous container is back, stopped as it was"
	}
	if output, err := m.ask(ctx, controlTimeout, "docker", "start", name); err != nil {
		return fmt.Sprintf("; the previous container is back and could not be started: %s; start it with `docker start %s`",
			said(output, err), name)
	}

	return "; the previous container was started again"
}

// inspectContainer is a container and the image it runs, as Docker describes
// them now.
func (m Machine) inspectContainer(ctx context.Context, name string) (inspected, imageConfig, error) {
	described, err := m.run(ctx, "docker", "inspect", "--type", "container", name)
	if err != nil {
		return inspected{}, imageConfig{}, fmt.Errorf("could not inspect it: %s", said(described, err))
	}
	var containers []inspected
	if err := json.Unmarshal([]byte(described), &containers); err != nil || len(containers) != 1 {
		return inspected{}, imageConfig{}, errors.New("could not read docker inspect")
	}

	image, err := m.run(ctx, "docker", "image", "inspect", containers[0].Image)
	if err != nil {
		return inspected{}, imageConfig{}, fmt.Errorf("could not inspect its image: %s", said(image, err))
	}
	var images []imageConfig
	if err := json.Unmarshal([]byte(image), &images); err != nil || len(images) != 1 {
		return inspected{}, imageConfig{}, errors.New("could not read docker image inspect")
	}

	return containers[0], images[0], nil
}

// recreation is the `docker create` arguments for a container like current,
// named name, from target, and the environment it is created with.
//
// What the old image set is left out, so the new image's defaults apply
// rather than the old one's frozen into the container. Settings Docker fills
// from its own configuration when a container is made — the cgroup namespace,
// the IPC mode, the shared memory size, the runtime — are carried as they
// were, so a daemon reconfigured since does not read as a difference. A
// setting not carried here is caught once the container exists
// (settingsDifferences).
func recreation(current inspected, image imageConfig, name, target string) ([]string, files, error) {
	if !slices.Equal(current.Config.Entrypoint, image.Config.Entrypoint) {
		return nil, files{}, errors.New("it carries settings the doctor does not reproduce: a changed entrypoint")
	}

	args := []string{"create", "--name", name}

	var env []string
	for _, entry := range current.Config.Env {
		// An entry with no value is a variable `docker run -e NAME` named
		// and did not find: it sets nothing, and in an env file it would be
		// filled from the doctor's own environment.
		if !strings.Contains(entry, "=") || slices.Contains(image.Config.Env, entry) {
			continue
		}
		// An env file has no way to say a line break inside a value.
		if strings.ContainsAny(entry, "\n\r") {
			key, _, _ := strings.Cut(entry, "=")
			return nil, files{}, fmt.Errorf("its %s holds a line break, which an environment file cannot carry", key)
		}
		env = append(env, entry)
	}

	var labels []string
	for _, key := range sortedKeys(current.Config.Labels) {
		value := current.Config.Labels[key]
		if imageValue, set := image.Config.Labels[key]; set && imageValue == value {
			continue
		}
		if strings.ContainsAny(value, "\n\r") {
			return nil, files{}, fmt.Errorf("its label %s holds a line break, which a label file cannot carry", key)
		}
		labels = append(labels, key+"="+value)
	}

	host := current.HostConfig
	for _, port := range sortedKeys(host.PortBindings) {
		for _, binding := range host.PortBindings[port] {
			published := binding.HostPort + ":" + port
			if ip := binding.HostIP; ip != "" {
				// An IPv6 address is bracketed, or its colons read as ports.
				if strings.Contains(ip, ":") {
					ip = "[" + ip + "]"
				}
				published = ip + ":" + published
			}
			args = append(args, "--publish", published)
		}
	}

	for _, mount := range current.HostConfig.Mounts {
		// A subpath, no-copy or propagation option would be lost on the
		// way to `--volume`, and a volume mounted whole in place of its
		// subpath is a hub without its database.
		for _, options := range []json.RawMessage{mount.VolumeOptions, mount.BindOptions, mount.TmpfsOptions} {
			if !jsonEqual(options, nil) {
				return nil, files{}, fmt.Errorf("it mounts %s with options, which the doctor does not reproduce", mount.Target)
			}
		}
	}
	for _, mount := range current.Mounts {
		source := mount.Source
		switch mount.Type {
		case "volume":
			source = mount.Name
		case "bind":
		default:
			return nil, files{}, fmt.Errorf("it mounts %s as %s, which the doctor does not reproduce", mount.Destination, mount.Type)
		}
		// Read-only is the mount's RW, so ro and rw in its mode say nothing
		// more; what else the mode holds, an SELinux label, is kept.
		var options []string
		if !mount.RW {
			options = append(options, "ro")
		}
		for option := range strings.SplitSeq(mount.Mode, ",") {
			if option != "" && option != "rw" && option != "ro" {
				options = append(options, option)
			}
		}
		volume := source + ":" + mount.Destination
		if len(options) > 0 {
			volume += ":" + strings.Join(options, ",")
		}
		args = append(args, "--volume", volume)
	}

	if policy := host.RestartPolicy; policy.Name != "" && policy.Name != "no" {
		restart := policy.Name
		if policy.Name == "on-failure" && policy.MaximumRetryCount > 0 {
			restart = fmt.Sprintf("%s:%d", restart, policy.MaximumRetryCount)
		}
		args = append(args, "--restart", restart)
	}

	// "default" is what Docker records when no network was named, and what
	// naming none again gives.
	if network := host.NetworkMode; network != "" && network != "default" {
		args = append(args, "--network", network)
	}
	for network, on := range current.NetworkSettings.Networks {
		if on.IPAMConfig != nil && (on.IPAMConfig.IPv4Address != "" || on.IPAMConfig.IPv6Address != "") {
			// Two containers cannot hold one address, and the new one is
			// made while the old one still does.
			return nil, files{}, fmt.Errorf("it has a fixed address on %s, which the doctor does not reproduce", network)
		}
		if len(on.Links) > 0 {
			return nil, files{}, fmt.Errorf("it links to other containers on %s, which the doctor does not reproduce", network)
		}
	}
	if primary := host.NetworkMode; primary != "" && primary != "default" && primary != "bridge" {
		for _, alias := range ownAliases(current, primary) {
			args = append(args, "--network-alias", alias)
		}
	}

	for _, entry := range host.ExtraHosts {
		args = append(args, "--add-host", entry)
	}
	if log := host.LogConfig; log.Type != "" {
		args = append(args, "--log-driver", log.Type)
		for _, key := range sortedKeys(log.Config) {
			// A log option can only go on the command line, which every
			// user on the machine can read.
			if secretOption(key, log.Config[key]) {
				return nil, files{}, fmt.Errorf("its log option %s looks like a credential, which the doctor will not put on a command line", key)
			}
			args = append(args, "--log-opt", key+"="+log.Config[key])
		}
	}
	if host.CgroupnsMode != "" {
		args = append(args, "--cgroupns", host.CgroupnsMode)
	}
	if host.IpcMode != "" {
		args = append(args, "--ipc", host.IpcMode)
	}
	if host.ShmSize > 0 {
		args = append(args, "--shm-size", strconv.FormatInt(host.ShmSize, 10))
	}
	if host.Runtime != "" {
		args = append(args, "--runtime", host.Runtime)
	}

	config := current.Config
	if config.User != image.Config.User {
		args = append(args, "--user", config.User)
	}
	// On the host's network, or another container's, Docker takes the host
	// name from there and refuses one given.
	sharesNames := host.NetworkMode == "host" || strings.HasPrefix(host.NetworkMode, "container:")
	if !sharesNames && config.Hostname != "" && config.Hostname != shortID(current.ID) {
		args = append(args, "--hostname", config.Hostname)
	}
	if !sharesNames && config.Domainname != "" {
		args = append(args, "--domainname", config.Domainname)
	}
	if config.WorkingDir != image.Config.WorkingDir {
		args = append(args, "--workdir", config.WorkingDir)
	}
	if config.StopSignal != image.Config.StopSignal && config.StopSignal != "" {
		args = append(args, "--stop-signal", config.StopSignal)
	}
	if config.StopTimeout != nil {
		args = append(args, "--stop-timeout", strconv.Itoa(*config.StopTimeout))
	}
	if config.Tty {
		args = append(args, "--tty")
	}
	if config.OpenStdin {
		args = append(args, "--interactive")
	}

	args = append(args, target)
	if !slices.Equal(config.Cmd, image.Config.Cmd) {
		args = append(args, config.Cmd...)
	}

	return args, files{env: env, labels: labels}, nil
}

// files are what a recreation gives `docker create` through files only the
// operator can read rather than its command line: the environment and the
// labels, one KEY=VALUE a line.
type files struct {
	env    []string
	labels []string
}

// secretWords are the parts of a log option's name that say it holds a
// credential, as the drivers that take one name it: splunk-token,
// gcp-meta-…, awslogs-credentials-…, and the like.
var secretWords = []string{"token", "secret", "password", "credential", "key"}

// secretOption is whether a log option looks like it carries a credential:
// by its name, or by a URL with a user in it.
func secretOption(key, value string) bool {
	lower := strings.ToLower(key)
	for _, word := range secretWords {
		if strings.Contains(lower, word) {
			return true
		}
	}
	parsed, err := url.Parse(value)

	return err == nil && parsed.User != nil
}

// ownAliases are the names a container was given on a network, without the
// ones Docker gives every container: its short ID and its own name.
func ownAliases(current inspected, network string) []string {
	var own []string
	for _, alias := range current.NetworkSettings.Networks[network].Aliases {
		if alias != shortID(current.ID) && alias != strings.TrimPrefix(current.Name, "/") {
			own = append(own, alias)
		}
	}

	return own
}

// writeStateFile writes lines into the doctor's directory, where only the
// operator can read them, and says where.
func (m Machine) writeStateFile(name string, lines []string) (string, error) {
	dir, err := m.doctorState()
	if err != nil {
		return "", err
	}
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", file, err)
	}

	return file, nil
}

// removeStateFiles removes files written for one `docker create`, and says
// which could not be, since they hold the container's settings.
func (m Machine) removeStateFiles(paths []string) string {
	var stuck []string
	for _, path := range paths {
		if err := os.Remove(path); err != nil {
			stuck = append(stuck, err.Error())
		}
	}
	if len(stuck) == 0 {
		return ""
	}

	return "could not remove the files that held the container's settings: " + strings.Join(stuck, "; ")
}

// doctorState is the operator's directory for what the doctor keeps between
// steps — backups, an environment file — made if missing, readable by them
// alone.
func (m Machine) doctorState() (string, error) {
	home, err := m.home()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".local", "state", "distributed-doctor")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", dir, err)
	}

	return dir, nil
}

// extraNetworks are the networks a container joined beyond the one it was
// started on, which `docker create` cannot name and `docker network connect`
// adds.
func extraNetworks(current inspected) []string {
	started := current.HostConfig.NetworkMode
	// Docker's "default" network mode is the network it lists as "bridge".
	if started == "default" {
		started = "bridge"
	}
	var extra []string
	for _, network := range sortedKeys(current.NetworkSettings.Networks) {
		if network != started {
			extra = append(extra, network)
		}
	}

	return extra
}

// hubDataDir is where the hub image keeps its database, unless the
// container's environment moved it.
const hubDataDir = "/var/lib/distributed-hubd"

// hubDatabase is the database file name inside it, and the files SQLite
// keeps beside it while it is open.
const hubDatabase = "hub.db"

var hubDatabaseSidecars = []string{"-wal", "-shm"}

// hubDatabasePath is where a hub container keeps its database: its `--db`,
// its DISTRIBUTED_DB, or the image's place for it, in the order hubd reads
// them.
func hubDatabasePath(current inspected) string {
	for i, arg := range current.Config.Cmd {
		if set, found := strings.CutPrefix(arg, "--db="); found && set != "" {
			return set
		}
		if arg == "--db" && i+1 < len(current.Config.Cmd) {
			return current.Config.Cmd[i+1]
		}
	}
	for _, env := range current.Config.Env {
		if set, found := strings.CutPrefix(env, "DISTRIBUTED_DB="); found && set != "" {
			return set
		}
	}

	return path.Join(hubDataDir, hubDatabase)
}

// backUpHubContainer copies a stopped hub container's database out, into
// the operator's doctor directory named for the release it is moving to, and
// says what it did. The database and the files SQLite keeps beside it only.
//
// A fresh copy on every attempt, beside the earlier ones and never over
// them: an attempt that rolled back started the old hub again, which went on
// writing, so its copy is not the database this attempt moves.
func (m Machine) backUpHubContainer(ctx context.Context, current inspected, target string) (string, error) {
	db := hubDatabasePath(current)
	// A relative path is the hub's working directory's, which `docker cp`
	// does not read from: a copy that missed it would read as a hub with no
	// database, and the hub would move without its backup.
	if !path.IsAbs(db) {
		return "", fmt.Errorf("its database path %s is relative, so the doctor cannot find it to back it up", db)
	}

	dir, err := m.doctorState()
	if err != nil {
		return "", err
	}
	name := strings.TrimPrefix(current.Name, "/")
	backup := filepath.Join(dir, name+beforeSuffix+target)
	for attempt := 2; exists(backup); attempt++ {
		backup = filepath.Join(dir, fmt.Sprintf("%s%s%s.%d", name, beforeSuffix, target, attempt))
	}

	// Copied beside where it goes and moved there whole, so a backup that
	// stops halfway is never taken for one that finished.
	partial := backup + ".partial"
	if err := os.RemoveAll(partial); err != nil {
		return "", fmt.Errorf("remove %s, left from a backup that did not finish: %w", partial, err)
	}
	if err := os.Mkdir(partial, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", partial, err)
	}
	// missing is whether a copy failed because the file is not there: the
	// daemon's words (moby daemon/errors.go), and the ones a Docker 20.10
	// client puts in their place.
	missing := func(output string) bool {
		return strings.Contains(output, "Could not find the file") || strings.Contains(output, "No such container:path")
	}
	copyOut := func(file string) (bool, error) {
		output, err := m.ask(ctx, installTimeout, "docker", "cp", name+":"+file, partial)
		if err != nil {
			if missing(output) {
				return false, nil
			}

			return false, errors.New(said(output, err))
		}

		return true, nil
	}
	copied, err := copyOut(db)
	if err == nil && !copied {
		// A hub that has never started has no database, and nothing to
		// back up; one whose database is somewhere else is not this.
		if removed := os.RemoveAll(partial); removed != nil {
			return "", fmt.Errorf("remove %s: %w", partial, removed)
		}

		return "the hub has no database at " + db + " yet, so there is nothing to back up", nil
	}
	// A stopped SQLite has folded its write-ahead log into the database
	// and removed it, so a missing sidecar is the ordinary answer.
	for _, sidecar := range hubDatabaseSidecars {
		if err == nil {
			_, err = copyOut(db + sidecar)
		}
	}
	if err == nil {
		if renamed := os.Rename(partial, backup); renamed != nil {
			err = fmt.Errorf("move the backup into place: %w", renamed)
		}
	}
	if err != nil {
		if removed := os.RemoveAll(partial); removed != nil {
			return "", fmt.Errorf("%w; the partial copy %s could not be removed: %w", err, partial, removed)
		}

		return "", err
	}

	return "hub database copied to " + backup, nil
}

// sortedKeys is a map's keys in order, so the arguments a recreation runs
// with are the same from one run to the next.
func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	return keys
}
