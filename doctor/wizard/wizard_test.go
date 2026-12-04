package wizard_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor/wizard"
)

// The questions, their order and what they accept, with no terminal in sight.

func linux() wizard.Machine {
	return wizard.Machine{SystemHome: "/var/lib/distributed", TPM: true, AppAvailable: true, UserManager: true}
}

func mac() wizard.Machine {
	m := linux()
	m.MacOS = true
	m.TPM = false

	return m
}

func TestTheStepsEachSetOfAnswersLeadsTo(t *testing.T) {
	for name, tc := range map[string]struct {
		machine wizard.Machine
		answer  func(a *wizard.Answers, m wizard.Machine)
		want    []wizard.Step
	}{
		// Five answers for everything on a hub that stays local.
		"everything, only this machine": {
			machine: linux(),
			answer:  func(*wizard.Answers, wizard.Machine) {},
			want:    []wizard.Step{wizard.What, wizard.Reach, wizard.Pass, wizard.Relay, wizard.Scope, wizard.Dir, wizard.Linger},
		},
		"everything, reached from outside, with a public relay": {
			machine: linux(),
			answer:  func(a *wizard.Answers, _ wizard.Machine) { a.SetReach(wizard.Remote) },
			want: []wizard.Step{
				wizard.What, wizard.Reach, wizard.URLs, wizard.Pass, wizard.Relay, wizard.RelayHost,
				wizard.Scope, wizard.Dir, wizard.Linger,
			},
		},
		"everything, with the relay off": {
			machine: linux(),
			answer: func(a *wizard.Answers, _ wizard.Machine) {
				a.SetReach(wizard.Remote)
				a.Relay = wizard.Off
			},
			want: []wizard.Step{
				wizard.What, wizard.Reach, wizard.URLs, wizard.Pass, wizard.Relay,
				wizard.Scope, wizard.Dir, wizard.Linger,
			},
		},
		"a node that joins a hub elsewhere, as its own user": {
			machine: linux(),
			answer: func(a *wizard.Answers, m wizard.Machine) {
				a.Mode, a.Pieces = wizard.Choose, []string{"node"}
				a.SetScope(wizard.System, m)
			},
			want: []wizard.Step{wizard.What, wizard.Pieces, wizard.Scope, wizard.Dir, wizard.Enroll},
		},
		"a hub on its own": {
			machine: linux(),
			answer: func(a *wizard.Answers, _ wizard.Machine) {
				a.Mode, a.Pieces = wizard.Choose, []string{"hub"}
			},
			want: []wizard.Step{wizard.What, wizard.Pieces, wizard.Reach, wizard.Pass, wizard.Relay},
		},
		"the app alone": {
			machine: linux(),
			answer: func(a *wizard.Answers, _ wizard.Machine) {
				a.Mode, a.Pieces = wizard.Choose, []string{"app"}
			},
			want: []wizard.Step{wizard.What, wizard.Pieces},
		},
		"everything on macOS": {
			machine: mac(),
			answer:  func(*wizard.Answers, wizard.Machine) {},
			want:    []wizard.Step{wizard.What, wizard.Reach, wizard.Pass, wizard.Relay, wizard.Dir},
		},
		"a node on macOS": {
			machine: mac(),
			answer: func(a *wizard.Answers, _ wizard.Machine) {
				a.Mode, a.Pieces = wizard.Choose, []string{"node"}
			},
			want: []wizard.Step{wizard.What, wizard.Pieces, wizard.Dir, wizard.Enroll},
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := wizard.New(tc.machine)
			tc.answer(a, tc.machine)

			if got := wizard.Steps(tc.machine, a); !slices.Equal(got, tc.want) {
				t.Errorf("steps %v, want %v", got, tc.want)
			}
		})
	}
}

// The relay follows who reaches the hub until the operator picks one.
func TestTheRelayFollowsWhoReachesTheHub(t *testing.T) {
	a := wizard.New(linux())
	if a.Relay != wizard.Local {
		t.Errorf("a local hub starts with the relay %q", a.Relay)
	}

	a.SetReach(wizard.Remote)
	if a.Relay != wizard.Public {
		t.Errorf("a hub others reach has the relay %q", a.Relay)
	}

	a.Relay = wizard.Off
	a.SetReach(wizard.Remote)
	if a.Relay != wizard.Off {
		t.Errorf("answering the same reach again moved the relay to %q", a.Relay)
	}
}

