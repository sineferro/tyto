#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# test-action.sh TYTO
#
# Tests action.yml with the program TYTO, as GitHub's runner would run it, on releases that a git and a curl of its own have. How
# a release is checked, and all that can go wrong with a program, has its tests in libhootl, beside the action that action.yml
# uses for that. LIBHOOTL is a work tree of libhootl to take that from, in place of the release that action.yml names. It needs
# go, node, curl and jq.
set -euo pipefail
[ "$(uname)" = Linux ] || { echo 'NOT RUN: the action is for Linux alone'; exit 0; }
tyto=$(realpath "$1")
cd "$(dirname "$0")/.."
work=$(mktemp -d)
export RUNNER_TEMP=$work/temp GITHUB_WORKSPACE=$work/workspace STATE=$work/state
mkdir "$RUNNER_TEMP" "$GITHUB_WORKSPACE" "$STATE" "$work/bin"

# start NAME INPUT=VALUE...: the step NAME
start() {
	# Through a pipe, as the runner reads it: a program that held the pipe would never let the step end.
	"$work/play" start -use sineferro/libhootl/actions/run-release="$LIBHOOTL/actions/run-release" \
		"$work/$1" . "${@:2}" 2>&1 | cat >"$work/$1.log"
}
# finish NAME: the end of the job, for the step NAME
finish() { "$work/play" end "$work/$1" >"$work/$1.end" 2>&1; }
out() { sed -n "s/^$2=//p" "$work/$1.out"; }
dir() { dirname "$(out "$1" act)"; }
redfish() { curl -sSkf -u "$(out "$1" username):$(out "$1" password)" "$(out "$1" redfish)/redfish/v1/$2"; }
power() { redfish "$1" Systems/1 | jq -r .PowerState; }
left() {
	echo "$(find "$RUNNER_TEMP" -mindepth 1 -maxdepth 1 | wc -l) directories, $(pgrep -fc "$RUNNER_TEMP/" || true) processes"
}
fail() {
	echo "test-action.sh: $*" >&2
	tail -n 20 "$work"/*.log "$work"/*.end >&2 || true
	exit 1
}
is() { [ "$2" = "$3" ] || fail "$1: '$2', and not '$3'"; }
has() { grep -qE -- "$2" "$work/$1" || fail "$1 does not have: $2"; }
refused() { # refused WORDS INPUT=VALUE...: the step fails, says why, and leaves nothing, and its end has nothing to say
	local why=$1
	shift
	if start refused "$@"; then fail "not refused: $why"; fi
	has refused.log "^::error::.*$why"
	is "after the refusal, $why" "$(left)" '0 directories, 0 processes'
	finish refused || fail "the end failed after the refusal: $why"
	is "the end after the refusal, $why" "$(cat "$work/refused.end")" ''
}
cleanup() {
	local file
	for file in "$RUNNER_TEMP"/*/pid; do
		if [ -e "$file" ]; then kill -KILL "$(cat "$file")" 2>/dev/null || true; fi
	done
	rm -rf "$work"
}
trap cleanup EXIT

# The commit that action.yml names has to be that of the release beside it. A commit that is not released is refused here.
pin=$(sed -n 's|.*uses: sineferro/libhootl/actions/run-release@||p' action.yml | sort -u)
if [ -z "${LIBHOOTL:-}" ]; then
	libhootl=$(${GO:-go} mod download -json "github.com/sineferro/libhootl@${pin#* # }") ||
		fail "action.yml names ${pin#* # } of libhootl, which is no release"
	is 'the commit of libhootl in action.yml' "${pin% # *}" "$(jq -r .Origin.Hash <<<"$libhootl")"
	LIBHOOTL=$(jq -r .Dir <<<"$libhootl")
fi
GOWORK=off ${GO:-go} build -C "$LIBHOOTL" -o "$work/play" ./internal/playaction

# Two in one job, the second with a login and a machine of its own.
start one program="$tyto" || fail 'the first does not start'
start two program="$tyto" roost="$PWD/testing/roost" platform=desync username=root \
	password=$' example password 2 \n' args=$'--seed=01\n\n  --node-number=3\n--deployment-id=two' ||
	fail 'the second does not start'
is 'the first' "$(power one)" On
is 'the second' "$(power two)" On
is 'the login that was given' "$(out two username) $(out two password)" 'root  example password 2 '
is 'the port of IPMI of a machine without it' "$(out one ipmi-port)" ''
[[ $(out two ipmi-port) =~ ^[1-9][0-9]*$ ]] || fail 'the second does not say where IPMI is'
is 'the flags of args' "$("$(out two act)" status | jq -r .seed)" 01
tr '\0' '\n' <"/proc/$(cat "$(dir two)/pid")/cmdline" >"$work/two.args"
is 'where it listens' "$(grep -cE '^--(admin-|ipmi-)?addr=127\.0\.0\.1:0$' "$work/two.args")" 3
is 'the session of the node, which a signal to the step does not reach' \
	"$(ps -o sid= -p "$(cat "$(dir one)/pid")" | tr -d ' ')" "$(cat "$(dir one)/pid")"

