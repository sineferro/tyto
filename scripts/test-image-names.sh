#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# Tests image-names.sh with a docker and a gh of its own: a registry that is a directory, and a GitHub that is a few files.
set -euo pipefail
script=$(cd "$(dirname "$0")" && pwd -P)/image-names.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
cat >"$work/bin/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
file() { echo "$STATE/registry/${1//\//_}"; }
case "$1 $2 $3" in
"buildx imagetools inspect")
	[ "$4 $5" = '--format {{json .Manifest}}' ] || { echo "docker stub: $*" >&2; exit 99; }
	[ ! -e "$STATE/registry-down" ] || { echo "ERROR: failed to authorize: 403 Forbidden" >&2; exit 1; }
	[ -e "$(file "$6")" ] || { echo "ERROR: $6: not found" >&2; exit 1; }
	printf '{"digest":"%s"}\n' "$(cat "$(file "$6")")"
	;;
"buildx imagetools create")
	[ "$4 $5" = '--prefer-index=false --tag' ] || { echo "docker stub: $*" >&2; exit 99; }
	echo "$6 $7" >>"$STATE/moves"
	[ ! -e "$STATE/registry-full" ] || { echo "ERROR: 500 Internal Server Error" >&2; exit 1; }
	if [ -e "$STATE/rewrites" ]; then echo sha256:other >"$(file "$6")"; else echo "${7#*@}" >"$(file "$6")"; fi
	;;
