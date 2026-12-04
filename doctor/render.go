package doctor

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor/wizard"
)

// Rendering a report for somebody reading a terminal.
//
// The shape is chosen for the way this is actually used: an operator runs it
// because something is wrong, and reads it looking for what to do. So a
// healthy machine is a status table and one line, and each finding is one line
// saying what is wrong and one saying how to fix it, worst first. What was
// looked at on the way — the passes, the rule each check holds the machine to,
// the evidence — is there with --verbose.
//
// `--json` renders the same Report through encoding/json and is what anything
// other than a person should read. Nothing here is a format another program
// should parse.

// RenderCheck writes what is installed, what is wrong with it, and how many of
// those `fix` repairs. Verbose writes every result, with what each expected and
// saw on the way.
func RenderCheck(w io.Writer, report Report, verbose bool) error {
	s := styleFor(w)

	if err := renderInstallations(w, s, report); err != nil {
		return err
	}

	var shown []Result
	for _, result := range report.Results {
		if verbose || result.Status != Pass {
			shown = append(shown, result)
		}
	}
	sort.SliceStable(shown, func(i, j int) bool { return order(shown[i].Status) < order(shown[j].Status) })

	width := len("node") + 1
	for _, result := range shown {
		width = max(width, len(componentName(result.Component)))
	}

	if len(shown) > 0 {
		if err := writeLine(w, ""); err != nil {
			return err
		}
	}
	for _, result := range shown {
		if err := renderFinding(w, s, result, width, verbose); err != nil {
			return err
		}
	}

	return writeLine(w, "\n"+summary(s, report))
}

// order is where a status sorts: the worst first, what passed last.
func order(status Status) int {
	switch status {
	case Fail:
		return 0
	case Warn:
		return 1
	case Skip:
		return 2 //nolint:mnd // the third of four places
	case Pass:
	}

	return 3 //nolint:mnd // the last of four places
}

// renderInstallations is one row per installed component: its name, its
// version, what runs it, and what it said when asked.
func renderInstallations(w io.Writer, s reportStyle, report Report) error {
	var rows [][3]string
	var states []string
	for _, installation := range report.Installations {
		if !installation.Present || installation.Component == Doctor {
			continue
		}

		version := installation.Version
		if version == "" {
			version = "unknown"
		}
		rows = append(rows, [3]string{componentName(installation.Component), version, runsIt(installation)})
		states = append(states, state(s, installation, report))
	}
	for _, container := range report.Containers.Found {
		version := container.Version
		if version == "" {
			version = "unknown"
		}
		runs := "container " + container.Name
		if !container.Managed {
			runs += ", not the doctor's"
		}
		state := s.paint("31", "stopped")
		if container.Running {
			state = s.paint("32", "running")
		}
		rows = append(rows, [3]string{componentName(container.Component), version, runs})
		states = append(states, state)
	}
	if len(rows) == 0 {
		return nil
	}

	var widths [3]int
	for _, row := range rows {
		for i := range widths {
			widths[i] = max(widths[i], len(row[i]))
		}
	}

	for i, row := range rows {
		line := fmt.Sprintf("  %s  %-*s  %s  %s",
			s.paint("1", fmt.Sprintf("%-*s", widths[0], row[0])),
			widths[1], row[1],
			s.paint("2", fmt.Sprintf("%-*s", widths[2], row[2])),
			states[i])
		if err := writeLine(w, strings.TrimRight(line, " ")); err != nil {
			return err
		}
	}

	return nil
}

// runsIt is what starts a component, for the header.
func runsIt(installation Installation) string {
	service := installation.Service
	switch {
	case service == nil && installation.Owner == Homebrew && installation.Component != App:
		return "brew service"
	case service == nil:
		return ""
	case service.Active != "":
		return string(service.Active) + " service"
	case len(service.TurnedOn) > 1:
		return "both services"
	default:
		return "no service"
	}
}

