package projectimage

import (
	"slices"
	"strings"
	"testing"
)

func TestDockerfileDiscoveryDiagnostics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, recipe, code, argument, reference, instruction, fix string
		line                                                      int
		args                                                      map[string]string
		hosts                                                     []string
	}{
		{name: "ordinary static scan is informational", recipe: "FROM base.example/base AS base\nFROM base\nCOPY --from=tools.example/tools /bin /bin\nRUN --mount=from=data.example/data,target=/data true\n", hosts: []string{"base.example", "tools.example", "data.example"}},
		{name: "resolved default", recipe: "ARG BASE=base.example/base\nFROM ${BASE}\n", hosts: []string{"base.example"}},
		{name: "resolved supplied value", recipe: "ARG BASE\nFROM $BASE\n", args: map[string]string{"BASE": "supplied.example/base"}, hosts: []string{"supplied.example"}},
		{name: "declared but unset", recipe: "ARG BASE\nFROM ${BASE}\n", code: "missing_arg", argument: "BASE", reference: "${BASE}", instruction: "FROM", line: 2, fix: "Set build.args.BASE"},
		{name: "empty base", recipe: "ARG BASE=\nFROM $BASE\n", code: "missing_arg", argument: "BASE", reference: "$BASE", instruction: "FROM", line: 2, fix: "non-empty value"},
		{name: "empty tag", recipe: "ARG TAG\nFROM base.example/base:$TAG\n", code: "missing_arg", argument: "TAG", reference: "base.example/base:$TAG", instruction: "FROM", line: 2, fix: "Set build.args.TAG"},
		{name: "optional unset suffix is not necessarily a mistake", recipe: "ARG SUFFIX\nFROM alpine$SUFFIX\n", code: "unresolved_reference", argument: "SUFFIX", reference: "alpine$SUFFIX", instruction: "FROM", line: 2},
		{name: "optional empty suffix is resolved", recipe: "ARG SUFFIX=\nFROM alpine$SUFFIX\n", hosts: []string{"docker.io"}},
		{name: "undeclared", recipe: "FROM $BASE\n", code: "undeclared_arg", argument: "BASE", reference: "$BASE", instruction: "FROM", line: 1, fix: "Declare ARG BASE before the first FROM instruction and set a non-empty build.args.BASE"},
		{name: "supplied but undeclared retains auth host", recipe: "FROM $BASE\n", args: map[string]string{"BASE": "supplied.example/base"}, hosts: []string{"supplied.example"}, code: "undeclared_arg", argument: "BASE", reference: "$BASE", instruction: "FROM", line: 1, fix: "Declare ARG BASE before the first FROM instruction."},
		{name: "stage-local declaration is not global", recipe: "FROM scratch\nARG BASE=base.example/base\nFROM $BASE\n", code: "undeclared_arg", argument: "BASE", reference: "$BASE", instruction: "FROM", line: 3, fix: "Declare ARG BASE before the first FROM"},
		{name: "valid default expression", recipe: "FROM ${BASE:-fallback.example/base}\n", code: "unsupported_expansion", argument: "BASE", reference: "${BASE:-fallback.example/base}", instruction: "FROM", line: 1},
		{name: "nested expression operands are not missing args", recipe: "FROM ${BASE:-${OTHER}}\n", code: "unsupported_expansion", argument: "BASE", reference: "${BASE:-${OTHER}}", instruction: "FROM", line: 1},
		{name: "valid pattern replacement", recipe: "ARG BASE=base.example/base\nFROM ${BASE//base/tools}\n", code: "unsupported_expansion", argument: "BASE", reference: "${BASE//base/tools}", instruction: "FROM", line: 2},
		{name: "automatic platform argument", recipe: "FROM base.example/$TARGETARCH\n", code: "builtin_arg", argument: "TARGETARCH", reference: "base.example/$TARGETARCH", instruction: "FROM", line: 1},
		{name: "platform flag needs no diagnostic", recipe: "FROM --platform=$BUILDPLATFORM base.example/base\n", hosts: []string{"base.example"}},
		{name: "substitution is not recursively rescanned", recipe: "ARG BASE\nFROM $BASE\n", args: map[string]string{"BASE": "base.example/$OTHER"}, code: "unresolved_reference", argument: "BASE", reference: "$BASE", instruction: "FROM", line: 2},
		{name: "continued instruction retains its start line", recipe: "# comment\nARG BASE\nFROM \\\n # comment within continuation\n ${BASE}\n", code: "missing_arg", argument: "BASE", reference: "${BASE}", instruction: "FROM", line: 3, fix: "Set build.args.BASE"},
		{name: "external copy expansion is only a scan limit", recipe: "FROM scratch\nCOPY --from=$TOOLS /bin /bin\n", code: "unresolved_reference", argument: "TOOLS", reference: "$TOOLS", instruction: "COPY", line: 2},
		{name: "external mount expansion is only a scan limit", recipe: "FROM scratch\nRUN --mount=from=$DATA,target=/data true\n", code: "unresolved_reference", argument: "DATA", reference: "$DATA", instruction: "RUN", line: 2},
		{name: "forward and numbered stages", recipe: "FROM scratch AS result\nCOPY --from=assets /data /data\nFROM assets.example/data AS assets\nCOPY --from=0 /a /b\n", hosts: []string{"assets.example"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const file = "docker/dev.Dockerfile"
			scan := ScanDockerfile(file, []byte(tc.recipe), tc.args)
			if !slices.Equal(scan.Hosts, tc.hosts) {
				t.Fatalf("hosts = %v, want %v", scan.Hosts, tc.hosts)
			}
			info := scan.Diagnostics[0]
			if info.Code != "static_scan" || info.Severity != "info" || info.File != file || info.Remediation != "" {
				t.Fatalf("inherent scan limit = %+v", info)
			}
			if tc.code == "" {
				if len(scan.Diagnostics) != 1 {
					t.Fatalf("ordinary scan has extra diagnostics: %+v", scan.Diagnostics)
				}
				return
			}
			if len(scan.Diagnostics) != 2 {
				t.Fatalf("diagnostics = %+v, want one source finding beside the scan limit", scan.Diagnostics)
			}
			d := scan.Diagnostics[1]
			if d.Code != tc.code || d.File != file || d.Line != tc.line || d.Instruction != tc.instruction || d.Reference != tc.reference || d.Argument != tc.argument || d.Message == "" {
				t.Fatalf("source diagnostic = %+v", d)
			}
			if tc.fix != "" {
				if d.Severity != "warning" || !strings.Contains(d.Remediation, tc.fix) {
					t.Fatalf("actionable diagnostic has no actual correction: %+v", d)
				}
			} else if d.Severity != "info" || d.Remediation != "" {
				t.Fatalf("scan limitation invented a configuration correction: %+v", d)
			}
		})
	}
}

