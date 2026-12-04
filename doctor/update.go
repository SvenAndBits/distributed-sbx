package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// Planning an update of what is installed on this machine.
//
// This is the plan and only the plan. It resolves a release, works out what
// each installed component would move to and by what means, and says what
// that would cost — and then stops, because a plan an operator has not read is
// not one they agreed to. Nothing here downloads, stops, installs or restarts.
//
// Two rules from the rest of the doctor carry straight over. Nothing is
// updated around its owner: a .deb moves through apt, a formula through brew,
// a container is named with the image to run, and a file nothing owns is
// reported and left. And the hub's other nodes, when a hub is asked, are named as left
// alone — "this machine is current" must never read as "the fleet is".
//
// The version comparison is semver, which is what the release tags are. A
// component built from a checkout says "dev" and is not compared: it is
// somebody's own build, and the release is not an upgrade of it.

// ReleaseRepo is where releases are published.
const ReleaseRepo = "SvenAndBits/distributed-sbx"

// tap is the Homebrew tap the releases publish their formulae to, named as
// `brew tap` takes it — the repository's own owner and name — and where the
// tap's repository is, which brew spells with `homebrew-` before the name.
func tap() (name, url string) {
	owner, repo, _ := strings.Cut(ReleaseRepo, "/")

	return ReleaseRepo, "https://github.com/" + owner + "/homebrew-" + repo
}

// releaseTimeout bounds the question to GitHub, which crosses a network and
// is not the local question askTimeout is sized for.
const releaseTimeout = 60 * time.Second

// The public GitHub hosts: the REST API, and the host that serves release
// assets.
const (
	gitHubAPI       = "https://api.github.com"
	gitHubDownloads = "https://github.com"
)

// GitHubEnv names the environment variable the command reads Machine.GitHub
// from. The suites in web/e2e-vm run the packaged doctor against a release
// they serve on loopback and set it; unset, on every operator's machine, the
// doctor asks github.com.
const GitHubEnv = "DISTRIBUTED_DOCTOR_GITHUB_URL"

// releaseSource is the two base URLs a release comes from: the REST API it is
// asked of, and the host its files are downloaded from.
//
// Machine.GitHub replaces both only when it names a loopback server. The
// packages and the SHA256SUMS they are checked against come from this one
// place, so a value that names another host would replace both; it is refused
// by name rather than ignored, so an operator who set it learns it had no
// effect.
func (m Machine) releaseSource() (api, downloads string, err error) {
	if m.GitHub == "" {
		return gitHubAPI, gitHubDownloads, nil
	}

	server, err := url.Parse(m.GitHub)
	if err != nil || (server.Scheme != "http" && server.Scheme != "https") || !loopbackServer(server.Hostname()) {
		return "", "", fmt.Errorf("%s is %q: it must be an http or https URL of a loopback server (127.0.0.1, ::1 or localhost)",
			GitHubEnv, m.GitHub)
	}

	return m.GitHub + "/api/v3", m.GitHub, nil
}

// loopbackServer is whether a host is one of the three names GitHubEnv
// accepts. Narrower than loopback, which also accepts an empty host.
func loopbackServer(host string) bool {
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}

// releaseURL is where GitHub's description of a release is asked for. An
// empty tag is the latest stable release.
func releaseURL(api, tag string) string {
	if tag == "" {
		return api + "/repos/" + ReleaseRepo + "/releases/latest"
	}

	return api + "/repos/" + ReleaseRepo + "/releases/tags/" + url.PathEscape(tag)
}

// assetURL is where one file of a release is downloaded from.
func assetURL(downloads, tag, name string) string {
	return downloads + "/" + ReleaseRepo + "/releases/download/" + url.PathEscape(tag) + "/" + url.PathEscape(name)
}

// maxRedirects is how many redirects one request follows, which is
// net/http's own default.
const maxRedirects = 10

// client is the HTTP client releases are asked and downloaded with. It
// follows a redirect only to an https URL — GitHub redirects a release's file
// to its storage host — so no response can move a download to plain http.
// With Machine.GitHub set, the loopback server's own redirects are followed
// as they are.
func (m Machine) client() *http.Client {
	return &http.Client{CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		if m.GitHub == "" && request.URL.Scheme != "https" {
			return fmt.Errorf("refused a redirect to %s, which is not https", request.URL.Redacted())
		}

		return nil
	}}
}