// state is what a daemon said when it was asked: running or stopped, the
// version it runs when that is not the one installed, and for a node whether it
// reaches its hub and for a hub where it answers.
func state(s reportStyle, installation Installation, report Report) string {
	runtime := installation.Runtime
	if runtime == nil {
		for _, result := range report.Results {
			if result.Component == installation.Component && result.Status == Skip {
				return s.paint("2", "not checked")
			}
		}

		return ""
	}
	if !runtime.Running {
		return s.paint("31", "stopped")
	}

	color, text := "32", "running"
	if runtime.Version != "" && installation.Version != "" && runtime.Version != installation.Version {
		color, text = "33", "running "+runtime.Version
	}
	switch installation.Component {
	case Node:
		if runtime.Connected {
			text += " · connected"
		} else {
			color, text = "33", text+" · not connected"
		}
	case Hubd:
		text += " · " + runtime.Address
	case App, Doctor, ClaudeDesktop, Install:
	}

	return s.paint(color, text)
}

// renderFinding is a result's line and the line saying how to fix it.
func renderFinding(w io.Writer, s reportStyle, result Result, width int, verbose bool) error {
	icon := map[Status]string{Fail: s.paint("31", "✗"), Warn: s.paint("33", "!"), Skip: s.paint("2", "–"), Pass: s.paint("32", "✓")}[result.Status]
	name := s.paint("1", fmt.Sprintf("%-*s", width, componentName(result.Component)))
	if err := writeLine(w, fmt.Sprintf("%s %s %s", icon, name, result.Observed)); err != nil {
		return err
	}

	indent := strings.Repeat(" ", width+3) //nolint:mnd // the icon, and a space either side of the name
	if verbose {
		lines := []string{"want: " + result.Expected}
		for _, evidence := range result.Evidence {
			lines = append(lines, "also: "+evidence)
		}
		for _, line := range lines {
			if err := writeLine(w, indent+s.paint("2", line)); err != nil {
				return err
			}
		}
	}

	if fix := fixLine(s, result.Repair); fix != "" {
		return writeLine(w, indent+s.paint("36", "→")+" "+fix)
	}

	return nil
}

// fixLine is what the operator does about a finding: `fix`, when it can
// repair it; otherwise the line to type; otherwise nothing.
func fixLine(s reportStyle, repair *Repair) string {
	switch {
	case repair == nil:
		return ""
	case repair.Apply != nil:
		return s.paint("1", "distributed-doctor fix") + " " + repair.Fix + "."
	default:
		return repair.Command
	}
}

// summary is the last line: all good, or how many problems and warnings there
// are and how many of them `fix` repairs.
func summary(s reportStyle, report Report) string {
	fails, warns, skips := report.Count(Fail), report.Count(Warn), report.Count(Skip)
	if fails+warns == 0 {
		if skips == 0 {
			return s.paint("32", "✓") + " All good."
		}

		return fmt.Sprintf("%s No problems found in completed checks; %d not checked.", s.paint("32", "✓"), skips)
	}

	fixable := 0
	for _, result := range report.Results {
		if (result.Status == Fail || result.Status == Warn) && result.Repair != nil && result.Repair.Apply != nil {
			fixable++
		}
	}

	var parts []string
	if fails > 0 {
		parts = append(parts, s.paint("31", count(fails, "problem")))
	}
	if warns > 0 {
		parts = append(parts, s.paint("33", count(warns, "warning")))
	}
	if skips > 0 {
		parts = append(parts, fmt.Sprintf("%d not checked", skips))
	}

	line := strings.Join(parts, ", ") + "."
	if fixable > 0 {
		line += fmt.Sprintf(" %s repairs %d of them.", s.paint("1", "distributed-doctor fix"), fixable)
	}

	return line
}

// count is a number of things, in words.
func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}

	return fmt.Sprintf("%d %ss", n, thing)
}

func writeLine(w io.Writer, line string) error {
	if _, err := fmt.Fprintln(w, line); err != nil {
		return fmt.Errorf("write the report: %w", err)
	}

	return nil
}