// A node that runs as its own user can only write under its home, so the
// directory moves there with it, and back.
func TestTheProjectDirectoryFollowsTheScope(t *testing.T) {
	m := linux()
	a := wizard.New(m)
	if a.ProjectDir != "~/projects" {
		t.Fatalf("precondition: the default is %q", a.ProjectDir)
	}

	a.SetScope(wizard.System, m)
	if a.ProjectDir != "/var/lib/distributed/projects" {
		t.Errorf("a system node keeps checkouts in %q", a.ProjectDir)
	}

	a.SetScope(wizard.User, m)
	if a.ProjectDir != "~/projects" {
		t.Errorf("back as the operator, checkouts are in %q", a.ProjectDir)
	}

	a.ProjectDir = "/srv/code"
	a.SetScope(wizard.System, m)
	if a.ProjectDir != "/srv/code" {
		t.Errorf("a directory the operator typed was replaced with %q", a.ProjectDir)
	}
}

func TestTheValidators(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"an https hub":             {wizard.CheckPublicURL("https://hub.example.com"), ""},
		"an https hub with slash":  {wizard.CheckPublicURL("https://hub.example.com/"), ""},
		"an http hub":              {wizard.CheckPublicURL("http://hub.example.com"), "needs to be an https:// address"},
		"a hub with a path":        {wizard.CheckPublicURL("https://hub.example.com/x"), "needs to be an https:// address"},
		"no hub":                   {wizard.CheckPublicURL(""), "needs to be an https:// address"},
		"no origin":                {wizard.CheckOrigin(""), ""},
		"an https origin":          {wizard.CheckOrigin("https://app.example.com"), ""},
		"an http origin":           {wizard.CheckOrigin("http://app.example.com"), "needs to be an https:// origin"},
		"no password":              {wizard.CheckPassword(""), "Type a password."},
		"a leading space":          {wizard.CheckPassword(" hunter2"), "cannot start or end with a space"},
		"a trailing space":         {wizard.CheckPassword("hunter2 "), "cannot start or end with a space"},
		"a space inside":           {wizard.CheckPassword("hunter 2"), ""},
		"a password":               {wizard.CheckPassword("hunter2"), ""},
		"the same twice":           {wizard.CheckAgain("hunter2", "hunter2"), ""},
		"two passwords":            {wizard.CheckAgain("hunter2", "hunter3"), "The two passwords differ."},
		"nothing picked":           {wizard.CheckPieces(nil), "Pick at least one."},
		"a relay domain":           {wizard.CheckRelayHost("relay.example.com", "https://hub.example.com", ""), ""},
		"a relay with a port":      {wizard.CheckRelayHost("relay.example.com:8443", "https://hub.example.com", ""), ""},
		"an uppercase relay":       {wizard.CheckRelayHost("Relay.example.com", "https://hub.example.com", ""), "lowercase domain"},
		"a single-label relay":     {wizard.CheckRelayHost("relay", "https://hub.example.com", ""), "lowercase domain"},
		"a hub inside the relay":   {wizard.CheckRelayHost("example.com", "https://hub.example.com", ""), "The hub at hub.example.com sits inside example.com. Pick a domain the hub is not under, like relay.example.com."},
		"the app inside the relay": {wizard.CheckRelayHost("apps.example.com", "https://hub.example.com", "https://x.apps.example.com"), "x.apps.example.com sits inside apps.example.com"},
		"hubd refuses a port":      {wizard.CheckRelayHost("relay.example.com:0", "https://hub.example.com", ""), "hubd refuses it"},
		"a user checkout dir":      {wizard.CheckProjectDir("~/projects", wizard.User, "/var/lib/distributed"), ""},
		"an absolute dir":          {wizard.CheckProjectDir("/srv/code", wizard.User, "/var/lib/distributed"), ""},
		"no dir":                   {wizard.CheckProjectDir(" ", wizard.User, "/var/lib/distributed"), "Name a directory"},
		"a relative dir":           {wizard.CheckProjectDir("projects", wizard.User, "/var/lib/distributed"), "Use a full path"},
		"a system dir in its home": {wizard.CheckProjectDir("/var/lib/distributed/projects", wizard.System, "/var/lib/distributed"), ""},
		"a system dir elsewhere":   {wizard.CheckProjectDir("~/projects", wizard.System, "/var/lib/distributed"), "can only write under /var/lib/distributed"},
		"a system dir beside it":   {wizard.CheckProjectDir("/var/lib/distributed-x", wizard.System, "/var/lib/distributed"), "can only write under"},
	} {
		t.Run(name, func(t *testing.T) {
			switch {
			case tc.want == "" && tc.err != nil:
				t.Errorf("refused: %v", tc.err)
			case tc.want != "" && (tc.err == nil || !strings.Contains(tc.err.Error(), tc.want)):
				t.Errorf("got %v, want %q", tc.err, tc.want)
			}
		})
	}
}

