// Package doctor diagnoses a distributed-sbx installation on one machine.
//
// It exists because nothing else can. A node knows whether it is running and a
// hub knows what it last heard, but neither can see the thing that is actually
// wrong most of the time: the relationship between them and the machine they
// are installed on. The unit that was enabled in one scope while the operator
// configured the other. The package that was upgraded while the daemon carried
// on running the binary it had already opened. The credential remembering a hub
// nobody points at any more. Each of those is invisible from inside a single
// component and obvious from beside all of them.
//
// Three rules shape everything here.
//
// **Observe, never guess.** The doctor identifies the service that is actually
// doing the work, reads the configuration that service actually reads, and
// probes exactly what that configuration names. It never scans for something
// that responds and calls it the answer — a listener on another port is
// evidence to report, not a value to adopt. A check that cannot see what it
// needs says so; it does not narrow quietly to what it could see.
//
// **Say what would fix it, always.** A finding carries the repair whether or
// not this process could carry it out, because an operator reading a result on
// a machine they do not have root on still needs the sentence. Repair says
// whether it needs privilege and whether it ends running terminals, so nothing
// destructive can be described as routine.
//
// **Never present a memory as a measurement.** Facts that came from a hub are
// what that hub last heard, and a hub deliberately keeps what an unreachable
// node last said. Any result built from one says when it was heard.
//
// Nothing in this package reaches for the machine on its own: a Machine carries
// the filesystem, the scopes and the way to run a program, so every check here
// can be exercised against a temporary directory rather than against whatever
// the suite happens to be running on.
package doctor