# Its program acts on the one machine alone, and says by its status that a call was refused.
"$(out one act)" machine/button-hold '{"computer":"host"}'
"$(out one act)" clock/advance '{"by":"10s"}' >"$work/advanced"
is 'the first, after its button was held' "$(power one)" Off
is 'the second, after that' "$(power two)" On
if "$(out one act)" machine/button-hold '{"computer":"none"}' >"$work/none" 2>&1; then fail 'act passed over a refusal'; fi
is 'the operator API by the other outputs' "$(curl -sS -o "$work/status" -w '%{http_code}' \
	-H "Authorization: Bearer $(out one token)" "$(out one operator)/status")" 200

# What is secret is masked before anything else is said, and stands nowhere else.
for step in one two; do
	for secret in password token; do
		is "the lines of $step with its $secret" "$(grep -nF "$(out "$step" "$secret")" "$work/$step.log" | cut -d: -f2-)" \
			"::add-mask::$(out "$step" "$secret")"
	done
	is "the first lines of $step" "$(head -n 2 "$work/$step.log" | grep -c '^::add-mask::')" 2
	if grep -qF "$(out "$step" token)" "/proc/$(cat "$(dir "$step")/pid")/cmdline"; then fail "a token is in an argument"; fi
done

# A port that is in use ends the start of a third, and the two go on.
if start three program="$tyto" redfish-port="$(out one redfish-port)"; then fail 'a port was given twice'; fi
has three.log '^::error::tyto ended with 2: .*cannot listen on --addr'
is 'after a third that did not start' "$(left)" '2 directories, 2 processes'

# The end of the job: the second's leaves the first, and the log is shown.
echo 'the last line' >>"$(dir two)/stderr"
finish two || fail 'the end of the second failed'
is 'after the end of the second' "$(left)" '1 directories, 1 processes'
is 'the first, after the end of the second' "$(power one)" Off
has two.end '^::group::What tyto logged'
has two.end '^the last line$'
# One that ended by itself.
kill -KILL "$(cat "$(dir one)/pid")"
while kill -0 "$(cat "$(dir one)/pid")" 2>/dev/null; do sleep 0.1; done
finish one || fail 'the end of the first failed'
has one.end '^::warning::tyto ended before the job did'
is 'after all' "$(left)" '0 directories, 0 processes'

refused 'platforms/none is refused' program="$tyto" platform=none
refused 'name the capture directory' program="$tyto" roost="$PWD/testing/roost"
refused "redfish-port: 'x' is no port" program="$tyto" redfish-port=x
refused 'password: it has a line break' program="$tyto" password=$'example\npassword'
refused 'username: it has a colon' program="$tyto" username=a:b
refused "args: '--seed 01' is not one flag" program="$tyto" args='--seed 01'
refused 'args: --addr is for the action' program="$tyto" args=--addr=0.0.0.0:0
refused 'ended with ENOENT' program=none

# One release, whose tag is annotated.
cat >"$work/bin/git" <<'STUB'
#!/usr/bin/env bash
[ "$*" = 'ls-remote --tags https://github.com/sineferro/tyto' ] || { echo "git stub: $*" >&2; exit 99; }
cat "$STATE/tags"
STUB
cat >"$work/bin/curl" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[ "$1 $2 $3 $4" = '-fsSL --retry 3 -o' ] || { echo "curl stub: $*" >&2; exit 99; }
cp "$STATE/${6#https://github.com/sineferro/tyto/releases/download/}" "$5"
STUB
chmod +x "$work/bin"/*
version=$(sed -n 's/^ *version: \(v[0-9][^ ]*\) #.*/\1/p' action.yml)
commit=$(printf 'a%.0s' {1..40}) object=$(printf 'c%.0s' {1..40})
printf '%s\trefs/tags/%s\n' "$object" "$version" "$commit" "$version^{}" >"$STATE/tags"
name=tyto-linux-$(case $(uname -m) in x86_64) echo amd64 ;; *) echo arm64 ;; esac)
mkdir "$STATE/$version"
# shellcheck disable=SC2016 # it is the program that expands $@
printf '#!/bin/sh\n[ "$1" != --version ] || { echo %s; exit; }\nexec "%s" "$@"\n' "$version-aaaaaaa" "$tyto" \
	>"$STATE/$version/$name"
(cd "$STATE/$version" && sha256sum "$name" >SHA256SUMS)
with_stubs=$work/bin:$PATH
PATH=$with_stubs start release || fail 'the release does not start'
has release.log "^This is tyto $version-aaaaaaa\$"
is 'the release' "$(power release)" On
finish release || fail 'the end of the release failed'
echo >>"$STATE/$version/$name"
PATH=$with_stubs refused 'is not what the release.s SHA256SUMS says'
echo 'test-action.sh: passed'
