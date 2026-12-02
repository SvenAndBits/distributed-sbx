#!/usr/bin/env bash
# Third-party notices for the Go programs this repository ships (IDL 0115).
#
#   packaging/third-party-notices.sh OUT BINARY...
#       Write OUT: the licence and notice texts of every Go module linked into
#       the given binaries, and of the Go standard library and runtime. The
#       modules are read out of the binaries' own build information
#       (`go version -m`), so the file lists exactly what is linked into them,
#       for the platform and build tags they were built with.
#
#   packaging/third-party-notices.sh --check
#       Check every shipped command on every shipped platform and build-tag
#       set, from `go list -deps`, without building anything. `make lint` runs
#       this.
#
# Both fail when a module has no licence file, or when its licence file is not
# recognised as one of the allowed licences below.
#
# Run from the root of the Go module the binaries were built from: a module
# replaced by a local directory is resolved against it.
set -euo pipefail

# Byte order for every glob and sort, so the same modules give the same file.
export LC_ALL=C

# The Go standard library's and runtime's licence. A copy, because the Go
# toolchain devbox installs from nixpkgs ships without its LICENSE file; the
# check below compares it with the toolchain's own wherever that has one.
go_licence="$(dirname "${BASH_SOURCE[0]}")/golang/LICENSE"

# Permissive licences only: the repository is licensed under AGPL-3.0-only and
# also individually (ADR 0063), so a dependency's licence must allow both.
allowed=(Apache-2.0 BSD-2-Clause BSD-3-Clause ISC MIT)

# A module's own licence file, the one that is classified. Other licence-like
# files at the module root — LICENSE-<part>, LICENSE.docs, NOTICE, PATENTS — are
# copied into the notices verbatim but not classified: they cover parts of the
# module (documentation, logos, transpiled C, test-only code) or are inventories
# of further components, and the module's own licence is what governs it.
primary_pattern='^(licen[cs]e|copying)(\.(txt|md))?$'
notice_pattern='^(licen[cs]e|copying|notice|patents|unlicense)([-._].*)?$'

# Prints the licences recognised in a licence text, one SPDX identifier per
# line. Recognises the allowed licences and the copyleft licences an audit has
# to name; anything else prints nothing and is rejected as unrecognised.
classify() {
	local text
	text=$(tr '[:upper:]' '[:lower:]' <"$1" | tr -d '*#>' | tr -s '[:space:]' ' ')
	if [[ $text == *"apache license"*"version 2.0"* ]]; then echo Apache-2.0; fi
	if [[ $text == *"permission is hereby granted, free of charge, to any person obtaining a copy"* ]]; then echo MIT; fi
	if [[ $text =~ permission\ to\ use,\ copy,\ modify,\ and(/or)?\ distribute\ this\ software\ for\ any\ purpose\ with\ or\ without\ fee ]]; then echo ISC; fi
	if [[ $text == *"redistribution and use in source and binary forms"* ]]; then
		if [[ $text == *"advertising materials mentioning features or use of this software"* ]]; then
			echo BSD-4-Clause
		elif [[ $text == *"endorse or promote"* ]]; then
			echo BSD-3-Clause
		else
			echo BSD-2-Clause
		fi
	fi
	# Restrictions added to a permissive text, which the matches above do not see.
	if [[ $text == *"commons clause"* ]]; then echo Commons-Clause; fi
	if [[ $text == *"shall be used for good, not evil"* ]]; then echo JSON; fi
	if [[ $text =~ mozilla\ public\ license,?\ (version\ )?2\.0 ]]; then echo MPL-2.0; fi
	if [[ $text == *"gnu affero general public license"* ]]; then echo AGPL; fi
	if [[ $text == *"gnu lesser general public license"* || $text == *"gnu library general public license"* ]]; then echo LGPL; fi
	if [[ $text == *"gnu general public license"* ]]; then echo GPL; fi
}

is_allowed() {
	local licence
	for licence in "${allowed[@]}"; do
		if [ "$1" = "$licence" ]; then return 0; fi
	done
	return 1
}