// writeTable writes rows with the columns lined up, trailing empties trimmed.
func writeTable(w io.Writer, rows [][]string) error {
	if len(rows) == 0 {
		return nil
	}

	widths := make([]int, len(rows[0]))
	for _, row := range rows {
		for i, cell := range row {
			if len(cell) > widths[i] {
				widths[i] = len(cell)
			}
		}
	}

	for _, row := range rows {
		var line strings.Builder
		for i, cell := range row {
			if i == len(row)-1 {
				line.WriteString(cell)

				break
			}
			fmt.Fprintf(&line, "%-*s  ", widths[i], cell)
		}

		if _, err := fmt.Fprintln(w, strings.TrimRight(line.String(), " ")); err != nil {
			return fmt.Errorf("write the table: %w", err)
		}
	}

	return nil
}

// RenderFixPlan writes what fix does, numbered in the order it does it, with
// what each step costs, then what it leaves to the operator. A plan nobody can
// agree to is what the doctor would do.
func RenderFixPlan(w io.Writer, plan FixPlan, agreeable bool) error {
	s := styleFor(w)

	if len(plan.Steps) > 0 {
		rows := make([][]string, 0, len(plan.Steps))
		for i, step := range plan.Steps {
			var tags []string
			if step.Repair.Ask != nil {
				tags = append(tags, "asks you")
			}
			if step.Repair.EndsTerminals {
				tags = append(tags, "ends running terminals")
			}
			tag := strings.Join(tags, " · ")
			if tag != "" {
				tag = s.paint("33", tag)
			}
			rows = append(rows, []string{"  " + strconv.Itoa(i+1), step.Repair.Step, tag})
		}

		heading := "The doctor will:"
		if !agreeable {
			heading = "The doctor would:"
		}
		if err := writeLine(w, heading); err != nil {
			return err
		}
		if err := writeTable(w, rows); err != nil {
			return err
		}
	}

	if len(plan.Left) > 0 {
		if len(plan.Steps) > 0 {
			if err := writeLine(w, ""); err != nil {
				return err
			}
		}

		rows := make([][]string, 0, len(plan.Left))
		for _, result := range plan.Left {
			rows = append(rows, []string{"  " + s.paint("1", componentName(result.Component)), leftFor(result.Repair)})
		}

		if err := writeLine(w, "Left for you:"); err != nil {
			return err
		}
		if err := writeTable(w, rows); err != nil {
			return err
		}
	}

	return nil
}

// RenderFixOutcome writes one step of a fix run as it finishes: what was done,
// or the step and why it was not.
func RenderFixOutcome(w io.Writer, outcome Outcome) error {
	s := styleFor(w)

	switch outcome.Did {
	case Applied:
		return writeLine(w, s.paint("32", "✓")+" "+outcome.Why)
	case Failed:
		return writeLine(w, s.paint("31", "✗")+" "+outcome.Step+": "+outcome.Why)
	}

	return writeLine(w, s.paint("2", "–")+" "+outcome.Step+": "+outcome.Why)
}

// RenderPlan writes what an update will do, for a person deciding whether to
// let it: where the machine moves, one row per component that moves with how
// and what it costs, then what the update leaves alone. A plan nobody can
// agree to is what the update would do.
func RenderPlan(w io.Writer, plan Plan, agreeable bool) error {
	s := styleFor(w)
	target := strings.TrimPrefix(plan.Release, "v")

	var from, to []string
	var rows, left [][]string
	for _, step := range plan.Steps {
		name := componentName(step.Component)
		if step.Container != "" {
			name += " (" + step.Container + ")"
		}
		switch {
		case step.Changes:
			if !slices.Contains(from, step.Installed) {
				from = append(from, step.Installed)
			}
			// brew moves to what the tap carries, which need not be the release.
			moves := step.Target
			if moves == "" {
				moves = "what the tap carries"
			}
			if !slices.Contains(to, moves) {
				to = append(to, moves)
			}
			how := map[Owner]string{Deb: "apt", Homebrew: "brew", Docker: "docker"}[step.Owner]
			if step.Restarts != "" {
				how += ", restart " + step.Restarts
			}
			cost := step.Cost
			if cost != "" {
				cost = s.paint("33", cost)
			}
			rows = append(rows, []string{"  " + name, how, cost})
		case !step.Current:
			left = append(left, []string{"  " + s.paint("1", name), step.Action})
		}
	}
	for _, aside := range plan.LeftAlone {
		left = append(left, []string{"  " + s.paint("1", aside.Name), aside.Why})
	}

	heading := "Nothing to update to " + target + "."
	if len(rows) > 0 {
		heading = strings.Join(from, ", ") + " → " + strings.Join(to, ", ")
		if !agreeable {
			heading = "Would update " + heading
		}
	}
	if err := writeLine(w, heading); err != nil {
		return err
	}
	if plan.Source != "" {
		if err := writeLine(w, "Release from "+plan.Source); err != nil {
			return err
		}
	}
	if err := writeTable(w, rows); err != nil {
		return err
	}

	if len(left) == 0 {
		return nil
	}
	if err := writeLine(w, "\nLeft alone:"); err != nil {
		return err
	}

	return writeTable(w, left)
}

