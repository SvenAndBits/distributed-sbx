// Package wizard is what `distributed-doctor install` asks, as plain data.
//
// Which questions a set of answers leads to, what makes an answer one the
// install can use, and what the review shows before anything is done. Nothing
// here reads a terminal or touches the machine: the front end draws the
// questions, the doctor carries the answers out, and this is what both agree
// on — so every path through the questions can be tested without either.
package wizard

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/doctor/ask"
	"github.com/SvenAndBits/distributed-sbx/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/hubd/relay"
)

// Piece is one thing the wizard can install.
type Piece string

// The pieces, in the order they are offered.
const (
	Hub  Piece = "hub"
	Node Piece = "node"
	App  Piece = "app"
)

// pieces is every piece, in the order they are offered and installed.
// "Everything" installs all of them, wired together on one machine.
var pieces = []Piece{Hub, Node, App}

// Step is one screen of questions.
type Step string

// The steps, in the order they come.
const (
	What      Step = "what"
	Pieces    Step = "pieces"
	Reach     Step = "reach"
	URLs      Step = "urls"
	Pass      Step = "pass"
	Relay     Step = "relay"
	RelayHost Step = "relayHost"
	Scope     Step = "scope"
	Dir       Step = "dir"
	Enroll    Step = "enroll"
	Linger    Step = "linger"
)

// The answers a choice can have, as the Answers fields hold them.
const (
	Everything = "all"
	Choose     = "pick"

	Local  = "local"
	Remote = "remote"

	Public = "public"
	Off    = "off"

	User   = "user"
	System = "system"

	Yes = "yes"
	No  = "no"
)

// Machine is what the wizard is told about the machine it asks for.
type Machine struct {
	// MacOS is a machine whose daemons are Homebrew's services: no scope to
	// choose and nothing to linger.
	MacOS bool

	// Installed is the version of each piece already here.
	Installed map[Piece]string

	// SystemHome is the directory a node that runs as its own user may write
	// to, and so the only place its checkouts can go.
	SystemHome string

	// GH is whether gh is installed and logged in, which every download needs.
	GH bool

	// TPM is whether this machine has a TPM2 to seal the hub's key to.
	TPM bool

	// IntelMac is whether this is an Intel Mac, where no node can run: a node
	// runs every topic in a microVM, and the sandbox runtime has no Intel
	// macOS build.
	IntelMac bool

	// AppAvailable is whether the release carries the app for this machine:
	// a .deb for its architecture on Linux, a disk image for it on macOS.
	AppAvailable bool

	// UserManager is whether the operator's systemd user manager answers.
	// Without one a node running as the operator has nothing to run it until
	// lingering starts one, so lingering is not asked about but done.
	UserManager bool

	// Refused is why the release asked for cannot be installed here, or "".
	Refused string
}

// Answers is everything the wizard asks. The zero value is not a start; New is.
type Answers struct {
	Mode   string
	Pieces []string

	Reach     string
	PublicURL string
	Origin    string

	Password string
	Again    string

	Relay     string
	RelayHost string

	Scope      string
	ProjectDir string
	Enroll     string
	Linger     string
}

// defaultProjectDir is where a node that runs as the operator keeps checkouts
// unless told otherwise.
const defaultProjectDir = "~/projects"

// New is the answers a machine starts from: everything, a hub only this
// machine reaches, a node that runs as the operator and starts at boot.
func New(m Machine) *Answers {
	a := &Answers{Mode: Everything, ProjectDir: defaultProjectDir, Linger: Yes}
	a.SetReach(Local)
	a.SetScope(User, m)

	return a
}

// SetReach answers who reaches the hub, and moves the relay to what suits
// that: on this machine for a hub only it reaches, public for one others do.
func (a *Answers) SetReach(reach string) {
	if reach == a.Reach {
		return
	}
	a.Reach = reach
	a.Relay = Local
	if reach == Remote {
		a.Relay = Public
	}
}

// SetScope answers who the node runs as, and moves the project directory to
// where that user can write when it is still the other one's default.
func (a *Answers) SetScope(scope string, m Machine) {
	if scope == a.Scope {
		return
	}
	a.Scope = scope
	systemDir := path.Join(m.SystemHome, "projects")
	switch {
	case scope == System && a.ProjectDir == defaultProjectDir:
		a.ProjectDir = systemDir
	case scope == User && a.ProjectDir == systemDir:
		a.ProjectDir = defaultProjectDir
	}
}