import (
	"context"
	"fmt"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor/ask"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The two scopes, named here so this file reads without qualifying every use.
// They are setup's — one definition, and the doctor does not get a second.
const (
	System = setup.System
	User   = setup.User
)

// Status is what a check concluded.
type Status string

const (
	// Pass is the check finding what it expected.
	Pass Status = "pass"

	// Warn is something an operator should know that is not, on its own, broken:
	// configuration nobody reads, a daemon still running an older binary, a
	// state that is legal and probably unintended.
	Warn Status = "warn"

	// Fail is an installation that will not work, or is already not working.
	Fail Status = "fail"

	// Skip is a check this run could not make: what it needs root to read,
	// when root could not be had. A fact about the run rather than about the
	// machine, so it never raises the exit status — and never a pass, because
	// nothing was looked at.
	Skip Status = "skip"
)

// worse reports whether s is a worse answer than other.
func (s Status) worse(other Status) bool {
	return s.rank() > other.rank()
}

func (s Status) rank() int {
	switch s {
	case Fail:
		return 2
	case Warn:
		return 1
	default:
		return 0
	}
}

// Result is one check and what it found.
//
// Observed and Expected are both sentences rather than values because the
// interesting ones are not comparisons of two strings: "both the system and the
// user unit are turned on" has no value to print, and the reader needs the
// sentence either way. A Pass fills them in too — an operator reading a green
// result is entitled to know what was actually looked at, and a check whose
// Observed reads oddly on a passing machine is usually a check asking the wrong
// question.
type Result struct {
	// Check names what was checked, in a stable dotted id: `node.service.scope`.
	// It is what `--json` consumers match on, so it is chosen once and not
	// reworded.
	Check string `json:"check"`

	// Component is which part of the installation this is about, so results can
	// be grouped without parsing Check.
	Component Component `json:"component"`

	// Status is the conclusion.
	Status Status `json:"status"`

	// Observed is the state found on this machine.
	Observed string `json:"observed"`

	// Expected is the state that would have been a pass. Filled in even on a
	// pass, where it reads as the rule the machine satisfies.
	Expected string `json:"expected"`

	// Repair is what would fix it, or nil when there is nothing to propose —
	// which is every Pass, and also the findings whose repair is a decision
	// rather than an action: a version skew is fixed by choosing which way to
	// upgrade, and this package does not choose.
	Repair *Repair `json:"repair,omitempty"`

	// Evidence is what was seen that is worth reporting but is not the finding:
	// the other listener on the port, the scope that is configured but off, the
	// paths that were looked at. Never a conclusion — the doctor reports an
	// alternate listener here precisely so that nothing is tempted to adopt it.
	Evidence []string `json:"evidence,omitempty"`
}

// Repair is a proposed fix, and what carrying it out costs.
//
// Command is what an operator would type, complete: no placeholder for a value
// this package does not know. Where the only line would need one, there is no
// Command and What says what has to happen; where no line would be right at
// all — an address typed into the app, a container changed by changing its
// image — Command is the sentence saying what to do instead. Where there is no
// repair at all, Repair itself is nil.
type Repair struct {
	// Fences for restoring a configuration observation, including across sudo.
	ConfigurationRevision string `json:"configurationRevision,omitempty"`
	ConfigurationFileHash string `json:"configurationFileHash,omitempty"`
	// What the repair does, in a sentence.
	What string `json:"what"`

	// Command is what an operator would type to do it by hand, or the
	// instruction to follow when no single line does. Empty when the line
	// would need a value this package does not know.
	Command string `json:"command,omitempty"`

	// Fix is what `distributed-doctor fix` does about it, as the verb phrase
	// the report finishes that command with: "starts it". Set with Apply.
	Fix string `json:"fix,omitempty"`

	// NeedsPrivilege is whether it must be run as root. A system-scope unit and
	// anything under /etc needs it; a user-scope one does not, and saying so
	// wrongly sends an operator to sudo for a change to their own home.
	NeedsPrivilege bool `json:"needsPrivilege"`

	// EndsTerminals is whether carrying it out ends the terminals running now.
	//
	// Restarting a node ends every terminal on it, and so does switching which
	// scope's unit is the one doing the work, or rewriting the hub a node is
	// enrolled with. It is said before the fact so that nothing destructive can
	// be read as routine: fix's plan tags it, and the one yes fix asks for is
	// a yes to the plan as tagged.
	EndsTerminals bool `json:"endsTerminals"`

	// Remedy is what fix does about it, named rather than held: the privileged
	// check reports a system daemon's findings as JSON, where a function cannot
	// go, and the operator's process turns the name into Apply with the
	// installation beside it — see attach. Empty is a repair fix cannot make.
	Remedy Remedy `json:"remedy,omitempty"`

	// Step is the repair as a line of fix's plan, "restart the hub", and what
	// sudo is told root is needed for.
	Step string `json:"-"`

	// Done is the line fix prints once it has been carried out.
	Done string `json:"-"`

	// Ask is what the operator is asked before Apply can run, when the repair
	// needs a value or a decision only they have.
	Ask *ask.Question `json:"-"`

	// Answer is the operator's answer to Ask. Fix sets it before Apply runs,
	// and Apply reads it.
	Answer string `json:"-"`

	// Apply carries the repair out, for the ones fix can make. Nil means the
	// repair is a person's to make.
	//
	// What needs root is a program run through sudo — `install -d`,
	// `systemctl`, this doctor's own hidden verbs — and not this process.
	// Anything that goes through a package manager is the updater's business
	// and not this.
	//
	// Not in the report. `--json` describes the repair; whether this process can
	// perform it is a fact about this process.
	Apply func(context.Context, Machine) error `json:"-"`
}

// Report is everything one run found.
type Report struct {
	// Installations is what was discovered on this machine, whether or not any
	// check had anything to say about it. An empty component is reported as
	// absent rather than omitted: "there is no hub on this machine" is an
	// answer, and on three of the four ways this product gets installed it is
	// the right one.
	Installations []Installation `json:"installations"`

	// Containers are the containers on this machine's Docker that run one of
	// this product's images.
	Containers Containers `json:"containers"`

	// Results are the checks, in the order they were run, which is the order
	// they are worth reading: what is installed, then how it is configured,
	// then whether it is working.
	Results []Result `json:"results,omitempty"`
}

// Worst is the worst status in the report, which is what the process exits on.
func (r Report) Worst() Status {
	worst := Pass
	for _, result := range r.Results {
		if result.Status.worse(worst) {
			worst = result.Status
		}
	}

	return worst
}

// Count is how many results have a given status.
func (r Report) Count(status Status) int {
	n := 0
	for _, result := range r.Results {
		if result.Status == status {
			n++
		}
	}

	return n
}

// Find is the result with this check id, and whether there was one.
func (r Report) Find(check string) (Result, bool) {
	for _, result := range r.Results {
		if result.Check == check {
			return result, true
		}
	}

	return Result{}, false
}

// pass, warn and fail build a result, so a check reads as its question rather
// than as a struct literal. The variadic evidence is what a check saw and is
// not concluding from.
func pass(component Component, check, observed, expected string, evidence ...string) Result {
	return Result{
		Check:     check,
		Component: component,
		Status:    Pass,
		Observed:  observed,
		Expected:  expected,
		Evidence:  evidence,
	}
}

func warn(component Component, check, observed, expected string, repair *Repair, evidence ...string) Result {
	return Result{
		Check:     check,
		Component: component,
		Status:    Warn,
		Observed:  observed,
		Expected:  expected,
		Repair:    repair,
		Evidence:  evidence,
	}
}

func fail(component Component, check, observed, expected string, repair *Repair, evidence ...string) Result {
	return Result{
		Check:     check,
		Component: component,
		Status:    Fail,
		Observed:  observed,
		Expected:  expected,
		Repair:    repair,
		Evidence:  evidence,
	}
}

// list joins things for a sentence: "system and user", "a, b and c".
func list(things []string) string {
	switch len(things) {
	case 0:
		return ""
	case 1:
		return things[0]
	}

	return strings.Join(things[:len(things)-1], ", ") + " and " + things[len(things)-1]
}

// quote is a path or a value inside a sentence.
func quote(value string) string {
	return fmt.Sprintf("%q", value)
}