func TestAnEnrolLineIsReadForItsHubAndToken(t *testing.T) {
	hub, token, err := wizard.EnrolLine(
		"distributed-node enroll --hub wss://hub.example.com/enroll --enroll-token enr_abc123 --project-dir ~/p",
	)
	if err != nil || hub != "wss://hub.example.com/enroll" || token != "enr_abc123" {
		t.Errorf("read %q %q %v", hub, token, err)
	}

	if _, _, err := wizard.EnrolLine("--hub=ws://127.0.0.1:29300/enroll --enroll-token=enr_x"); err != nil {
		t.Errorf("the = spelling is refused: %v", err)
	}

	for _, line := range []string{"", "--hub https://hub.example.com --enroll-token enr_x", "--hub wss://h --enroll-token abc"} {
		if _, _, err := wizard.EnrolLine(line); err == nil || !strings.Contains(err.Error(), "Nodes → Add node") {
			t.Errorf("%q: got %v", line, err)
		}
	}
}

func TestThePiecesSayWhatIsAlreadyHere(t *testing.T) {
	m := linux()
	m.Installed = map[wizard.Piece]string{wizard.Node: "7.15.0"}
	a := wizard.New(m)
	a.Mode = wizard.Choose

	options := a.Fields(m, wizard.Pieces)[0].Question.Options
	if len(options) != 3 || !strings.HasSuffix(options[1].Desc, "installed 7.15.0 · reconfigure") {
		t.Errorf("options %+v", options)
	}
	if strings.Contains(options[0].Desc, "installed") {
		t.Errorf("the hub is tagged installed: %+v", options[0])
	}
}

// The second password is held to the first, whatever order they were typed.
func TestTheSecondPasswordIsHeldToTheFirst(t *testing.T) {
	a := wizard.New(linux())
	fields := a.Fields(linux(), wizard.Pass)
	a.Password = "hunter2"
	if err := fields[1].Question.Validate("hunter3"); err == nil {
		t.Error("a different second password is accepted")
	}
	if err := fields[1].Question.Validate("hunter2"); err != nil {
		t.Errorf("the same password is refused: %v", err)
	}
}

func rows(r []wizard.Row) string {
	var lines []string
	for _, row := range r {
		lines = append(lines, strings.TrimSpace(row.Key+" "+row.Value+" "+row.Cost))
	}

	return strings.Join(lines, "\n")
}