// Chosen is the pieces the answers install, in install order.
func (a *Answers) Chosen() []Piece {
	if a.Mode == Everything {
		return slices.Clone(pieces)
	}

	var chosen []Piece
	for _, piece := range pieces {
		if slices.Contains(a.Pieces, string(piece)) {
			chosen = append(chosen, piece)
		}
	}

	return chosen
}

// Has is whether a piece is chosen.
func (a *Answers) Has(piece Piece) bool {
	return slices.Contains(a.Chosen(), piece)
}

// Lingers is whether the node's user manager is kept running from boot: when
// asked for, and always where none runs yet, since then nothing else would
// start it.
func (a *Answers) Lingers(m Machine) bool {
	if m.MacOS || !a.Has(Node) || a.Scope != User {
		return false
	}

	return a.Linger == Yes || !m.UserManager
}

// NodeScope is the scope the node runs in: the operator's on macOS, where a
// Homebrew service is the only one.
func (a *Answers) NodeScope(m Machine) string {
	if m.MacOS {
		return User
	}

	return a.Scope
}

// Steps is every step these answers lead to, in order.
func Steps(m Machine, a *Answers) []Step {
	steps := []Step{What}
	if a.Mode == Choose {
		steps = append(steps, Pieces)
	}
	if a.Has(Hub) {
		steps = append(steps, Reach)
		if a.Reach == Remote {
			steps = append(steps, URLs)
		}
		steps = append(steps, Pass, Relay)
		if a.Relay == Public {
			steps = append(steps, RelayHost)
		}
	}
	if a.Has(Node) {
		if !m.MacOS {
			steps = append(steps, Scope)
		}
		steps = append(steps, Dir)
		if !a.Has(Hub) {
			steps = append(steps, Enroll)
		}
		if !m.MacOS && a.Scope == User && m.UserManager {
			steps = append(steps, Linger)
		}
	}

	return steps
}

// Field is one question of a step and where its answer goes: Answer for one
// value, Answers for a choice of several.
type Field struct {
	Question ask.Question
	Answer   *string
	Answers  *[]string
}