// get requests a URL of the release's and answers with the response when its
// status is 200. Any other status is an error that carries what the server
// said, shortened: GitHub's answer names the cause — no such release, the
// anonymous rate limit — and a status on its own does not.
func (m Machine) get(ctx context.Context, address, accept string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", address, err)
	}
	request.Header.Set("Accept", accept)
	request.Header.Set("User-Agent", "distributed-doctor")

	response, err := m.client().Do(request)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", request.URL.Host, err)
	}
	if response.StatusCode != http.StatusOK {
		defer func() { _ = response.Body.Close() }()

		said, _ := io.ReadAll(io.LimitReader(response.Body, maxRefusal))
		var refusal struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(said, &refusal) == nil && refusal.Message != "" {
			return nil, fmt.Errorf("%s answered %s: %s", request.URL.Host, response.Status, refusal.Message)
		}

		return nil, fmt.Errorf("%s answered %s", request.URL.Host, response.Status)
	}

	return response, nil
}

// maxRefusal bounds how much of a refusal's body is read for its message.
const maxRefusal = 4 << 10

// maxReleaseDocument bounds GitHub's description of one release. A release of
// this repository is described in under 100 KiB.
const maxReleaseDocument = 4 << 20

// Release is one release on the releases page, as GitHub describes it.
type Release struct {
	// Tag is the git tag, `v7.2.0`.
	Tag string `json:"tag"`

	// Version is the tag without its `v`, which is what the binaries report.
	Version string `json:"version"`

	// Assets is every file on the release.
	Assets []Asset `json:"assets"`
}