func TestDockerfileDiscoveryAttributesEmptyArguments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, recipe string
		warnings     []string
	}{
		{
			name:     "empty prefix is not a missing tag",
			recipe:   "ARG PREFIX=\nARG TAG\nFROM ${PREFIX}alpine:${TAG}\n",
			warnings: []string{"TAG"},
		},
		{
			name:     "unset optional prefix is informational",
			recipe:   "ARG PREFIX\nARG TAG\nFROM ${PREFIX}alpine:${TAG}\n",
			warnings: []string{"TAG"},
		},
		{
			name:     "empty suffix is not a missing registry",
			recipe:   "ARG REGISTRY\nARG SUFFIX=\nFROM ${REGISTRY}/alpine${SUFFIX}\n",
			warnings: []string{"REGISTRY"},
		},
		{
			name:   "empty affixes are valid with a resolved image",
			recipe: "ARG PREFIX=\nARG SUFFIX=\nARG BASE=alpine:3.21\nFROM ${PREFIX}${BASE}${SUFFIX}\n",
		},
		{
			name:   "adjacent empty arguments have no unique cause",
			recipe: "ARG BASE\nARG ALTERNATIVE\nFROM ${BASE}${ALTERNATIVE}\n",
		},
		{
			name:   "independent gaps do not have a single proven repair",
			recipe: "ARG REGISTRY\nARG IMAGE\nFROM ${REGISTRY}/${IMAGE}\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			scan := ScanDockerfile("Dockerfile", []byte(tc.recipe), nil)
			var warnings []string
			for _, d := range scan.Diagnostics {
				if d.Severity == "warning" {
					warnings = append(warnings, d.Argument)
					if d.Code != "missing_arg" || !strings.Contains(d.Remediation, "build.args."+d.Argument) {
						t.Fatalf("warning does not repair its own argument: %+v", d)
					}
				} else if d.Remediation != "" {
					t.Fatalf("uncertain finding invented a correction: %+v", d)
				}
			}
			if !slices.Equal(warnings, tc.warnings) {
				t.Fatalf("warned arguments = %v, want %v; diagnostics: %+v", warnings, tc.warnings, scan.Diagnostics)
			}
		})
	}
}

