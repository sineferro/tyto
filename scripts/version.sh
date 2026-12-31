#!/bin/sh
# SPDX-License-Identifier: BSD-3-Clause
#
# Prints the version of the source whose root it runs in, for a build to stamp into the program. The script is libhootl's, in the
# version that go.mod names, and Go fetches it if it is not there yet.
set -eu
go=${GO:-go} module=github.com/sineferro/libhootl
"$go" mod download "$module"
exec sh "$("$go" list -m -f '{{.Dir}}' "$module")/scripts/version.sh" "$@"
