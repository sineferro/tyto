#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# What a registry and GitHub hold of a release's container images. The digest behind a release's name is in use, so an image is
# pushed under that name once, and only latest moves.
#
#   image-names.sh digest IMAGE:NAME    prints the digest it names, or nothing where there is none by that name
#   image-names.sh attested DIGEST      prints yes, or no where GitHub holds no attestation of it
#   image-names.sh latest IMAGE...      puts latest on the release that GitHub calls the latest, as a further tag of its digest
#
# latest looks at what is, and not at the release that the run is for: of two releases published close together the older one
# may be done last, and a prerelease or a repair of an older line is no reason to move it. Run it one at a time, and again as
# often as you like. It needs docker with buildx, a login to the registry, gh, jq and GITHUB_REPOSITORY; PRIVATE=true is for
# a repository that is private, whose images have no attestation to wait for. RELEASE is the release that the run is for, whose
# image is to be done by then: if that is the latest one and its image is not, nobody else would move latest, so it fails.
set -euo pipefail
shopt -s inherit_errexit
usage() {
	echo "usage: image-names.sh digest IMAGE:NAME | attested DIGEST | latest IMAGE..." >&2
	exit 2
}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# A registry that does not answer, or refuses, is an error: taken for a missing image, it would have one in use built anew.
digest() {
	if docker buildx imagetools inspect --format '{{json .Manifest}}' "$1" >"$work/found" 2>"$work/said"; then
		jq -er .digest "$work/found"
	elif ! grep -qxF -- "ERROR: $1: not found" "$work/said"; then
		cat "$work/said" >&2
		return 1
	fi
}

ask() { # ask PATH JQ: what GitHub's API says, or nothing where it has none
	if gh api "repos/$GITHUB_REPOSITORY/$1" --jq "$2" >"$work/found" 2>"$work/said"; then
		cat "$work/found"
	elif ! grep -qF '(HTTP 404)' "$work/said"; then
		cat "$work/said" >&2
		return 1
	fi
}

attested() {
	local n
	n=$(ask "attestations/$1" '.attestations | length')
	if [ "${n:-0}" -gt 0 ]; then echo yes; else echo no; fi
}

latest() {
	local release image is ready got moves=()
	release=$(ask releases/latest .tag_name)
	if [ -z "$release" ]; then
		echo "no release is the latest one yet, so nothing is named latest"
		return
	fi
	for image; do
		is=$(digest "$image:$release")
		ready=no
		if [ -n "$is" ]; then
			if [ "${PRIVATE-}" = true ]; then ready=yes; else ready=$(attested "$is"); fi
		fi
		if [ "$ready" = no ]; then
			echo "$image:$release, the latest release, is not pushed and attested yet, which the run that publishes it does"
			[ "$release" != "${RELEASE-}" ] || exit 1
			return
		fi
		moves+=("$image" "$is")
	done
	set -- "${moves[@]}"
	while [ $# -gt 0 ]; do
		got=$(digest "$1:latest")
		if [ "$got" != "$2" ]; then
			# As it is, and not within a new index of its own digest.
			docker buildx imagetools create --prefer-index=false --tag "$1:latest" "$1@$2" >&2
			got=$(digest "$1:latest")
			[ "$got" = "$2" ] || { echo "image-names.sh: $1:latest is ${got:-missing} and not $2" >&2; exit 1; }
		fi
		echo "$1:latest is $release, $2"
		shift 2
	done
}

[ $# -ge 2 ] || usage
case $1 in
digest) [ $# -eq 2 ] || usage; digest "$2" ;;
attested) [ $# -eq 2 ] || usage; attested "$2" ;;
latest) shift; latest "$@" ;;
*) usage ;;
esac
