package doctor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/doctor/ask"
	"github.com/SvenAndBits/distributed-sbx/v2/doctor/wizard"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The repairs fix can make, and how each is carried out.
//
// A check names the repair with a Remedy and nothing more. What carrying it out
// takes is worked out here, in the operator's process, from the installation it
// is about: a system daemon's findings come from the privileged check as JSON,
// which carries a name but not a function, and the operator's process is the
// one that can reach both scopes' managers. What needs root is then a program
// run through sudo — `systemctl`, `install -d`, a daemon's own verb, this
// doctor's hidden ones — and never this process being root.

// Remedy names a repair fix can carry out.
type Remedy string

// The repairs fix can carry out.
const (
	AuthorizeClaudeKeychain Remedy = "authorize-claude-keychain"
	StartNode               Remedy = "start-node"
	RestartNode             Remedy = "restart-node"
	StartHub                Remedy = "start-hub"
	RestartHub              Remedy = "restart-hub"
	MakeProjectDir          Remedy = "make-project-dir"
	SetProjectDir           Remedy = "set-project-dir"
	EnrollNode              Remedy = "enroll-node"
	BackUpDatabase          Remedy = "back-up-database"
	ChooseScope             Remedy = "choose-scope"
	CarryBrewEnv            Remedy = "carry-brew-env"
	RestoreHubConfiguration Remedy = "restore-hub-configuration"
	JoinKVMGroup            Remedy = "join-kvm-group"
	EnableDelayAccounting   Remedy = "enable-delay-accounting"
)

// remedyOrder is the order fix carries repairs out in, whatever order the
// findings came in: which unit runs before what it reads, the node's
// configuration first — a Homebrew daemon's settings into the file it reads
// before anything restarts it — the database copied before a hub is restarted onto
// it, and the hub up before the node enrols with it or dials it.
var remedyOrder = []Remedy{
	CarryBrewEnv, ChooseScope, RestoreHubConfiguration, SetProjectDir, MakeProjectDir,
	BackUpDatabase, StartHub, RestartHub,
	EnrollNode, StartNode, RestartNode, JoinKVMGroup, EnableDelayAccounting, AuthorizeClaudeKeychain,
}

// attach fills in, for every repair that names a Remedy, what fix needs to
// carry it out. A repair whose installation says too little to act on is left
// without, and is the operator's to make.
func (m Machine) attach(ctx context.Context, report Report) {
	for _, result := range report.Results {
		if result.Repair == nil || result.Repair.Remedy == "" {
			continue
		}

		// The privileged child's report is read, not trusted: one that left
		// the installation out, or its service, names nothing to act on.
		// Homebrew settings and Keychain authorization need no service scope.
		installation, found := report.installation(result.Component)
		if !found || (installation.Service == nil && result.Repair.Remedy != CarryBrewEnv &&
			result.Repair.Remedy != AuthorizeClaudeKeychain) {
			continue
		}

		m.remedy(ctx, result.Repair, installation, report)
	}
}

// installation is the report's installation of a component.
func (r Report) installation(component Component) (Installation, bool) {
	for _, installation := range r.Installations {
		if installation.Component == component {
			return installation, true
		}
	}

	return Installation{}, false
}