*) echo "docker stub: $*" >&2; exit 99 ;;
esac
STUB
cat >"$work/bin/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
none() { echo '{"message":"Not Found"}'; echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
if [ -e "$STATE/github-down" ] || [[ -e "$STATE/attestations-down" && $2 = */attestations/* ]]; then
	echo "gh: Server Error (HTTP 502)" >&2; exit 1
fi
case "$*" in
"api repos/some/project/releases/latest --jq .tag_name")
	[ -e "$STATE/latest" ] || none
	cat "$STATE/latest"
	;;
"api repos/some/project/attestations/sha256:"*" --jq .attestations | length")
	digest=${2##*/}
	[ ! -e "$STATE/empty-list" ] || { echo 0; exit; }
	grep -qxF "$digest" "$STATE/attested" || none
	echo 1
	;;
*) echo "gh stub: $*" >&2; exit 99 ;;
esac
STUB
chmod +x "$work/bin/docker" "$work/bin/gh"
export PATH="$work/bin:$PATH" STATE="$work/state" GITHUB_REPOSITORY=some/project
unset PRIVATE RELEASE
image=example.com/some/project
failed=0

start() { # start NAME: a registry and a GitHub with nothing in them
	name=$1
	rm -rf "$STATE"
	mkdir -p "$STATE/registry"
	: >"$STATE/moves"
	: >"$STATE/attested"
}
pushed() { echo "$2" >"$STATE/registry/${1//\//_}"; }           # pushed IMAGE:NAME DIGEST
released() { pushed "$1" "$2"; echo "$2" >>"$STATE/attested"; } # released IMAGE:NAME DIGEST: pushed, and attested
github_latest() { echo "$1" >"$STATE/latest"; }                 # github_latest RELEASE
run() { code=0; "$script" "$@" >"$work/out" 2>"$work/err" || code=$?; }
fail() { echo "FAIL $name: $1"; sed 's/^/     /' "$work/out" "$work/err"; failed=1; }
want() { # want CODE LATEST MOVES: the exit code, what latest names in the end, and how often it was moved
	local is
	is=$(cat "$STATE/registry/${image//\//_}:latest" 2>/dev/null || echo none)
	[ "$code" = "$1" ] || fail "exit code $code, want $1"
	[ "$is" = "$2" ] || fail "latest is $is, want $2"
	[ "$(wc -l <"$STATE/moves")" -eq "$3" ] || fail "moved: $(cat "$STATE/moves"), want $3 moves"
}
says() { [ "$(cat "$work/out")" = "$1" ] || fail "said $(cat "$work/out"), want $1"; }

start "the newest release gets latest"
released "$image:v1" sha256:1; released "$image:v2" sha256:2; pushed "$image:latest" sha256:1; github_latest v2
run latest "$image"; want 0 sha256:2 1
name="a second run moves nothing"
run latest "$image"; want 0 sha256:2 1

start "the first latest there is"
released "$image:v1" sha256:1; github_latest v1
run latest "$image"; want 0 sha256:1 1

start "a prerelease or a repair of an older line leaves it"
released "$image:v2" sha256:2; pushed "$image:latest" sha256:2; github_latest v2
released "$image:v3-rc.1" sha256:3; released "$image:v1.1" sha256:11
run latest "$image"; want 0 sha256:2 0

start "only prereleases so far"
released "$image:v1-rc.1" sha256:1
run latest "$image"; want 0 none 0; says "no release is the latest one yet, so nothing is named latest"

# GitHub drops a waiting job for a later one, so the older release's may be the only one that runs.
start "two releases close together, the older one's job done last or alone"
released "$image:v1" sha256:1; released "$image:v2" sha256:2; pushed "$image:latest" sha256:1; github_latest v2
run latest "$image"; run latest "$image"; want 0 sha256:2 1

start "the latest release has no image yet"
released "$image:v1" sha256:1; pushed "$image:latest" sha256:1; github_latest v2
run latest "$image"; want 0 sha256:1 0
name="or one that is not attested yet"
pushed "$image:v2" sha256:2
run latest "$image"; want 0 sha256:1 0
name="whose own run fails, and that of another does not"
RELEASE=v2 run latest "$image"; want 1 sha256:1 0
RELEASE=v1 run latest "$image"; want 0 sha256:1 0
name="which a private repository does not wait for"
PRIVATE=true run latest "$image"; want 0 sha256:2 1

start "all the images of a release, or none"
released "$image:v2" sha256:2; pushed "$image:latest" sha256:1; pushed "$image-b:latest" sha256:b1; github_latest v2
run latest "$image" "$image-b"; want 0 sha256:1 0
released "$image-b:v2" sha256:b2
run latest "$image" "$image-b"; want 0 sha256:2 2
[ "$(cat "$STATE/registry/${image//\//_}-b:latest")" = sha256:b2 ] || fail "the second image's latest did not move"

start "a failure to move it, and the run after it"
released "$image:v2" sha256:2; pushed "$image:latest" sha256:1; github_latest v2; touch "$STATE/registry-full"
run latest "$image"; want 1 sha256:1 1
rm "$STATE/registry-full"
run latest "$image"; want 0 sha256:2 2

start "GitHub does not answer"
released "$image:v2" sha256:2; pushed "$image:latest" sha256:1; github_latest v2; touch "$STATE/github-down"
run latest "$image"; want 1 sha256:1 0
run attested sha256:2; want 1 sha256:1 0; says ""
rm "$STATE/github-down"; touch "$STATE/attestations-down"
run latest "$image"; want 1 sha256:1 0

start "the registry gives it another digest"
released "$image:v2" sha256:2; github_latest v2; touch "$STATE/rewrites"
run latest "$image"; want 1 sha256:other 1

start "an image that exists"
released "$image:v1" sha256:1
run digest "$image:v1"; want 0 none 0; says sha256:1
run attested sha256:1; want 0 none 0; says yes
name="one that was pushed and not attested"
run attested sha256:2; want 0 none 0; says no
touch "$STATE/empty-list"
run attested sha256:1; want 0 none 0; says no
name="one that is missing"
run digest "$image:v2"; want 0 none 0; says ""
name="a registry that refuses is not an image that is missing"
touch "$STATE/registry-down"
run digest "$image:v2"; want 1 none 0; says ""

[ "$failed" -ne 0 ] || echo "image-names.sh does what its header says"
exit "$failed"