// Asset is one file on a release.
type Asset struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// ResolveRelease asks GitHub about a release. An empty tag is the latest
// stable one — GitHub's own notion of latest, which never names a pre-release.
//
// The question goes to the REST API without a credential: the repository is
// public. GitHub allows an address 60 such questions an hour and refuses the
// next with a sentence that says so, which reaches the operator as it is.
func ResolveRelease(ctx context.Context, m Machine, tag string) (Release, error) {
	ctx, cancel := context.WithTimeout(ctx, releaseTimeout)
	defer cancel()

	api, _, err := m.releaseSource()
	if err != nil {
		return Release{}, err
	}

	response, err := m.get(ctx, releaseURL(api, tag), "application/vnd.github+json")
	if err != nil {
		return Release{}, fmt.Errorf("ask GitHub about the release: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	said, err := io.ReadAll(io.LimitReader(response.Body, maxReleaseDocument))
	if err != nil {
		return Release{}, fmt.Errorf("read GitHub's answer about the release: %w", err)
	}

	var answer struct {
		TagName string  `json:"tag_name"`
		Assets  []Asset `json:"assets"`
	}
	if err := json.Unmarshal(said, &answer); err != nil {
		return Release{}, fmt.Errorf("read GitHub's answer about the release: %w", err)
	}
	if answer.TagName == "" {
		return Release{}, fmt.Errorf("GitHub returned no release")
	}
	// The release named is the one installed: an answer about another tag
	// would have its packages downloaded and checked under the name asked for.
	if tag != "" && answer.TagName != tag {
		return Release{}, fmt.Errorf("GitHub was asked about release %s and described %s", tag, answer.TagName)
	}

	return Release{
		Tag:     answer.TagName,
		Version: strings.TrimPrefix(answer.TagName, "v"),
		Assets:  answer.Assets,
	}, nil
}

// Step is what one installed component would do.
type Step struct {
	Component Component `json:"component"`
	Installed string    `json:"installed"`
	Target    string    `json:"target"`
	Owner     Owner     `json:"owner"`

	// Container is the container this step is about, for a container's step.
	Container string `json:"container,omitempty"`

	// Action is what would happen, as a command line, or why nothing would.
	Action string `json:"action"`

	// Asset and Size are the file this step would fetch, when it fetches one.
	Asset string `json:"asset,omitempty"`
	Size  int64  `json:"size,omitempty"`

	// Changes is whether Action moves anything.
	Changes bool `json:"changes"`

	// Current is a component already at the release, which is nothing to do
	// and nothing to leave to anybody either.
	Current bool `json:"current,omitempty"`

	// Restarts is the service the step restarts afterwards — "user service",
	// "system service", "brew service if running" — and empty when nothing
	// runs it.
	Restarts string `json:"restarts,omitempty"`

	// Cost is what the step costs beyond the files it installs: the terminals
	// a node restart ends, the backup before a hub moves.
	Cost string `json:"cost,omitempty"`
}

// Plan is what an update would do to this machine.
type Plan struct {
	Release string `json:"release"`

	// Source is the server the release was asked of and is downloaded from,
	// when that is not GitHub (GitHubEnv).
	Source string `json:"source,omitempty"`

	Steps []Step `json:"steps"`

	// LeftAlone is what the plan does not reach: the hub's other nodes, when a
	// hub was asked, so "this machine is current" never reads as "the fleet
	// is". A component on this machine that does not move says why in its
	// step.
	LeftAlone []Aside `json:"leftAlone,omitempty"`
}

// Aside is one thing a plan leaves alone, and why.
type Aside struct {
	Name string `json:"name"`
	Why  string `json:"why"`
}

// Changes is whether the plan would do anything at all.
func (p Plan) Changes() bool {
	for _, step := range p.Steps {
		if step.Changes {
			return true
		}
	}

	return false
}

// PlanUpdate works out what moving this machine to a release would do.
func PlanUpdate(m Machine, installations []Installation, release Release, fleet []hubNode) Plan {
	plan := Plan{Release: release.Tag, Source: m.GitHub}

	// The doctor first. It is the thing that will carry out the plan, and a
	// release may need newer update logic than the doctor that planned it —
	// so it moves before anything it would move.
	for _, component := range []Component{Doctor, Node, Hubd, App, ClaudeDesktop} {
		installation := find(installations, component)
		if !installation.Present {
			continue
		}

		plan.Steps = append(plan.Steps, m.step(installation, release))
	}

	plan.LeftAlone = leftAlone(m, installations, fleet)

	return plan
}

// step is one component's part of the plan.
func (m Machine) step(installation Installation, release Release) Step {
	step := Step{
		Component: installation.Component,
		Installed: installation.Version,
		Owner:     installation.Owner,
	}

	switch {
	case installation.Version == "":
		step.Action = "skipped: could not determine the installed version"

		return step
	case installation.Version == devVersion:
		step.Action = "built from a checkout"

		return step
	case !semver.IsValid("v" + installation.Version):
		step.Action = fmt.Sprintf("%q is not a version", installation.Version)

		return step
	}

	switch semver.Compare("v"+installation.Version, "v"+release.Version) {
	case 0:
		step.Current = true
		step.Action = "already at " + release.Version

		return step
	case 1:
		// Refused rather than planned. A plan that moved a component backwards
		// would move a hub's database backwards too, and that has no path.
		step.Action = fmt.Sprintf("newer than %s, and a downgrade is not planned", release.Version)

		return step
	}

	asset, found := m.assetFor(installation, release)

	switch installation.Owner {
	case Deb:
		if !found {
			step.Action = fmt.Sprintf("%s has no .deb package for %s on %s", release.Tag, installation.Component, m.arch())

			return step
		}
		step.Target = release.Version
		step.Asset, step.Size, step.Changes = asset.Name, asset.Size, true
		step.Action = "sudo apt install ./" + asset.Name

	case Homebrew:
		// What brew installs is what the tap carries — the latest release,
		// not necessarily the one named here — so the step claims no target
		// version, leaving Target a version or nothing for whatever reads the
		// JSON.
		step.Changes = true
		if installation.Component == App {
			// The app is a cask, not a formula, and is upgraded as one.
			step.Action = "brew upgrade --cask " + installation.Package
		} else {
			step.Action = "brew upgrade " + installation.Package
		}

	case Container:
		step.Action = fmt.Sprintf("a container: run a new one from the image tagged %s", release.Version)

		return step

	case Unmanaged:
		if !found {
			step.Action = fmt.Sprintf("%s has no package for %s on %s", release.Tag, installation.Component, m.platform())

			return step
		}
		step.Asset, step.Size = asset.Name, asset.Size
		verb := "unpack"
		if installation.Component == App {
			verb = "install"
		}
		step.Action = fmt.Sprintf("manual update: %s %s at %s (not package-managed)", verb, asset.Name, installation.Path)

		return step
	}

	step.Restarts, step.Cost = m.restarts(installation)
	// A Homebrew daemon's settings are carried into its environment file
	// before it moves, and the operator agrees to that with the rest.
	if daemon, found := daemons[installation.Component]; found && installation.Owner == Homebrew {
		if carry := strings.TrimPrefix(m.brewPreview(daemon), "; "); carry != "" {
			step.Cost = strings.TrimPrefix(step.Cost+", "+carry, ", ")
		}
	}

	return step
}

// restarts is the service a moved daemon is restarted through, and what that
// costs. Nothing when no service runs it: restart leaves such a daemon alone.
func (m Machine) restarts(installation Installation) (service, cost string) {
	if installation.Component == ClaudeDesktop && installation.Owner == Homebrew {
		return "brew service if running", ""
	}
	if installation.Component != Node && installation.Component != Hubd {
		return "", ""
	}

	switch service := installation.Service; {
	case service != nil && service.Active != "":
		service := string(service.Active) + " service"
		if installation.Component == Node {
			return service, "ends running terminals"
		}

		return service, "database backed up first"
	case service == nil && installation.Owner == Homebrew:
		if installation.Component == Node {
			return "brew service if running", "ends running terminals"
		}

		return "brew service if running", "database backed up first"
	}

	return "", ""
}

// assetFor is the file on a release that this installation would move to,
// named the way the release names it.
//
// The naming is `packaging/`'s and this has to agree with it: a .deb is
// `<package>_<version>_<arch>.deb`, a tarball `<name>_<version>_<os>_<arch>.tar.gz`,
// and the app's .deb carries its os as well.
func (m Machine) assetFor(installation Installation, release Release) (Asset, bool) {
	var want string

	switch {
	case installation.Component == App && installation.Owner == Deb:
		want = fmt.Sprintf("distributed-app_%s_%s.deb", release.Version, m.platform())
	case installation.Component == App:
		// On macOS the app ships as a disk image, which is what a person
		// installs from and what the cask downloads.
		want = fmt.Sprintf("distributed-app_%s_%s.dmg", release.Version, m.platform())
	case installation.Owner == Deb:
		// nfpm spells a pre-release `7.3.0~alpha.0`, and the release page,
		// which allows no `~`, serves it as `7.3.0.alpha.0`.
		version := strings.Replace(release.Version, "-", ".", 1)
		want = fmt.Sprintf("distributed-%s_%s_%s.deb", installation.Component, version, m.arch())
	default:
		want = fmt.Sprintf("distributed-%s_%s_%s.tar.gz", installation.Component, release.Version, m.platform())
	}

	for _, asset := range release.Assets {
		if asset.Name == want {
			return asset, true
		}
	}

	return Asset{}, false
}

// leftAlone is the hub's other nodes, which an update of this machine does not
// reach.
func leftAlone(m Machine, installations []Installation, fleet []hubNode) []Aside {
	// A credential that cannot be read means this node cannot be told apart
	// from the rest; the fleet is still listed, with this node possibly in it,
	// and the checks already report the unreadable credential on its own.
	nodeID, _ := m.enrolledID(find(installations, Node))

	var out []Aside
	for _, node := range fleet {
		if node.ID == nodeID {
			continue
		}
		state := "not connected"
		if node.Connected {
			state = "connected"
		}
		out = append(out, Aside{Name: "node " + node.ID, Why: fmt.Sprintf("%s, at %s", state, orUnknown(node.Version))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out
}

func orUnknown(version string) string {
	if version == "" {
		return "an unknown version"
	}

	return version
}

// PlanUpdateWithHub is PlanUpdate with the hub's other nodes named as left
// alone, when a hub was asked.
//
// The fleet is the only thing the hub contributes to a plan, and it is here for
// one reason: "this machine is current" must never read as "the fleet is". A
// hub that cannot be reached, or will not list its nodes, leaves the plan
// complete and says so in what the plan leaves alone, rather than failing the
// plan for something it never needed.
func PlanUpdateWithHub(ctx context.Context, m Machine, installations []Installation, release Release, hub Hub) Plan {
	plan := planHosts(ctx, m, installations, release, hub)

	containers := DiscoverContainers(ctx, m)
	plan.Steps = append(plan.Steps, containerSteps(containers, release)...)
	if containers.Trouble != "" {
		plan.LeftAlone = append(plan.LeftAlone, Aside{Name: "containers", Why: "could not be listed: " + containers.Trouble})
	}

	return plan
}

// planHosts is the plan for what is installed on this machine, and the
// fleet's other nodes it leaves alone when a hub was asked.
func planHosts(ctx context.Context, m Machine, installations []Installation, release Release, hub Hub) Plan {
	if hub.URL == "" {
		return PlanUpdate(m, installations, release, nil)
	}

	fleet, err := listFleet(ctx, hub)
	if err != nil {
		// The plan is complete without the fleet; what is missing is one line
		// in what it leaves alone, and that line says why.
		plan := PlanUpdate(m, installations, release, nil)
		plan.LeftAlone = append(plan.LeftAlone, Aside{Name: "other nodes", Why: "could not be listed: " + err.Error()})

		return plan
	}

	return PlanUpdate(m, installations, release, fleet)
}

// listFleet logs in, lists, and logs out, whichever way the middle goes.
func listFleet(ctx context.Context, hub Hub) ([]hubNode, error) {
	client, err := logIn(ctx, hub)
	if err != nil {
		return nil, err
	}
	defer client.close(ctx)

	return client.nodes(ctx)
}