// Fields is what a step asks.
func (a *Answers) Fields(m Machine, step Step) []Field {
	switch step {
	case What:
		return []Field{{Answer: &a.Mode, Question: ask.Question{
			Kind: ask.Choice, Title: "What should this machine run?",
			Options: []ask.Option{
				{ID: Everything, Name: "Everything", Desc: "hub, node and desktop app, wired together on this machine"},
				{ID: Choose, Name: "Choose pieces", Desc: "e.g. a node that joins a hub elsewhere"},
			},
		}}}
	case Pieces:
		return []Field{{Answers: &a.Pieces, Question: ask.Question{
			Kind: ask.Choice, Title: "Which pieces?", Options: pieceOptions(m),
		}}}
	case Reach:
		return []Field{{Answer: &a.Reach, Question: ask.Question{
			Kind: ask.Choice, Title: "Who reaches this hub?",
			Options: []ask.Option{
				{ID: Local, Name: "Only this machine", Desc: "listens on 127.0.0.1; the desktop app and local nodes"},
				{ID: Remote, Name: "Other machines and browsers too", Desc: "behind your reverse proxy, with an https:// address"},
			},
		}}}
	case URLs:
		return []Field{
			{Answer: &a.PublicURL, Question: ask.Question{
				Kind: ask.Value, Title: "Hub address", Placeholder: "https://hub.example.com", Validate: CheckPublicURL,
			}},
			{Answer: &a.Origin, Question: ask.Question{
				Kind: ask.Value, Title: "App served at", Placeholder: "https://app.example.com  (optional)", Validate: CheckOrigin,
			}},
		}
	case Pass:
		return []Field{
			{Answer: &a.Password, Question: ask.Question{Kind: ask.Secret, Title: "Choose the hub's password", Validate: CheckPassword}},
			{Answer: &a.Again, Question: ask.Question{Kind: ask.Secret, Title: "Again", Validate: func(again string) error {
				return CheckAgain(a.Password, again)
			}}},
		}
	case Relay:
		return []Field{{Answer: &a.Relay, Question: ask.Question{
			Kind: ask.Choice, Title: "Relay for topic apps",
			Options: []ask.Option{
				{ID: Local, Name: "On this machine", Desc: "http://<name>." + LocalRelayHost()},
				{ID: Public, Name: "Public", Desc: "https, needs wildcard DNS and a wildcard certificate"},
				{ID: Off, Name: "Off"},
			},
		}}}
	case RelayHost:
		return []Field{{Answer: &a.RelayHost, Question: ask.Question{
			Kind: ask.Value, Title: "Relay domain", Placeholder: "relay.example.com",
			Validate: func(host string) error { return CheckRelayHost(host, a.PublicURL, a.Origin) },
		}}}
	case Scope:
		return []Field{{Answer: &a.Scope, Question: ask.Question{
			Kind: ask.Choice, Title: "Run the node as",
			Options: []ask.Option{
				{ID: User, Name: "You", Desc: "your ssh keys, gh login and checkouts are there (recommended)"},
				{ID: System, Name: "Its own user", Desc: "for a machine that is a node and nothing else"},
			},
		}}}
	case Dir:
		return []Field{{Answer: &a.ProjectDir, Question: ask.Question{
			Kind: ask.Value, Title: "Where do checkouts go?", Placeholder: defaultProjectDir,
			Validate: func(dir string) error { return CheckProjectDir(dir, a.NodeScope(m), m.SystemHome) },
		}}}
	case Enroll:
		return []Field{{Answer: &a.Enroll, Question: ask.Question{
			Kind: ask.Value, Title: "Join a hub", Placeholder: "paste the line from Nodes → Add node",
			Validate: func(line string) error {
				_, _, err := EnrolLine(line)

				return err
			},
		}}}
	case Linger:
		return []Field{{Answer: &a.Linger, Question: ask.Question{
			Kind: ask.Choice, Title: "Start the node when the machine boots?",
			Options: []ask.Option{
				{ID: Yes, Name: "Yes", Desc: "even before you log in"},
				{ID: No, Name: "No", Desc: "when you log in"},
			},
		}}}
	}

	return nil
}

// pieceOptions are the pieces, each already here tagged with its version, and
// the app tagged when the release has none for this machine.
func pieceOptions(m Machine) []ask.Option {
	names := map[Piece][2]string{
		Hub:  {"Hub", "the server the app talks to; one per fleet"},
		Node: {"Node", "runs sandboxes on this machine"},
		App:  {"Desktop app", "the hub's app in a window"},
	}

	options := make([]ask.Option, 0, len(pieces))
	for _, piece := range pieces {
		desc := names[piece][1]
		if version := m.Installed[piece]; version != "" {
			desc += "  installed " + version + " · reconfigure"
		}
		if (piece == App && !m.AppAvailable) || (piece == Node && m.IntelMac) {
			desc += "  not available for this machine"
		}
		options = append(options, ask.Option{ID: string(piece), Name: names[piece][0], Desc: desc})
	}

	return options
}

// LocalRelayHost is the relay on this machine: below .localhost, which a
// browser trusts over plain http, on the hub's own port.
func LocalRelayHost() string {
	_, port, _ := net.SplitHostPort(api.DefaultAddr)

	return "proxy.distributed.localhost:" + port
}

// CheckPieces refuses a choice of nothing.
func CheckPieces(chosen []string) error {
	if len(chosen) == 0 {
		return errors.New("Pick at least one.") //nolint:staticcheck // shown to the operator as a sentence
	}

	return nil
}

// CheckPublicURL is the hub's outside address: https, a host and nothing else.
func CheckPublicURL(address string) error {
	if !httpsOrigin(address) {
		return errors.New("The hub address needs to be an https:// address, like https://hub.example.com.") //nolint:staticcheck // shown to the operator as a sentence
	}

	return nil
}

// CheckOrigin is where the app is served from, when it is served elsewhere.
func CheckOrigin(origin string) error {
	if strings.TrimSpace(origin) != "" && !httpsOrigin(origin) {
		return errors.New("The app address needs to be an https:// origin, like https://app.example.com.") //nolint:staticcheck // shown to the operator as a sentence
	}

	return nil
}

