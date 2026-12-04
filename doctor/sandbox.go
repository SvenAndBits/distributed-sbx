package doctor

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandboxcap"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Whether the running node can sandbox a topic, as the node itself reports it.
//
// The daemon probes this with the user, the environment and the build it
// actually has, which is the only probe that counts: a doctor opening /dev/kvm
// as the operator would pass on exactly the machine where the daemon's own
// user manager still carries the groups from before `usermod`. So the report
// is read off the diagnostic socket, and the one cause this program can put
// right — the daemon's user outside the kvm group — is named by the daemon in
// its reason and repaired here.

// kvmGroup is the group that owns /dev/kvm on Debian and Ubuntu, and the one
// the node's post-install script puts the system daemon's user in.
const kvmGroup = "kvm"

// sandboxCheck is the node's own answer about sandboxing.
func sandboxCheck(m Machine, service *Service, report diag.Report) Result {
	const check = "node.runtime.sandbox"
	const rule = "the node can boot a sandboxed topic, or reports why it cannot"

	capability := report.Sandbox
	switch {
	case capability.Healthy:
		return pass(Node, check, "The node can sandbox topics.", rule)
	case !capability.Supported && capability.Reason == "":
		// A report without the field: a node from before it existed. The
		// version check beside this one says what to do about that.
		return warn(Node, check, "The node did not report whether it can sandbox topics.", rule, nil)
	case !capability.Supported && capability.Reason == sandboxcap.UnsupportedBuildReason:
		// The build is the one thing an unsupported answer leaves open: the
		// packaged Linux node carries sandbox support, so a node without it
		// was installed some other way.
		// A sentence as the Command, which is what the report prints after
		// the arrow: there is no one line to type.
		what := "Install the node from its package, which carries the sandbox-capable build and the runtime."

		return warn(Node, check, "Sandboxing is unavailable: "+capability.Reason+".", rule, &Repair{What: what, Command: what})
	case !capability.Supported:
		// The platform. Nothing on this machine changes it, and every topic
		// runs in a sandbox, so this node can run none.
		return warn(Node, check, "Sandboxing is unsupported here, so this node can run no topic: "+capability.Reason+".", rule, nil)
	}

	observed := "Sandboxing is unavailable: " + capability.Reason + "."
	if !strings.Contains(capability.Reason, sandboxcap.KVMGroupHint) {
		// The reason already says what is missing and where it comes from.
		return warn(Node, check, observed, rule, nil)
	}

	daemonUser, unit, err := m.kvmMembership(service.Active)
	repair := &Repair{
		What:           "put " + SystemDaemonUser + " in the " + kvmGroup + " group and restart the node",
		NeedsPrivilege: true,
		EndsTerminals:  true,
		Remedy:         JoinKVMGroup,
	}
	if service.Active == setup.User {
		// The whole manager restarts, and everything under it with it: every
		// other user service, and a desktop session on a machine that has one.
		repair.What = "put the operator in the " + kvmGroup + " group and restart their user manager, which stops" +
			" every service it runs — the node, any user hub, a desktop session — and starts them again"
		if m.underUserManager() {
			// This process would be among them, and so would the terminal the
			// operator reads this in: the restart would end the doctor before
			// it could wait for the node, and the session with it. So fix does
			// not carry it out from here, and the Command — what the report
			// prints after the arrow — is the sentence saying where to run it
			// from, never the restart as a line to type here. A log-out is not
			// offered: a lingering manager, which the doctor's own install
			// turns on, outlives the login and keeps its groups.
			repair.What = "put the operator in the " + kvmGroup + " group, then restart their user manager" +
				" from an ssh or console login, or reboot"
			repair.Remedy = ""
			if err == nil {
				repair.Command = fmt.Sprintf("sudo usermod -aG %s %s — then, from an ssh or console login, sudo systemctl restart %s,"+
					" or reboot: from this terminal that restart ends this session, and a log-out does not restart a lingering manager",
					kvmGroup, daemonUser, unit)
			}

			return warn(Node, check, observed, rule, repair)
		}
	}
	if err == nil {
		repair.Command = fmt.Sprintf("sudo usermod -aG %s %s && sudo systemctl restart %s", kvmGroup, daemonUser, unit)
	}

	return warn(Node, check, observed, rule, repair)
}

// underUserManager is whether this process runs inside the operator's user
// manager — a desktop terminal, or a session terminal under the node itself —
// read from its own cgroup, which systemd names after the unit it belongs to.
// An ssh or console login sits in a session scope beside the manager instead,
// and survives the manager's restart.
func (m Machine) underUserManager() bool {
	cgroup, err := os.ReadFile(m.path("proc", "self", "cgroup"))
	if err != nil {
		// No procfs is no systemd: a machine without user managers, where the
		// question does not arise and the ordinary repair stands.
		return false
	}

	return strings.Contains(string(cgroup), "/user@"+strconv.Itoa(m.Host.Uid())+".service/")
}

// kvmMembership is who has to be in the group for a node in this scope, and
// which unit has to be restarted for a new membership to reach the daemon.
//
// The system daemon's user is the package's. The user daemon runs as the
// operator, under their user manager — and that manager, not the node's unit,
// holds the group list: it is read when the manager starts, and every service
// it starts inherits it, so `systemctl --user restart` after `usermod` brings
// the node back with the old groups. The manager is what restarts.
func (m Machine) kvmMembership(scope setup.Scope) (daemonUser, unit string, err error) {
	daemonUser, err = m.nodeUser(scope)
	if err != nil {
		return "", "", err
	}
	if scope == setup.System {
		return daemonUser, setup.Node.Unit, nil
	}

	return daemonUser, "user@" + strconv.Itoa(m.Host.Uid()) + ".service", nil
}

// joinKVMGroup is what fix does about it.
func (m Machine) joinKVMGroup(r *Repair, scope setup.Scope) {
	daemonUser, unit, err := m.kvmMembership(scope)
	if err != nil {
		return
	}

	r.Step = "put " + daemonUser + " in the " + kvmGroup + " group and restart " + unit
	if scope == setup.User {
		r.Step += ", which stops and starts every service under it"
	}
	r.Done = daemonUser + " is in the " + kvmGroup + " group and " + unit + " restarted"
	r.Fix = "adds it to the group and restarts " + unit
	step := r.Step
	r.Apply = func(ctx context.Context, m Machine) error {
		if _, err := m.asRoot(ctx, promptTimeout, step, nil, "usermod", "-aG", kvmGroup, daemonUser); err != nil {
			return fmt.Errorf("put %s in the %s group: %w", daemonUser, kvmGroup, err)
		}
		if scope == setup.System {
			return m.control(ctx, Node, scope, setup.Restart, step)
		}

		// Root restarts the operator's manager; the node under it comes back
		// on its own, with the new groups, and is waited for like any restart.
		if _, err := m.asRoot(ctx, promptTimeout, step, nil, "systemctl", "restart", unit); err != nil {
			return fmt.Errorf("restart %s: %w", unit, err)
		}

		return m.waitFor(ctx, Node, scope, step)
	}
}
