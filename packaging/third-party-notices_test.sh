#!/usr/bin/env bash
# Tests packaging/third-party-notices.sh against the fixture module in
# packaging/testdata/third-party-notices: one command per case, each linking
# local modules whose licence files the fixture controls.
#
# - ok links a permissive module: the notices list it, its LICENSE and NOTICE
#   texts and the Go licence, and not the module the command does not link.
# - gpl, bare and unknown each add a module with a GPL licence, no licence file,
#   or a licence text the check does not recognise: the script refuses each,
#   names the module, and writes no notices file.
# - lookalike adds modules under BSD-4-Clause, Apache-2.0 with the Commons
#   Clause, and the JSON licence, each containing an allowed licence's text with
#   a restriction added: the script refuses all three.
#
# The fixture is copied to a directory whose path has a space, which the
# script's handling of module directories has to survive.

set -euo pipefail

root=$(git rev-parse --show-toplevel)
fixture="$root/packaging/testdata/third-party-notices"
notices="$root/packaging/third-party-notices.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

cp -R "$fixture" "$tmp/fixture with space"
cd "$tmp/fixture with space"
export GOWORK=off GOFLAGS=-mod=mod
for command in ok gpl bare unknown lookalike; do
	CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$tmp/$command" "./cmd/$command"
done

fail() {
	echo "third-party-notices: $*" >&2
	exit 1
}

"$notices" "$tmp/ok.txt" "$tmp/ok" || fail "refused the permissive fixture"
for want in \
	'example.com/permissive v0.0.0 => ./deps/permissive' \
	'Licence: MIT' \
	'Fixture permissive module' \
	'Copyright 2009 The Go Authors.'; do
	grep -qF "$want" "$tmp/ok.txt" || fail "the notices for ok lack: $want"
done
if grep -qF 'example.com/unused' "$tmp/ok.txt"; then
	fail "the notices for ok list example.com/unused, which ok does not link"
fi

refuses() {
	local command="$1" want="$2"
	if "$notices" "$tmp/$command.txt" "$tmp/$command" 2>"$tmp/$command.err"; then
		fail "accepted $command"
	fi
	grep -qF "$want" "$tmp/$command.err" || {
		cat "$tmp/$command.err" >&2
		fail "the refusal of $command does not say: $want"
	}
	if [ -e "$tmp/$command.txt" ]; then
		fail "wrote a notices file for $command after refusing it"
	fi
}

refuses gpl 'example.com/gpl v0.0.0 => ./deps/gpl: LICENSE is GPL, which is not allowed'
refuses bare 'example.com/bare v0.0.0 => ./deps/bare: no LICENSE, LICENCE or COPYING file'
refuses unknown 'example.com/unknown v0.0.0 => ./deps/unknown: LICENSE is not a recognised licence'
refuses lookalike 'example.com/bsd4 v0.0.0 => ./deps/bsd4: LICENSE is BSD-4-Clause, which is not allowed'
refuses lookalike 'example.com/commons v0.0.0 => ./deps/commons: LICENSE is Commons-Clause, which is not allowed'
refuses lookalike 'example.com/json v0.0.0 => ./deps/json: LICENSE is JSON, which is not allowed'

echo "third-party-notices: ok"