// httpsOrigin is an https:// address with a host and at most a trailing slash.
func httpsOrigin(address string) bool {
	parsed, err := url.Parse(strings.TrimSpace(address))

	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil &&
		(parsed.Path == "" || parsed.Path == "/") && parsed.RawQuery == "" && parsed.Fragment == ""
}

// CheckPassword refuses no password, and one with space at either end.
func CheckPassword(password string) error {
	if password == "" {
		return errors.New("Type a password.") //nolint:staticcheck // shown to the operator as a sentence
	}
	// hubd reads the password as a line with its ends trimmed, so a space at
	// either end would be set as a password nobody typed.
	if strings.TrimSpace(password) != password {
		return errors.New("The password cannot start or end with a space.") //nolint:staticcheck // shown to the operator as a sentence
	}

	return nil
}

// CheckAgain is the password typed a second time.
func CheckAgain(password, again string) error {
	if password != again {
		return errors.New("The two passwords differ.") //nolint:staticcheck // shown to the operator as a sentence
	}

	return nil
}

// relayName is a lowercase domain name of two labels or more, with an
// optional port.
var relayName = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+(:[0-9]+)?$`)

// CheckRelayHost is the public relay's domain, which the hub's own addresses
// must not sit inside — and then whatever hubd itself would refuse.
func CheckRelayHost(host, publicURL, origin string) error {
	host = strings.TrimSpace(host)
	if !relayName.MatchString(host) {
		return errors.New("Use a lowercase domain name, like relay.example.com.") //nolint:staticcheck // shown to the operator as a sentence
	}

	name := strings.Split(host, ":")[0]
	for _, address := range []string{publicURL, origin} {
		parsed, err := url.Parse(strings.TrimSpace(address))
		if err != nil {
			continue
		}
		if hub := strings.ToLower(parsed.Hostname()); hub != "" && (hub == name || strings.HasSuffix(hub, "."+name)) {
			return fmt.Errorf("The hub at %s sits inside %s. Pick a domain the hub is not under, like relay.%s.", hub, name, name) //nolint:staticcheck // shown to the operator as a sentence
		}
	}

	var origins []string
	if strings.TrimSpace(origin) != "" {
		origins = []string{strings.TrimSpace(origin)}
	}
	if err := (relay.Config{Host: host, Scheme: "https"}).Check(strings.TrimSpace(publicURL), origins); err != nil {
		return fmt.Errorf("hubd refuses it: %w", err)
	}

	return nil
}

// CheckProjectDir is where the node keeps checkouts: an absolute path or one
// under ~, and for a node that runs as its own user, under the one directory
// its unit lets it write to.
func CheckProjectDir(dir, scope, systemHome string) error {
	dir = strings.TrimSpace(dir)
	switch {
	case dir == "":
		return errors.New("Name a directory; it is created if missing.") //nolint:staticcheck // shown to the operator as a sentence
	case scope == System && !strings.HasPrefix(path.Clean(dir)+"/", systemHome+"/"):
		return fmt.Errorf("A node that runs as its own user can only write under %s.", systemHome) //nolint:staticcheck // shown to the operator as a sentence
	case dir != "~" && !strings.HasPrefix(dir, "~/") && !path.IsAbs(dir):
		return errors.New("Use a full path, like ~/projects.") //nolint:staticcheck // shown to the operator as a sentence
	}

	return nil
}

// enrolHub and enrolToken are the two flags an enrol line carries.
var (
	enrolHub   = regexp.MustCompile(`--hub[\s=]+(wss?://\S+)`)
	enrolToken = regexp.MustCompile(`--enroll-token[\s=]+(enr_\S+)`)
)

// EnrolLine is the hub and the token out of the line a hub's Nodes screen
// shows.
func EnrolLine(line string) (hub, token string, err error) {
	h, t := enrolHub.FindStringSubmatch(line), enrolToken.FindStringSubmatch(line)
	if h == nil || t == nil {
		return "", "", errors.New("That is not an enrol line. Copy it from the app: Nodes → Add node.") //nolint:staticcheck // shown to the operator as a sentence
	}

	return h[1], t[1], nil
}

// Row is one line of the review: what, and what it costs when it costs
// something.
type Row struct {
	Key   string
	Value string
	Cost  string
}

