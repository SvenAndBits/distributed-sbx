package doctor

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor/ask"
)

// Applying repairs.
//
// `check` changes nothing, and that is most of what makes it trustworthy. This
// is the one place the doctor does change something, and it is shaped so that
// the trust survives: it lays out everything it would do as a plan, tagging
// what ends running work and what it will ask, and asks once whether to go
// ahead; it asks what only the operator knows before it starts rather than
// halfway through; and it runs `check` again afterwards and reports what it
// found rather than what it did — a repair that ran and left the finding
// standing is a finding, not a success.

// Options is how a fix run is told what it may do.
type Options struct {
	// Confirm is asked once, with the whole plan, before anything is done. Nil
	// is a run with nobody to ask, and does nothing: a repair that ends
	// somebody's work is not one to assume a yes for.
	Confirm func(FixPlan) bool

	// Answer asks the operator a repair's question. Nil is a run with nobody to
	// ask, and every repair that asks is left undone.
	Answer func(ask.Question) (string, error)

	// Progress is told each outcome as it happens, so whoever is watching sees
	// the run move rather than wait on it. Nil tells nobody.
	Progress func(Outcome)

	// Hub is the hub the checks were run against, so the checks afterwards
	// are run against it too. A finding that came from the hub tier would
	// otherwise vanish from the report afterwards rather than be answered.
	Hub Hub

	// Settle is how long a started daemon is given to answer before the start
	// is called a failure. Zero is settleTimeout. A test that wants to see the
	// failure asks for less.
	Settle time.Duration
}

// FixPlan is what fix would do, and what it would leave to the operator.
type FixPlan struct {
	// Steps are the repairs fix carries out, in the order it does them.
	Steps []FixStep `json:"steps"`

	// Left are the findings with a repair fix cannot make.
	Left []Result `json:"left,omitempty"`
}

// FixStep is one repair and every finding it answers: a restart answers a
// node running an old binary and a node listening on an old address at once.
type FixStep struct {
	Checks    []string  `json:"checks"`
	Component Component `json:"component"`
	Repair    *Repair   `json:"repair"`
}

// Outcome is what happened to one step.
type Outcome struct {
	// Checks are the findings the step answers.
	Checks []string `json:"checks"`

	// Step is the plan's line for it.
	Step string `json:"step"`

	// Did is one of applied, skipped or failed.
	Did string `json:"did"`

	// Why says what was done, or why it was not.
	Why string `json:"why"`
}

// What Outcome.Did can be.
const (
	Applied = "applied"
	Skipped = "skipped"
	Failed  = "failed"
)

// Fixed is the result of a fix run: what was planned, what was attempted, and
// the machine as it is afterwards.
type Fixed struct {
	Plan FixPlan `json:"plan"`

	// Outcomes is one entry per step that was attempted, in plan order. Empty
	// when the plan was not agreed to.
	Outcomes []Outcome `json:"outcomes"`

	// After is the report from running the checks again. It is the answer to
	// "is it fixed", and the only one — Outcomes says what ran, not whether it
	// worked.
	After Report `json:"after"`
}

// PlanFix is what fix would do about a report's findings: only those checks,
// when any are named.
func PlanFix(report Report, only []string) FixPlan {
	var plan FixPlan

	for _, result := range report.Results {
		if result.Repair == nil || (result.Status != Fail && result.Status != Warn) {
			continue
		}
		if len(only) > 0 && !slices.Contains(only, result.Check) {
			continue
		}

		if result.Repair.Apply == nil {
			// Two findings with one thing to do about them are one line.
			left := slices.ContainsFunc(plan.Left, func(other Result) bool {
				return leftFor(other.Repair) == leftFor(result.Repair)
			})
			if !left {
				plan.Left = append(plan.Left, result)
			}

			continue
		}

		i := slices.IndexFunc(plan.Steps, func(step FixStep) bool {
			return step.Component == result.Component && step.Repair.Remedy == result.Repair.Remedy
		})
		if i >= 0 {
			plan.Steps[i].Checks = append(plan.Steps[i].Checks, result.Check)

			continue
		}
		plan.Steps = append(plan.Steps, FixStep{
			Checks: []string{result.Check}, Component: result.Component, Repair: result.Repair,
		})
	}

	slices.SortStableFunc(plan.Steps, func(a, b FixStep) int {
		return slices.Index(remedyOrder, a.Repair.Remedy) - slices.Index(remedyOrder, b.Repair.Remedy)
	})

	return plan
}

// Fix carries a plan out once it is agreed to, asking every question first,
// and checks again.
func Fix(ctx context.Context, m Machine, plan FixPlan, options Options) (Fixed, error) {
	fixed := Fixed{Plan: plan}

	agreed := len(plan.Steps) > 0 && options.Confirm != nil && options.Confirm(plan)
	if !agreed {
		for _, step := range plan.Steps {
			if step.Repair.Remedy == AuthorizeClaudeKeychain {
				for _, check := range step.Checks {
					fixed.Plan.Left = append(fixed.Plan.Left, Result{Check: check, Component: step.Component, Status: Warn, Observed: "authorization was not approved", Repair: step.Repair})
				}
			}
		}
	}
	if agreed {
		for _, step := range plan.Steps {
			if step.Repair.Ask == nil || options.Answer == nil {
				continue
			}

			answer, err := options.Answer(*step.Repair.Ask)
			if err != nil {
				if step.Repair.Remedy == AuthorizeClaudeKeychain {
					step.Repair.Answer = "decline"
					continue
				}
				return Fixed{}, fmt.Errorf("ask before the doctor can %s: %w", step.Repair.Step, err)
			}
			step.Repair.Answer = answer
		}

		m.Settle = options.Settle
		for _, step := range plan.Steps {
			outcome := apply(ctx, m, step, options.Answer != nil)
			if step.Repair.Remedy == AuthorizeClaudeKeychain && outcome.Did != Applied {
				for _, check := range step.Checks {
					fixed.Plan.Left = append(fixed.Plan.Left, Result{Check: check, Component: step.Component, Status: Warn, Observed: outcome.Why, Repair: step.Repair})
				}
			}
			fixed.Outcomes = append(fixed.Outcomes, outcome)
			if options.Progress != nil {
				options.Progress(outcome)
			}
		}
	}

	after, err := CheckWithHub(ctx, m, options.Hub)
	if err != nil {
		return Fixed{}, fmt.Errorf("check again after fixing: %w", err)
	}
	fixed.After = after

	return fixed, nil
}

// apply is one step, or the reason it was not.
func apply(ctx context.Context, m Machine, step FixStep, answered bool) Outcome {
	repair := step.Repair
	outcome := Outcome{Checks: step.Checks, Step: repair.Step}

	if repair.Ask != nil && !answered {
		outcome.Did, outcome.Why = Skipped, "interactive confirmation is unavailable"
		if repair.Remedy == AuthorizeClaudeKeychain {
			outcome.Why += "; run " + repair.Command
		}

		return outcome
	}
	if repair.Remedy == AuthorizeClaudeKeychain && repair.Answer != "authorize" {
		outcome.Did, outcome.Why = Skipped, "authorization declined; run "+repair.Command
		return outcome
	}

	if err := repair.Apply(ctx, m); err != nil {
		outcome.Did, outcome.Why = Failed, err.Error()

		return outcome
	}

	outcome.Did, outcome.Why = Applied, repair.Done

	return outcome
}

// leftFor is what the operator is told to do about a repair fix cannot make:
// the line to type, or what it does when there is none.
func leftFor(repair *Repair) string {
	if repair.Command != "" {
		return repair.Command
	}

	return repair.What
}
