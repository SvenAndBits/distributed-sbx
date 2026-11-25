package doctor

import (
	"fmt"
	"sort"
	"strings"
)

// Version skew between the parts installed on one machine.
//
// This is a first-class fault here in a way it is not in most products, and the
// reason is a decision rather than an accident: node, hubd and the app do not
// maintain compatibility with each other's older selves. The wire protocol, the
// REST API and the flags all break freely between releases, and the old path is
// deleted rather than kept behind a shim. That is what keeps the codebase
// honest, and its price is that four components at two versions is not
// "degraded" — it is an installation that does not work, and often one that
// fails in a way that reads like a bug somewhere else entirely.
//
// The doctor is the fourth, and its own skew is the quietest of them: an old
// doctor beside a new installation reads that installation through last
// release's idea of it and reports confidently. So it says when it is the thing
// that is out of step.
//
// So the doctor says it plainly, and points at `update`, which moves every
// component here to one release.

// devVersion is what a binary built from a checkout calls itself, before the
// release ldflags name it. Two of them are not a skew and neither is one beside
// a real version — it is somebody running what they just built, which is not a
// thing to be warned about every time.
const devVersion = "dev"

// versionChecks are the findings about versions across the whole installation.
func versionChecks(installations []Installation) []Result {
	var results []Result

	// A component that would not say what it is, first and separately. It is
	// not a skew — it is a binary that did not run — and reporting it as one
	// would send an operator to upgrade something that is not the problem.
	for _, installation := range installations {
		if installation.Present && installation.VersionTrouble != "" {
			results = append(results, warn(
				installation.Component,
				string(installation.Component)+".version",
				fmt.Sprintf("The %s binary does not report its version: %s.",
					componentName(installation.Component), installation.VersionTrouble),
				"the installed artifact reports its version",
				&Repair{
					What:    "reinstall this component to restore a working executable",
					Command: installation.Reinstall(),
					// Through whatever owns it, so the privilege follows the
					// owner rather than being asserted here.
					NeedsPrivilege: installation.OwnerNeedsPrivilege(),
				},
			))
		}
	}

	return append(results, skewCheck(installations))
}

// skewCheck is whether everything installed here is at one version.
func skewCheck(installations []Installation) Result {
	const check = "install.version-skew"
	const rule = "every distributed-sbx component on one machine is at the same version"

	versions := map[string][]string{}
	var development []string

	for _, installation := range installations {
		switch {
		case !installation.Present || installation.Version == "":
		case installation.Version == devVersion:
			development = append(development, string(installation.Component))
		default:
			versions[installation.Version] = append(versions[installation.Version], string(installation.Component))
		}
	}

	var evidence []string
	if len(development) > 0 {
		evidence = append(evidence, fmt.Sprintf(
			"%s %s built from a checkout and not compared",
			list(development), was(len(development)),
		))
	}

	// Compared exactly, and that is correct against what this repository ships
	// rather than a simplification: every artifact carries the same plain
	// version string. `packaging/nfpm/*.yaml` set `version: ${VERSION}` with no
	// `release:`, so no Debian revision is appended; electron-builder takes the
	// app's from `app/package.json`; and knope moves `web/` and `app/`
	// together. A packaging change that started appending a revision to one of
	// them would make two artifacts of one release read as a skew here, so this
	// is the comment that change has to come past.
	switch len(versions) {
	case 0:
		return warn(Install, check,
			"Nothing installed here reports a released version, so there is nothing to compare.",
			rule, nil, evidence...)
	case 1:
		for version, components := range versions {
			return pass(Install, check,
				fmt.Sprintf("%s %s at %s.", capitalise(list(components)), is(len(components)), version),
				rule, evidence...)
		}
	}

	return fail(
		Install, check,
		"The components are at different versions: "+describe(versions)+".",
		rule,
		&Repair{
			What:    "move every component on this machine to one release",
			Command: "distributed-doctor update",
		},
		append(
			evidence,
			"node, hubd and the app do not keep compatibility with each other's older releases:"+
				" the protocol and the REST API break between versions, by design",
		)...,
	)
}

// capitalise starts a sentence.
func capitalise(text string) string {
	if text == "" {
		return text
	}

	return strings.ToUpper(text[:1]) + text[1:]
}

// describe is the version map as a sentence, in a stable order.
func describe(versions map[string][]string) string {
	numbers := make([]string, 0, len(versions))
	for version := range versions {
		numbers = append(numbers, version)
	}
	sort.Strings(numbers)

	parts := make([]string, 0, len(numbers))
	for _, version := range numbers {
		components := versions[version]
		sort.Strings(components)
		parts = append(parts, fmt.Sprintf("%s at %s", list(components), version))
	}

	return strings.Join(parts, "; ")
}

// is and was agree a verb with however many things a sentence ended up naming.
func is(n int) string {
	if n == 1 {
		return "is"
	}

	return "are"
}

func was(n int) string {
	if n == 1 {
		return "was"
	}

	return "were"
}