failures=()
licences=""

# Sets `licences` to the licences of the licence file $2 of the component named
# $1, or records a failure and leaves it empty when the file holds no allowed
# licence or any other one. Not a command substitution: the failure has to reach
# `failures` in this shell.
licences_of() {
	local name="$1" file="$2" found licence
	licences=""
	found=$(classify "$file" | sort -u | tr '\n' ' ')
	found="${found% }"
	if [ -z "$found" ]; then
		failures+=("$name: $(basename "$file") is not a recognised licence (allowed: ${allowed[*]})")
		return
	fi
	for licence in $found; do
		if ! is_allowed "$licence"; then
			failures+=("$name: $(basename "$file") is $licence, which is not allowed (allowed: ${allowed[*]})")
			return
		fi
	done
	licences="${found// /, }"
}

# The licence and notice files at the root of a directory, sorted.
notice_files() {
	local file name
	for file in "$1"/*; do
		name="${file##*/}"
		if [ -f "$file" ] && [[ ${name,,} =~ $notice_pattern ]]; then
			echo "$file"
		fi
	done
}

rule='================================================================================'

# Writes the notices for the modules on stdin to stdout. Each line is
# "<path> <version> <replacement or -> <directory>", tab-separated. $1 is the Go
# version of the binaries; $2 names them.
render() {
	local go_version="$1" programs="$2" path version replacement dir file name base primary go_licences entry
	local modules=() summary=() sections=() files=()

	while IFS=$'\t' read -r path version replacement dir; do
		modules+=("$path"$'\t'"$version"$'\t'"$replacement"$'\t'"$dir")
	done

	licences_of "Go $go_version" "$go_licence"
	go_licences="$licences"
	summary+=("$(printf '%-60s %s' "Go standard library and runtime $go_version" "$go_licences")")

	for entry in "${modules[@]}"; do
		IFS=$'\t' read -r path version replacement dir <<<"$entry"
		name="$path $version"
		if [ "$replacement" != - ]; then name="$name => $replacement"; fi

		if [ -z "$dir" ] || [ ! -d "$dir" ]; then
			failures+=("$name: the module's source is not in the module cache")
			continue
		fi

		primary=""
		mapfile -t files < <(notice_files "$dir")
		for file in "${files[@]}"; do
			base="${file##*/}"
			if [[ ${base,,} =~ $primary_pattern ]]; then
				primary="$file"
				break
			fi
		done
		if [ -z "$primary" ]; then
			failures+=("$name: no LICENSE, LICENCE or COPYING file at the module root")
			continue
		fi
		licences_of "$name" "$primary"
		if [ -z "$licences" ]; then
			continue
		fi
		summary+=("$(printf '%-60s %s' "$path $version" "$licences")")
		sections+=("$name"$'\t'"$licences"$'\t'"$dir")
	done

	if [ "${#failures[@]}" -gt 0 ]; then
		return
	fi

	echo "Third-party software in $programs"
	echo
	echo "The programs named above link the Go standard library and runtime and the Go"
	echo "modules listed below. Their licence and notice texts follow the list."
	echo
	printf '%s\n' "${summary[@]}"

	echo
	echo "$rule"
	echo "Go standard library and runtime $go_version"
	echo "Licence: $go_licences"
	echo
	echo "--- LICENSE ---"
	cat "$go_licence"

	for entry in "${sections[@]}"; do
		IFS=$'\t' read -r name licences dir <<<"$entry"
		echo
		echo "$rule"
		echo "$name"
		echo "Licence: $licences"
		mapfile -t files < <(notice_files "$dir")
		for file in "${files[@]}"; do
			echo
			echo "--- $(basename "$file") ---"
			cat "$file"
		done
	done
}

fail_if_any() {
	if [ "${#failures[@]}" -gt 0 ]; then
		echo "Third-party licence check failed:" >&2
		printf '  %s\n' "${failures[@]}" >&2
		exit 1
	fi
}