func TestDockerfileDiscoveryExcludesHeredocBodies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, instructions string
	}{
		{name: "single quoted COPY", instructions: "COPY <<'EOF' /tmp/Dockerfile.template\nFROM $BASE\nFROM ignored.example/base AS assets\nEOF\n"},
		{name: "unquoted ADD", instructions: "ADD <<EOF /tmp/Dockerfile.template\nFROM $BASE\nFROM ignored.example/base AS assets\nEOF\n"},
		{name: "mixed quoted delimiter", instructions: "COPY <<E\"O\"'F' /tmp/template\nFROM $BASE\nEOF\n"},
		{name: "escaped delimiter", instructions: "COPY <<\\EOF /tmp/template\nFROM $BASE\nEOF\n"},
		{name: "space in quoted delimiter", instructions: "COPY <<'END DOC' /tmp/template\nFROM $BASE\nEND DOC\n"},
		{name: "tabs stripped but spaces are literal", instructions: "COPY <<-\"EOF\" /tmp/template\n\tFROM $BASE\n EOF\nFROM ignored.example/base AS assets\n\tEOF\n"},
		{name: "ordinary delimiter does not strip tabs", instructions: "COPY <<EOF /tmp/template\n\tEOF\nFROM $BASE\nEOF\n"},
		{name: "multiple bodies in source order", instructions: "COPY <<'ONE' <<-\"TWO\" /templates/\nFROM $BASE\nONE\n\tFROM ignored.example/base AS assets\n\tTWO\n"},
		{name: "RUN contains a shell heredoc", instructions: "RUN <<'SCRIPT'\ncat <<'TEMPLATE' >/tmp/template\nFROM $BASE\nFROM ignored.example/base AS assets\nTEMPLATE\nSCRIPT\n"},
		{name: "RUN file descriptor", instructions: "RUN cat 0<<'EOF' >/tmp/template\nFROM $BASE\nEOF\n"},
		{name: "shell test is not JSON", instructions: "RUN [ -d /tmp ] && cat <<'EOF' >/tmp/template\nFROM $BASE\nEOF\n"},
		{name: "continued COPY header", instructions: "COPY \\\n <<'EOF' /tmp/template\nFROM $BASE\nEOF\n"},
		{name: "continued delimiter", instructions: "COPY <<E\\\nOF /tmp/template\nFROM $BASE\nEOF\n"},
		{name: "ONBUILD COPY", instructions: "ONBUILD COPY <<'EOF' /tmp/template\nFROM $BASE\nEOF\n"},
		{name: "CRLF", instructions: "COPY <<'EOF' /tmp/template\r\nFROM $BASE\r\nEOF\r\n"},
		{name: "quoted literal is not a heredoc", instructions: "RUN printf '%s\\n' '<<EOF'\n"},
		{name: "JSON RUN has no Dockerfile heredoc", instructions: "RUN [\"sh\", \"-c\", \"printf '%s' '<<EOF'\"]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recipe := "FROM base.example/base\n" + tc.instructions +
				"COPY --from=assets /data /data\nCOPY --from=later /data /later\nFROM later.example/base AS later\nFROM $REAL\n"
			scan := ScanDockerfile("Dockerfile", []byte(recipe), nil)
			// The body must neither add ignored.example nor declare an assets
			// stage that hides the real external COPY's docker.io dependency.
			wantHosts := []string{"base.example", "docker.io", "later.example"}
			if !slices.Equal(scan.Hosts, wantHosts) || !slices.Equal(BaseHosts([]byte(recipe), nil), wantHosts) {
				t.Fatalf("heredoc changed credential hosts: %v, want %v", scan.Hosts, wantHosts)
			}
			if len(scan.Diagnostics) != 2 {
				t.Fatalf("heredoc body produced diagnostics: %+v", scan.Diagnostics)
			}
			d := scan.Diagnostics[1]
			if d.Code != "undeclared_arg" || d.Argument != "REAL" || d.File != "Dockerfile" || d.Line != strings.Count(recipe, "\n") {
				t.Fatalf("real instruction lost its source location: %+v", d)
			}
		})
	}
}

func TestDockerfileDiscoveryHeredocWithEscapeDirective(t *testing.T) {
	t.Parallel()
	recipe := "# escape=`\nFROM base.example/base\nCOPY <<E`\nOF /tmp/template\nFROM $BASE\nEOF\nFROM real.example/base\n"
	scan := ScanDockerfile("Dockerfile", []byte(recipe), nil)
	if !slices.Equal(scan.Hosts, []string{"base.example", "real.example"}) || len(scan.Diagnostics) != 1 {
		t.Fatalf("escape directive changed heredoc boundaries: %+v", scan)
	}
}

func TestDockerfileDiscoveryStopsAtUncertainHeredocBoundary(t *testing.T) {
	t.Parallel()
	for _, header := range []string{
		"COPY <<${END:-EOF} /tmp/template",
		"COPY ${DOC:-<<EOF} /tmp/template",
		"COPY <<'EOF' /tmp/template", // No terminator on disk.
	} {
		t.Run(header, func(t *testing.T) {
			t.Parallel()
			scan := ScanDockerfile("Dockerfile", []byte("FROM base.example/base\n"+header+"\nFROM $BASE\nFROM ignored.example/base\n"), nil)
			if !slices.Equal(scan.Hosts, []string{"base.example"}) || len(scan.Diagnostics) != 2 {
				t.Fatalf("uncertain body was interpreted as instructions: %+v", scan)
			}
			d := scan.Diagnostics[1]
			if d.Severity != "info" || d.Code != "static_scan" || d.Line != 2 || d.Remediation != "" {
				t.Fatalf("uncertain boundary invented corrective advice: %+v", d)
			}
		})
	}
}