func TestTheReview(t *testing.T) {
	for name, tc := range map[string]struct {
		machine func() wizard.Machine
		answer  func(a *wizard.Answers, m wizard.Machine)
		want    string
	}{
		"everything, only this machine": {
			machine: linux,
			answer:  func(*wizard.Answers, wizard.Machine) {},
			want: `install distributed-hubd, distributed-node, distributed-app 7.15.0 apt
hub system service, only this machine
hub database key sealed to this machine's TPM
relay http://*.proxy.distributed.localhost:29300
node user service, checkouts in ~/projects
node enrol with the hub on this machine
node start at boot`,
		},
		"everything, reached from outside": {
			machine: linux,
			answer: func(a *wizard.Answers, _ wizard.Machine) {
				a.SetReach(wizard.Remote)
				a.PublicURL, a.RelayHost, a.Linger = "https://hub.example.com", "relay.example.net", wizard.No
			},
			want: `install distributed-hubd, distributed-node, distributed-app 7.15.0 apt
hub system service, reached at https://hub.example.com
hub database key sealed to this machine's TPM
relay https://*.relay.example.net
node user service, checkouts in ~/projects
node enrol with the hub on this machine`,
		},
		"a node reconfigured, joining a hub elsewhere": {
			machine: func() wizard.Machine {
				m := linux()
				m.Installed = map[wizard.Piece]string{wizard.Node: "7.15.0"}

				return m
			},
			answer: func(a *wizard.Answers, m wizard.Machine) {
				a.Mode, a.Pieces = wizard.Choose, []string{"node"}
				a.SetScope(wizard.System, m)
				a.Enroll = "distributed-node enroll --hub wss://hub.example.com/enroll --enroll-token enr_x"
			},
			want: `node system service, checkouts in /var/lib/distributed/projects ends running terminals
node enrol with wss://hub.example.com/enroll`,
		},
		"no app in the release": {
			machine: func() wizard.Machine {
				m := linux()
				m.AppAvailable = false

				return m
			},
			answer: func(a *wizard.Answers, _ wizard.Machine) {
				a.Mode, a.Pieces = wizard.Choose, []string{"app"}
			},
			want: `app not in this release for this machine, so not installed`,
		},
		"everything on macOS": {
			machine: mac,
			answer:  func(a *wizard.Answers, _ wizard.Machine) { a.Relay = wizard.Off },
			want: `install distributed-hubd, distributed-node, distributed (cask) 7.15.0 brew
hub brew service, only this machine
hub database key in your login Keychain
relay off
node brew service, checkouts in ~/projects
node enrol with the hub on this machine`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := tc.machine()
			a := wizard.New(m)
			tc.answer(a, m)

			if got := rows(wizard.Review(m, a, "7.15.0")); got != tc.want {
				t.Errorf("review:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

// A release asked of a server in place of GitHub is named in the review; one
// asked of GitHub adds no row.
func TestTheReviewNamesAServerInPlaceOfGitHub(t *testing.T) {
	m := linux()
	a := wizard.New(m)
	if got := rows(wizard.Review(m, a, "7.15.0")); strings.Contains(got, "release from") {
		t.Errorf("a review of an install from GitHub names a server:\n%s", got)
	}

	m.Source = "http://127.0.0.1:8080"
	if got := rows(wizard.Review(m, a, "7.15.0")); !strings.Contains(got, "release from http://127.0.0.1:8080") {
		t.Errorf("the review does not name the server:\n%s", got)
	}
}

func TestWhatBlocksTheInstall(t *testing.T) {
	m := linux()
	a := wizard.New(m)
	if why := wizard.Blocked(m, a); why != "" {
		t.Errorf("a machine with everything is blocked: %s", why)
	}

	m = linux()
	m.TPM = false
	if why := wizard.Blocked(m, a); !strings.HasPrefix(why, "This machine has no TPM2.") {
		t.Errorf("no TPM: %q", why)
	}
	a.Mode, a.Pieces = wizard.Choose, []string{"node", "app"}
	if why := wizard.Blocked(m, a); why != "" {
		t.Errorf("no TPM blocks a machine with no hub: %s", why)
	}
	if why := wizard.Blocked(mac(), wizard.New(mac())); why != "" {
		t.Errorf("macOS keeps the hub's key in the Keychain, not a TPM: %s", why)
	}
}

// A piece already at the version is configured again and not reinstalled.
func TestAPieceAlreadyAtTheVersionIsNotInstalledAgain(t *testing.T) {
	m := linux()
	m.Installed = map[wizard.Piece]string{wizard.Node: "7.15.0", wizard.Hub: "7.14.0"}

	got := wizard.Install(m, wizard.New(m), "7.15.0")
	if !slices.Equal(got, []wizard.Piece{wizard.Hub, wizard.App}) {
		t.Errorf("installs %v", got)
	}
}

func TestWhatComesNext(t *testing.T) {
	m := linux()
	remote := func(a *wizard.Answers) {
		a.Mode, a.Pieces = wizard.Choose, []string{"hub"}
		a.SetReach(wizard.Remote)
		a.PublicURL = "https://hub.example.com"
	}
	for name, tc := range map[string]struct {
		machine wizard.Machine
		answer  func(a *wizard.Answers)
		want    string
	}{
		"everything":            {m, func(*wizard.Answers) {}, "open Distributed and sign in with the password you chose."},
		"the app alone":         {m, func(a *wizard.Answers) { a.Mode, a.Pieces = wizard.Choose, []string{"app"} }, "open Distributed and sign in."},
		"a remote hub":          {m, remote, "open https://hub.example.com and sign in with the password you chose."},
		"a local hub":           {m, func(a *wizard.Answers) { a.Mode, a.Pieces = wizard.Choose, []string{"hub"} }, "open the app and sign in with the password you chose."},
		"a node":                {m, func(a *wizard.Answers) { a.Mode, a.Pieces = wizard.Choose, []string{"node"} }, ""},
		"no app in the release": {wizard.Machine{TPM: true}, func(a *wizard.Answers) { a.Mode, a.Pieces = wizard.Choose, []string{"hub", "app"} }, "open the app and sign in with the password you chose."},
		"the app's origin": {m, func(a *wizard.Answers) {
			remote(a)
			a.Origin = "https://app.example.com"
		}, "open https://app.example.com and sign in with the password you chose."},
	} {
		t.Run(name, func(t *testing.T) {
			a := wizard.New(tc.machine)
			tc.answer(a)
			if got := wizard.Next(tc.machine, a); got != tc.want {
				t.Errorf("next %q, want %q", got, tc.want)
			}
		})
	}
}

// With no user manager answering, lingering is what starts one, so it is not
// asked about: it is done, and the review says so.
func TestWithNoUserManagerLingeringIsNotAsked(t *testing.T) {
	m := linux()
	m.UserManager = false
	a := wizard.New(m)
	a.Linger = wizard.No

	if slices.Contains(wizard.Steps(m, a), wizard.Linger) {
		t.Error("lingering is asked about with no user manager to keep")
	}
	if !a.Lingers(m) {
		t.Error("lingering is not turned on with no user manager")
	}
	if !strings.Contains(rows(wizard.Review(m, a, "7.15.0")), "node start at boot") {
		t.Errorf("the review does not say so:\n%s", rows(wizard.Review(m, a, "7.15.0")))
	}

	a.SetScope(wizard.System, m)
	if a.Lingers(m) {
		t.Error("a system node lingers")
	}
}

func TestARefusedReleaseBlocksTheInstall(t *testing.T) {
	m := mac()
	m.Refused = "brew installs 7.15.0, what the tap carries; --release v7.14.0 cannot be installed here."
	if why := wizard.Blocked(m, wizard.New(m)); why != m.Refused {
		t.Errorf("blocked with %q", why)
	}
}

// An Intel Mac has no app in the release: everything leaves it out, as on a
// Linux machine whose release has no .deb for it.
func TestAMacWithNoAppBuildLeavesItOut(t *testing.T) {
	m := mac()
	m.AppAvailable = false
	a := wizard.New(m)

	if slices.Contains(wizard.Install(m, a, "7.15.0"), wizard.App) {
		t.Error("the app is installed with no build of it")
	}
	if !strings.Contains(rows(wizard.Review(m, a, "7.15.0")), "app not in this release for this machine") {
		t.Errorf("the review:\n%s", rows(wizard.Review(m, a, "7.15.0")))
	}
	if next := wizard.Next(m, a); strings.Contains(next, "Distributed") {
		t.Errorf("next is %q, an app that is not installed", next)
	}
	a.Mode = wizard.Choose
	if app := a.Fields(m, wizard.Pieces)[0].Question.Options[2]; !strings.HasSuffix(app.Desc, "not available for this machine") {
		t.Errorf("the app is offered as %q", app.Desc)
	}
}

func TestThePiecesOffered(t *testing.T) {
	a := wizard.New(linux())
	a.Mode = wizard.Choose

	var ids, names []string
	for _, option := range a.Fields(linux(), wizard.Pieces)[0].Question.Options {
		ids, names = append(ids, option.ID), append(names, option.Name)
	}
	if !slices.Equal(ids, []string{"hub", "node", "app"}) || !slices.Equal(names, []string{"Hub", "Node", "Desktop app"}) {
		t.Errorf("the pieces offered are %v %v, want Hub, Node and App", ids, names)
	}
	if got := wizard.New(linux()).Chosen(); !slices.Equal(got, []wizard.Piece{wizard.Hub, wizard.Node, wizard.App}) {
		t.Errorf("Everything installs %v", got)
	}
}
