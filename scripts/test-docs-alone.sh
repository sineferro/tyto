#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# Tests docs-alone.sh on pull requests of a repository made for it.
set -euo pipefail
script=$(cd "$(dirname "$0")" && pwd -P)/docs-alone.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.com GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.com
cd "$work"
git init -q -b main
mkdir -p docs/guides code/docs
touch docs/guides/a.md README.md main.go docs/picture.svg code/docs/b.go
git add .
git commit -q -m base

# says WANT EVENT WHAT: what the script says of what is checked out.
says() {
	got=$(GITHUB_EVENT_NAME=$2 "$script")
	[ "$got" = "docs=$1" ] || { echo "$3: it says $got, want docs=$1"; exit 1; }
}

# pull WANT WHAT COMMAND: a pull request in which COMMAND makes the change, merged as GitHub merges it for a run, while main
# has gone on with code.
pull() {
	git checkout -q -B change main
	(eval "$3") > /dev/null
	git add -A
	git commit -q --allow-empty -m change
	git checkout -q -B merged main
	echo "of main: $2" >> main.go
	git commit -qam 'main goes on'
	git merge -q --no-ff -m merge change
	says "$1" pull_request "$2"
}
pull yes 'a page' 'echo x >> docs/guides/a.md'
pull yes 'a page, the readme and a picture' 'echo x | tee -a docs/guides/a.md README.md docs/picture.svg'
pull yes 'a page taken away' 'git rm -q docs/guides/a.md'
pull yes 'a page elsewhere' 'echo x > code/page.md'
says no push 'the merge of a page, on main'
pull no 'code' 'echo x >> code/docs/b.go'
pull no 'a page and code' 'echo x >> docs/guides/a.md; echo x >> code/docs/b.go'
pull no 'code that becomes a page' 'git mv code/docs/b.go docs/b.go'
pull no 'code whose name only starts like a page' 'echo x > code/a.md.go'
pull no 'nothing' ':'
git checkout -q change
says no pull_request 'a commit that is no merge'