# The commands that ship, and where. Host commands are in the .debs, tarballs,
# Homebrew archives and the hub's image; guest commands are in the guest
# filesystem image the node packages carry. The sandbox-capable node is the
# node built with cgo and the sandbox tags (`packaging/sandbox-node.sh`).
check() {
	local format='{{with .Module}}{{if not .Main}}{{.Path}}	{{.Version}}	{{with .Replace}}{{.Path}}{{with .Version}}@{{.}}{{end}}{{else}}-{{end}}	{{.Dir}}{{end}}{{end}}'
	local commands=(
		./daemon/cmd/distributed-node
		./hubd/cmd/distributed-hubd
		./doctor/cmd/distributed-doctor
		./claudedesktop/cmd/distributed-claude-desktop
		./vault/cmd/distributed-vault
		./fleet/cmd/distributed-fleet
		./daemon/cmd/distributed-mcp
		./daemon/cmd/distributed-browser
		./daemon/cmd/distributed-ssh-agent
		./daemon/cmd/distributed-fleet-agent
		./vault/cmd/docker-credential-distributed
	)
	local platform os arch
	{
		for platform in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
			os="${platform%/*}" arch="${platform#*/}"
			CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go list -deps -f "$format" "${commands[@]}"
			if [ "$platform" != darwin/amd64 ]; then
				CGO_ENABLED=1 GOOS="$os" GOARCH="$arch" go list -deps -tags 'sandboxvm microsandbox_ffi_path' \
					-f "$format" ./daemon/cmd/distributed-node
			fi
		done
	} | sort -u >"$tmp/modules"

	render "$(go env GOVERSION)" "every shipped command" <"$tmp/modules" >/dev/null
	local toolchain_licence
	toolchain_licence="$(go env GOROOT)/LICENSE"
	if [ -f "$toolchain_licence" ] && ! cmp -s "$toolchain_licence" "$go_licence"; then
		failures+=("$go_licence differs from $toolchain_licence; copy the toolchain's")
	fi
	fail_if_any
	echo "Third-party licences: $(wc -l <"$tmp/modules" | tr -d ' ') modules, all allowed (${allowed[*]})."
}

# The modules linked into the binaries, out of their build information.
write() {
	local out="$1" binary root path version replacement dir ref
	shift
	root=$(dirname "$(go env GOMOD)")

	for binary in "$@"; do
		go version -m "$binary" | awk -F'\t' '
			$2 == "=>" { print p "\t" v "\t" ($4 == "(devel)" ? $3 : $3 "@" $4); p = ""; next }
			{ if (p != "") print p "\t" v "\t-"; p = "" }
			$2 == "dep" { p = $3; v = $4 }
			END { if (p != "") print p "\t" v "\t-" }'
	done | sort -u >"$tmp/linked"

	while IFS=$'\t' read -r path version replacement; do
		case "$replacement" in
		-) ref="$path@$version" ;;
		.* | /*) dir="$root/$replacement" ref="" ;;
		*) ref="$replacement" ;;
		esac
		if [ -n "$ref" ]; then
			dir=$(go mod download -json "$ref" | sed -n 's/^[[:space:]]*"Dir": "\(.*\)",\{0,1\}$/\1/p')
		fi
		printf '%s\t%s\t%s\t%s\n' "$path" "$version" "$replacement" "$dir"
	done <"$tmp/linked" >"$tmp/modules"

	local go_versions programs=""
	go_versions=$(for binary in "$@"; do go version "$binary" | awk '{ print $NF }'; done | sort -u | tr '\n' ' ')
	for binary in "$@"; do programs="$programs${programs:+, }$(basename "$binary")"; done

	render "${go_versions% }" "$programs" <"$tmp/modules" >"$tmp/notices"
	fail_if_any
	mkdir -p "$(dirname "$out")"
	install -m 0644 "$tmp/notices" "$out"
}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

if [ "${1:-}" = --check ]; then
	check
elif [ "$#" -ge 2 ]; then
	write "$@"
else
	echo "usage: $0 OUT BINARY... | --check" >&2
	exit 2
fi