// Review is what the install will do, as the operator reads it before saying
// yes.
func Review(m Machine, a *Answers, version string) []Row {
	manager, names := "apt", map[Piece]string{Hub: "distributed-hubd", Node: "distributed-node", App: "distributed-app"}
	if m.MacOS {
		manager, names[App] = "brew", "distributed (cask)"
	}

	var rows []Row
	var fresh []string
	for _, piece := range Install(m, a, version) {
		fresh = append(fresh, names[piece])
	}
	if len(fresh) > 0 {
		rows = append(rows, Row{Key: "install", Value: strings.Join(fresh, ", ") + " " + version, Cost: manager})
	}
	if a.Has(App) && !m.AppAvailable {
		rows = append(rows, Row{Key: "app", Value: "not in this release for this machine, so not installed"})
	}

	if a.Has(Hub) {
		service, reached := "system service", "only this machine"
		if m.MacOS {
			service = "brew service"
		}
		if a.Reach == Remote {
			reached = "reached at " + strings.TrimSpace(a.PublicURL)
		}
		key := "database key sealed to this machine's TPM"
		if m.MacOS {
			key = "database key in your login Keychain"
		}
		rows = append(rows,
			Row{Key: "hub", Value: service + ", " + reached},
			Row{Key: "hub", Value: key},
			Row{Key: "relay", Value: relayRow(a)})
	}

	if a.Has(Node) {
		service := a.NodeScope(m) + " service"
		if m.MacOS {
			service = "brew service"
		}
		cost := ""
		if m.Installed[Node] != "" {
			cost = "ends running terminals"
		}
		rows = append(rows, Row{Key: "node", Value: service + ", checkouts in " + strings.TrimSpace(a.ProjectDir), Cost: cost})

		enrol := "enrol with the hub on this machine"
		if !a.Has(Hub) {
			hub, _, _ := EnrolLine(a.Enroll)
			enrol = "enrol with " + hub
		}
		rows = append(rows, Row{Key: "node", Value: enrol})
		if a.Lingers(m) {
			rows = append(rows, Row{Key: "node", Value: "start at boot"})
		}
	}

	return rows
}

// relayRow is where topic apps are served from, for the review.
func relayRow(a *Answers) string {
	switch a.Relay {
	case Local:
		return "http://*." + LocalRelayHost()
	case Public:
		return "https://*." + strings.TrimSpace(a.RelayHost)
	}

	return "off"
}

// Install is the chosen pieces that need their package installed: every one
// not already here at the version being installed, and the app only where the
// release carries it.
func Install(m Machine, a *Answers, version string) []Piece {
	var install []Piece
	for _, piece := range a.Chosen() {
		if piece == App && !m.AppAvailable {
			continue
		}
		if m.Installed[piece] == version {
			continue
		}
		install = append(install, piece)
	}

	return install
}

// Blocked is why the install cannot go ahead, or "".
func Blocked(m Machine, a *Answers) string {
	if m.Refused != "" {
		return m.Refused
	}
	if !m.GH {
		if m.MacOS {
			return "Install gh and log in: brew install gh && gh auth login"
		}

		return "Install gh and log in: sudo apt install gh && gh auth login"
	}
	if a.Has(Node) && m.IntelMac {
		return "A node needs Apple Silicon on a Mac; choose the hub only on this machine."
	}
	if a.Has(Hub) && !m.MacOS && !m.TPM {
		return "This machine has no TPM2. The hub encrypts its database with it, so the hub cannot run here."
	}

	return ""
}

// Next is what the operator does once the install is done, or "" when there is
// nothing left for them to open.
func Next(m Machine, a *Answers) string {
	signIn := "sign in"
	if a.Has(Hub) {
		signIn = "sign in with the password you chose"
	}

	switch {
	case a.Has(App) && m.AppAvailable:
		return "open Distributed and " + signIn + "."
	case a.Has(Hub) && a.Reach == Remote:
		where := strings.TrimSpace(a.Origin)
		if where == "" {
			where = strings.TrimSpace(a.PublicURL)
		}

		return "open " + where + " and " + signIn + "."
	case a.Has(Hub):
		return "open the app and " + signIn + "."
	}

	return ""
}