// remedy fills in one repair: the plan's line, the line once done, the
// report's phrase, the question when there is one, and Apply.
func (m Machine) remedy(ctx context.Context, r *Repair, installation Installation, report Report) {
	if r.Remedy == AuthorizeClaudeKeychain {
		m.attachClaudeRepair(ctx, r, installation)
		return
	}
	component := installation.Component
	noun := componentName(component)
	if r.Remedy == CarryBrewEnv {
		daemon := daemons[component]
		r.Step = "copy the " + noun + "'s Homebrew settings into its environment file"
		r.Done, r.Fix = noun+" settings copied", "copies them"
		r.Apply = func(_ context.Context, m Machine) error {
			_, err := m.carryBrewSettings(daemon)

			return err
		}

		return
	}

	scope := installation.Service.Active

	switch r.Remedy {
	case RestoreHubConfiguration:
		path, trouble := m.databaseFor(installation.Service)
		if trouble != "" {
			return
		}
		r.Step = "restore accepted hub configuration in the environment file and restart hubd"
		r.Done, r.Fix = "accepted hub configuration restored", "restores accepted values and restarts hubd"
		r.Apply = func(ctx context.Context, m Machine) error {
			if scope == setup.System {
				self, err := os.Executable()
				if err != nil {
					return fmt.Errorf("find this program: %w", err)
				}
				if err := m.inScope(ctx, scope, r.Step, nil, self,
					"restore-hub-configuration", "--", path, installation.Service.EnvPath, r.ConfigurationRevision, r.ConfigurationFileHash); err != nil {
					return err
				}
			} else if err := RestoreHubConfigurationFile(ctx, path, installation.Service.EnvPath, r.ConfigurationRevision, r.ConfigurationFileHash); err != nil {
				return err
			}
			return m.control(ctx, Hubd, scope, setup.Restart, r.Step)
		}

	case StartNode, StartHub, RestartNode, RestartHub:
		action := setup.Start
		r.Step, r.Done, r.Fix = "start the "+noun, noun+" started", "starts it"
		if r.Remedy == RestartNode || r.Remedy == RestartHub {
			action = setup.Restart
			r.Step, r.Done, r.Fix = "restart the "+noun, noun+" restarted", "restarts it"
		}
		step := r.Step
		r.Apply = func(ctx context.Context, m Machine) error {
			return m.control(ctx, component, scope, action, step)
		}

	case MakeProjectDir:
		dir := installation.Service.Env["DISTRIBUTED_PROJECT_DIR"]
		r.Step, r.Done, r.Fix = "create "+dir, dir+" created", "creates it"
		r.Apply = makeDirectory(scope, dir, r.Step)

	case SetProjectDir:
		r.Step, r.Done, r.Fix = "set where the node keeps checkouts", "project directory set", "asks where checkouts go"
		r.Ask = &ask.Question{
			Kind:        ask.Value,
			Title:       "Where should the node keep checkouts?",
			Placeholder: "~/projects",
			Validate: func(answer string) error {
				_, err := m.absolute(answer)

				return err
			},
		}
		r.Apply = func(ctx context.Context, m Machine) error {
			dir, err := m.absolute(r.Answer)
			if err != nil {
				return err
			}
			if err := makeDirectory(scope, dir, r.Step)(ctx, m); err != nil {
				return err
			}

			return m.inScope(ctx, scope, r.Step, nil, installation.Path,
				"setup", "--service", string(scope), "--project-dir", dir)
		}

	case EnrollNode:
		m.enroll(r, installation, report)

	case JoinKVMGroup:
		m.joinKVMGroup(r, scope)

	case EnableDelayAccounting:
		m.enableDelayAccounting(r)

	case BackUpDatabase:
		path, trouble := m.databaseFor(installation.Service)
		if trouble != "" {
			// A child whose report named no database: the check found one,
			// but this process has nothing to copy.
			return
		}
		r.Step, r.Done, r.Fix = "back up the hub's database", "hub's database backed up", "backs it up"
		r.Apply = backUp(scope, path, strconv.Itoa(store.SchemaVersion()), r.Step)

	case ChooseScope:
		r.Step = fmt.Sprintf("turn off one of the two %s services", noun)
		r.Done = fmt.Sprintf("the other %s service turned off", noun)
		r.Fix = "asks which one stays"
		r.Ask = &ask.Question{
			Kind:    ask.Choice,
			Title:   fmt.Sprintf("Which %s service should stay?", noun),
			Options: scopeOptions(component),
		}
		r.Apply = func(ctx context.Context, m Machine) error {
			keep := setup.Scope(r.Answer)
			other := setup.System
			if keep == setup.System {
				other = setup.User
			}
			if err := m.systemctl(ctx, other, r.Step, "disable", "--now", daemons[component].Unit); err != nil {
				return err
			}

			return m.control(ctx, component, keep, setup.Restart, r.Step)
		}
	}
}

// scopeOptions are the two services a daemon can run as, the one a person
// logs in as first.
func scopeOptions(component Component) []ask.Option {
	if component == Node {
		return []ask.Option{
			{ID: string(setup.User), Name: "user", Desc: "runs as you, with your ssh keys, gh login and checkouts"},
			{ID: string(setup.System), Name: "system", Desc: "runs as its own user, out of " + SystemDaemonHome},
		}
	}

	return []ask.Option{
		{ID: string(setup.User), Name: "user", Desc: "runs as you"},
		{ID: string(setup.System), Name: "system", Desc: "runs as its own user"},
	}
}

