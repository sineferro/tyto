#!/bin/sh
# SPDX-License-Identifier: BSD-3-Clause
#
# version.sh [TAG]
#
# Prints the version stamp of the module whose root it runs in, failing rather than guessing: a module
# unpacked inside another repository would otherwise take that repository's tag and hash. With TAG, which must
# be one of HEAD's, the stamp is that tag's: a commit may have several. Only release
# tags count, since moving tags such as latest say nothing of the code. The hash is cut at seven by hand,
# since git's short hash grows with core.abbrev or ambiguity; untracked files make the tree dirty
# whatever the builder's git config says, since they can be built.
set -eu
top=$(git rev-parse --show-toplevel)
if [ "$top" != "$(pwd -P)" ] || [ ! -f go.mod ]; then
	echo "version.sh: not at the top of the module's own git tree" >&2
	exit 1
fi
head=$(git rev-parse --verify HEAD)
hash=$(printf '%s' "$head" | cut -c1-7)
if [ $# -gt 0 ]; then
	if [ "$(git rev-parse --verify --quiet "refs/tags/$1^{commit}")" != "$head" ]; then
		echo "version.sh: $1 is not a tag of HEAD" >&2
		exit 1
	fi
	tag=$1
else
	# A release's commit may have the tags of its rehearsals too, such as v1.2.0-rc.1: the release's is the one meant.
	tag=$(git describe --tags --exact-match --match 'v[0-9]*' --exclude '*-*' 2>/dev/null) ||
		tag=$(git describe --tags --abbrev=0 --match 'v[0-9]*' 2>/dev/null) || tag=
fi
status=$(git --no-optional-locks status --porcelain --untracked-files=normal)
version=${tag:+$tag-}$hash
if [ -n "$status" ]; then
	version=$version-dirty
fi
printf '%s\n' "$version"
