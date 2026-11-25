package projectimage

import (
	"fmt"
	"regexp"
	"strings"
)

// RegistryDiscovery describes an actually performed checkout scan. The probe
// carries nil instead when checkout/config/capability prevented discovery.
// Detected hosts and configured identity mappings travel separately.
type RegistryDiscovery struct {
	Mode        string               `json:"mode"` // image, dockerfile, or combined
	Image       string               `json:"image,omitempty"`
	Dockerfile  string               `json:"dockerfile,omitempty"`
	Diagnostics []RegistryDiagnostic `json:"diagnostics"`
}

// RegistryDiagnostic is advisory, never an approval or a build refusal. Only a
// warning has a known correction in Remediation; inherent scan limits are info.
// File is checkout-relative and Line is the instruction's one-based start line.
type RegistryDiagnostic struct {
	Severity    string `json:"severity"` // info or warning
	Code        string `json:"code"`
	Message     string `json:"message"`
	File        string `json:"file,omitempty"`
	Line        int    `json:"line,omitempty"`
	Instruction string `json:"instruction,omitempty"`
	Reference   string `json:"reference,omitempty"`
	Argument    string `json:"argument,omitempty"`
	Remediation string `json:"remediation,omitempty"`
}

type DockerfileScan struct {
	Hosts       []string
	Diagnostics []RegistryDiagnostic
}

// Consume an entire braced expression before considering simple variables. A
// nested/default expression must not turn its operands into missing-ARG advice.
var expansion = regexp.MustCompile(`\$\{[^}]*\}|\$[A-Za-z_][A-Za-z0-9_]*|\$`)

var argumentName = regexp.MustCompile(`^\$\{?([A-Za-z_][A-Za-z0-9_]*)`)

func referenceDiagnostics(file string, line int, instruction, ref string, args map[string]string, declared map[string]bool) []RegistryDiagnostic {
	base := RegistryDiagnostic{Severity: "info", File: file, Line: line, Instruction: instruction, Reference: ref}
	matches := expansion.FindAllString(ref, -1)
	for _, match := range matches {
		// The caller may use valid BuildKit expressions beyond this scanner's
		// simple substitution syntax. Their operands are not proven unset.
		if argRef.FindString(match) != match {
			d := base
			d.Code = "unsupported_expansion"
			d.Message = "This reference uses expansion syntax the static scanner does not evaluate; BuildKit resolves it during the build."
			if name := argumentName.FindStringSubmatch(match); name != nil {
				d.Argument = name[1]
			}
			return []RegistryDiagnostic{d}
		}
	}
	var diagnostics []RegistryDiagnostic
	seen := map[string]bool{}
	for _, match := range matches {
		name := argumentName.FindStringSubmatch(match)[1]
		if seen[name] { // A caller repeating one argument needs one finding per instruction.
			continue
		}
		seen[name] = true
		d := base
		d.Argument = name
		value, supplied := args[name]
		switch {
		case instruction != "FROM":
			d.Code = "unresolved_reference"
			d.Message = "The static scanner does not expand arguments in this instruction's image reference."
		case automaticBuildArg(name):
			if supplied && !strings.Contains(value, "$") {
				continue // The caller already supplied a statically resolved value.
			}
			d.Code = "builtin_arg"
			d.Message = "BuildKit supplies this argument for the build; the static scan does not determine its value."
		case !declared[name]:
			d.Severity, d.Code = "warning", "undeclared_arg"
			d.Message = fmt.Sprintf("FROM references %s without a global ARG declaration.", name)
			d.Remediation = fmt.Sprintf("Declare ARG %s before the first FROM instruction", name)
			if (!supplied || value == "") && emptyArgumentBreaksReference(ref, name, args) {
				d.Remediation += fmt.Sprintf(" and set a non-empty build.args.%s in .distributed/sandbox.yaml", name)
			}
			d.Remediation += "."
		case !supplied || value == "":
			d.Code = "unresolved_reference"
			d.Message = fmt.Sprintf("Argument %s is empty or unset; the static scanner does not resolve this reference using empty arguments.", name)
			if emptyArgumentBreaksReference(ref, name, args) {
				// The caller's empty base/tag/path is definitely invalid. An empty
				// optional suffix, however, need not be a configuration mistake.
				d.Severity, d.Code = "warning", "missing_arg"
				d.Message = fmt.Sprintf("FROM argument %s has no value and leaves an incomplete image reference.", name)
				d.Remediation = fmt.Sprintf("Set build.args.%s in .distributed/sandbox.yaml to a non-empty value.", name)
			} else if supplied {
				continue
			}
		case strings.Contains(value, "$"):
			d.Code = "unresolved_reference"
			d.Message = "The argument's value leaves this image reference unresolved by the static scanner."
		default:
			continue
		}
		diagnostics = append(diagnostics, d)
	}
	return diagnostics
}

// An empty argument is actionable only if supplying that argument alone repairs
// an obvious incomplete reference, and no other empty argument could do so.
// Ambiguous adjacent arguments and multiple independent gaps remain info.
// This does not validate Docker references or change the auth host selector.
func emptyArgumentBreaksReference(ref, argument string, args map[string]string) bool {
	resolve := func(replace string) string {
		return argRef.ReplaceAllStringFunc(ref, func(match string) string {
			name := argumentName.FindStringSubmatch(match)[1]
			if name == replace {
				return "image" // A non-empty reference component for attribution only.
			}
			return args[name]
		})
	}
	resolved := resolve("")
	if strings.Contains(resolved, "$") || !incompleteReference(resolved) {
		return false // The caller's unresolved/complete reference proves no missing component.
	}
	repair := ""
	for _, match := range argRef.FindAllString(ref, -1) {
		name := argumentName.FindStringSubmatch(match)[1]
		if args[name] != "" || incompleteReference(resolve(name)) {
			continue
		}
		if repair != "" && repair != name {
			return false // Either caller argument could supply this component; neither is proven required.
		}
		repair = name
	}
	return repair == argument
}

func incompleteReference(ref string) bool {
	return ref == "" || strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, ":") || strings.HasPrefix(ref, "@") ||
		strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ":") || strings.HasSuffix(ref, "@")
}

func automaticBuildArg(name string) bool {
	switch name {
	case "BUILDPLATFORM", "BUILDOS", "BUILDARCH", "BUILDVARIANT",
		"TARGETPLATFORM", "TARGETOS", "TARGETARCH", "TARGETVARIANT", "TARGETSTAGE":
		return true
	default:
		return false
	}
}