// enroll is the enrolment repair. A hub on this machine issues the token
// itself, given its password; any other hub's token comes from its Nodes
// screen, as the line the screen shows.
func (m Machine) enroll(r *Repair, node Installation, report Report) {
	scope := node.Service.Active
	r.Step, r.Done = "enrol the node", "node enrolled"
	// `enroll` restarts the node once it holds a credential.
	r.EndsTerminals = true
	args := []string{"enroll", "--service", string(scope)}

	// The hub on this machine issues the token only if a unit runs it: one
	// installed and never turned on answers nobody. A hub whose unit is on
	// and which is down has its start earlier in the same plan.
	if hubd, found := report.installation(Hubd); found && hubd.Present &&
		hubd.Service != nil && hubd.Service.Active != "" {
		r.Fix = "asks for the hub's password and enrols it"
		r.Ask = &ask.Question{Kind: ask.Secret, Title: "The hub's password"}
		r.Apply = func(ctx context.Context, m Machine) error {
			// On stdin, as `enroll` reads it: never in an argument.
			return m.inScope(ctx, scope, r.Step, strings.NewReader(r.Answer+"\n"), node.Path, args...)
		}

		return
	}

	r.Fix = "asks for the line from the hub's Nodes screen and enrols it"
	r.Ask = &ask.Question{
		Kind:        ask.Value,
		Title:       "The enrol line from the hub's Nodes screen",
		Placeholder: "distributed-node enroll --hub wss://… --enroll-token enr_…",
		Validate: func(answer string) error {
			_, err := enrolLine(answer)

			return err
		},
	}
	r.Apply = func(ctx context.Context, m Machine) error {
		given, err := enrolLine(r.Answer)
		if err != nil {
			return err
		}

		return m.inScope(ctx, scope, r.Step, nil, node.Path, append(args, given...)...)
	}
}

// enrolLine is the hub and the token out of the line a hub's Nodes screen
// shows, as the arguments `enroll` takes them in.
func enrolLine(line string) ([]string, error) {
	hub, token, err := wizard.EnrolLine(line)
	if err != nil {
		return nil, err //nolint:wrapcheck // the sentence the operator is shown
	}

	return []string{"--hub", hub, "--enroll-token", token}, nil
}

// absolute is a directory as typed, with a leading ~ read as the operator's
// home, refused unless that leaves an absolute path.
func (m Machine) absolute(typed string) (string, error) {
	dir := typed
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		home, err := m.home()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, strings.TrimPrefix(dir, "~"))
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("directory path must be absolute: %s", typed)
	}

	return filepath.Clean(dir), nil
}

// inScope runs a program as whoever a scope's daemon belongs to: the operator
// for the user one, root through sudo for the system one.
//
// What the program said is in the error and its arguments are not: an enrol
// line carries a token.
func (m Machine) inScope(
	ctx context.Context, scope setup.Scope, reason string, stdin io.Reader, name string, args ...string,
) error {
	_, err := m.saidInScope(ctx, scope, reason, stdin, name, args...)

	return err
}

// saidInScope is inScope answering with what the program wrote to its
// standard output, for the caller that needs it: even when it failed, since
// what it said before failing may be all there is of something shown once.
func (m Machine) saidInScope(
	ctx context.Context, scope setup.Scope, reason string, stdin io.Reader, name string, args ...string,
) (string, error) {
	var (
		said   string
		err    error
		stderr bytes.Buffer
	)
	if scope == setup.System {
		said, err = m.asRoot(ctx, promptTimeout, reason, stdin, name, args...)
	} else {
		said, err = m.interact(ctx, promptTimeout, stdin, &stderr, name, args...)
	}
	if err == nil {
		return said, nil
	}

	if told := strings.TrimSpace(strings.TrimSpace(said) + "\n" + stderr.String()); told != "" {
		return said, fmt.Errorf("%w: %s", err, told)
	}

	return said, err
}

// systemctl runs one systemctl command in a scope. It is the one place the
// doctor tells systemd to do something.
func (m Machine) systemctl(ctx context.Context, scope setup.Scope, reason string, args ...string) error {
	if scope == setup.User {
		args = append([]string{"--user"}, args...)
	}

	return m.inScope(ctx, scope, reason, nil, "systemctl", args...)
}

// control starts or restarts a daemon's unit in its scope and waits for the
// daemon to answer.
//
// `systemctl restart` of a Type=simple unit returns as soon as the process is
// forked, not when it is serving. Checked straight afterwards, the daemon is
// not there yet, and the report afterwards would say "not running" about a
// restart that worked — every time it restarted anything.
func (m Machine) control(ctx context.Context, component Component, scope setup.Scope, action setup.Action, reason string) error {
	if err := m.systemctl(ctx, scope, reason, string(action), daemons[component].Unit); err != nil {
		return err
	}

	return m.waitFor(ctx, component, scope, reason)
}