// RenderUpdateProgress writes one thing an update did as it finishes.
func RenderUpdateProgress(w io.Writer, done Done) error {
	s := styleFor(w)

	icon, between := s.paint("32", "✓"), " "
	if done.Did == Failed {
		icon, between = s.paint("31", "✗"), ": "
	}
	if done.Component == "" {
		return writeLine(w, icon+" "+done.Why)
	}

	return writeLine(w, icon+" "+componentName(done.Component)+between+done.Why)
}

// RenderUpdated writes what is left to say once an update has run, below its
// plan and progress: where the verified files were kept after a failure, and
// then the machine as it is afterwards — or, on a handoff, that the new doctor
// carries on, since its report is the one that counts.
func RenderUpdated(w io.Writer, updated Updated, verbose bool) error {
	if updated.Staging != "" {
		if err := writeLine(w, "Verified packages kept in "+updated.Staging+"."); err != nil {
			return err
		}
	}

	if updated.Handoff != "" {
		return writeLine(w, fmt.Sprintf("\nhanding over to %s for the rest of %s", updated.Handoff, updated.Plan.Release))
	}

	if err := writeLine(w, ""); err != nil {
		return err
	}

	return RenderCheck(w, updated.After, verbose)
}

// RenderReview writes what an install will do, one row per thing with what it
// costs where it costs something, and why it cannot go ahead when it cannot.
// Its heading is the form's.
func RenderReview(w io.Writer, rows []wizard.Row, blocked string) error {
	s := styleFor(w)

	table := make([][]string, 0, len(rows))
	for _, row := range rows {
		cost := row.Cost
		if cost != "" {
			cost = s.paint("33", cost)
		}
		table = append(table, []string{"  " + s.paint("36", row.Key), row.Value, cost})
	}

	if err := writeTable(w, table); err != nil {
		return err
	}
	if blocked == "" {
		return nil
	}

	return writeLine(w, "\n"+s.paint("31", "✗ "+blocked))
}

// RenderInstalled writes what is left to say once an install has run: the
// machine as it is afterwards, the hub's recovery code where its setup showed
// one, and what to do next. After a failure only the recovery code is left to
// say, because it will not be shown again.
func RenderInstalled(w io.Writer, installed Installed, next string, verbose bool) error {
	s := styleFor(w)

	if !installed.Failed() {
		if err := writeLine(w, "\n"+s.paint("32", "✓")+" Installed. "+s.paint("2", "Checked afterwards:")+"\n"); err != nil {
			return err
		}
		if err := RenderCheck(w, installed.After, verbose); err != nil {
			return err
		}
	}

	if installed.RecoveryCode != "" {
		if err := writeLine(w, "\nThe hub's recovery code: "+s.paint("1", installed.RecoveryCode)+"\n"+
			"Save it in a password manager now. It is the only way back to the hub's secrets, and it is not shown again."); err != nil {
			return err
		}
	}

	if next == "" || installed.Failed() {
		return nil
	}

	return writeLine(w, "\n"+s.paint("1", "Next:")+" "+next)
}
