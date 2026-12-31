#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# Says whether the pull request that is checked out as GitHub merges it changes documentation alone: prints docs=yes or
# docs=no. HEAD is that merge, and its first parent is the branch it goes to. Everything else counts as code: a commit that is
# no merge, a merge that changes nothing, and any other event than a pull request, which GITHUB_EVENT_NAME names.
set -euo pipefail
docs=no
if [ "${GITHUB_EVENT_NAME:-}" = pull_request ] && git rev-parse -q --verify 'HEAD^2' > /dev/null; then
	changed=$(git diff --name-only --no-renames 'HEAD^1' HEAD)
	if [ -n "$changed" ] && ! grep -qvE '^docs/|\.md$' <<< "$changed"; then docs=yes; fi
fi
echo "docs=$docs"