// waitFor waits for a daemon that was just started in a scope to answer, for
// as long as the machine's Settle allows: a node on its diagnostic socket, a
// hub on its loopback hello, where that scope's configuration puts them.
//
// A system daemon's configuration and socket are root's, so without root the
// waiting is done by this program run through sudo — the hidden `wait-system`
// verb, which comes back here as root.
func (m Machine) waitFor(ctx context.Context, component Component, scope setup.Scope, reason string) error {
	if scope == setup.System && !m.root() {
		self, err := os.Executable()
		if err != nil {
			return fmt.Errorf("find this program: %w", err)
		}

		said, err := m.asRoot(ctx, promptTimeout, reason, nil, self, "wait-system", string(component))
		if err != nil {
			return fmt.Errorf("wait for the %s: %w: %s", componentName(component), err, said)
		}

		return nil
	}

	path, err := m.Host.EnvPath(daemons[component], scope)
	if err != nil {
		return fmt.Errorf("find the %s's configuration: %w", componentName(component), err)
	}
	env, err := setup.ReadEnv(path)
	if err != nil {
		return fmt.Errorf("read the %s's configuration: %w", componentName(component), err)
	}
	service := &Service{Active: scope, Env: env}

	if component == Hubd {
		address := env["DISTRIBUTED_ADDR"]
		if address == "" {
			address = api.DefaultAddr
		}

		return m.settleOn(ctx, "the hub has not answered on "+address+" since", func(ctx context.Context) error {
			if _, err := hublink.AskHello(ctx, "http://"+loopbackAddress(address)); err != nil {
				return fmt.Errorf("ask the hub: %w", err)
			}

			return nil
		})
	}

	socket := m.diagnosticSocket(service)
	if socket == "" {
		// With no socket to wait on there is nothing to wait for, and polling
		// an empty path for the whole patience would report a start that may
		// well have worked as one that did not.
		return nil
	}

	return m.settleOn(ctx, "the node's diagnostic socket at "+socket+" has not answered since", func(ctx context.Context) error {
		_, err := readDiagnostics(ctx, socket)

		return err
	})
}

// WaitSystem is waitFor for a system daemon, as root: what `wait-system` runs.
func WaitSystem(ctx context.Context, m Machine, component Component) error {
	if _, ok := daemons[component]; !ok {
		return fmt.Errorf("%s is not a daemon", component)
	}

	return m.waitFor(ctx, component, setup.System, "")
}

// settleOn asks until the answer comes or Settle runs out, and then says why.
func (m Machine) settleOn(ctx context.Context, why string, answers func(context.Context) error) error {
	deadline := time.Now().Add(m.settle())
	for {
		if answers(ctx) == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New(why + " it was started")
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for it to come back: %w", ctx.Err())
		case <-time.After(settlePoll):
		}
	}
}

// How long a started daemon is given to answer, and how often it is asked.
// A daemon that has not answered in this long is one whose log is the next
// thing to read, which is what the failure says.
const (
	settleTimeout = 15 * time.Second
	settlePoll    = 50 * time.Millisecond
)

// makeDirectory creates a directory for a daemon, owned by the user that
// daemon runs as.
//
// The system daemon runs as its own user, so its directory is made by root
// and given away, in one `install -d`, which refuses before it makes anything
// when that user does not exist — a unit installed by hand, no package — rather
// than leave a root-owned directory the daemon cannot write to. The user
// daemon runs as the operator, and a directory the operator makes is already
// theirs.
func makeDirectory(scope setup.Scope, dir, reason string) func(context.Context, Machine) error {
	return func(ctx context.Context, m Machine) error {
		// A relative directory would be made relative to wherever the doctor
		// was run from, which is not where the unit would look for it.
		if !filepath.IsAbs(dir) {
			return fmt.Errorf("directory path must be absolute: %s", dir)
		}

		if scope == setup.System {
			return m.inScope(ctx, scope, reason, nil,
				"install", "-d", "-o", SystemDaemonUser, "-g", SystemDaemonUser, dir)
		}

		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("make %s: %w", dir, err)
		}

		return nil
	}
}

// backUp copies a hub's database aside, labelled, before a migration: here for
// a hub that runs as the operator, and through the hidden
// `backup-hub-database` verb under sudo for one whose database is root's.
func backUp(scope setup.Scope, path, label, reason string) func(context.Context, Machine) error {
	return func(ctx context.Context, m Machine) error {
		if scope != setup.System {
			_, err := BackupHubDatabase(ctx, path, label)

			return err
		}

		self, err := os.Executable()
		if err != nil {
			return fmt.Errorf("find this program: %w", err)
		}

		return m.inScope(ctx, scope, reason, nil, self, "backup-hub-database", "--", path, label)
	}
}
