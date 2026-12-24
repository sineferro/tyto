#!/usr/bin/env bash
# Proves that the untagged pass, make test-release, catches a release build that misbehaves where only a release build
# can: each mutant below changes one file that only the build without the testhooks tag compiles, in a copy of the
# work tree, and the pass must fail on every one. Run it when a !testhooks file, or the pass's selection, changes.
# A mutant that no longer applies, or no longer builds, fails the script too: it must be kept in step with its file.
set -euo pipefail
root=$(git rev-parse --show-toplevel)
# The copy is of no workspace, and the release is built without one.
export GOWORK=off
tmp=$(mktemp -d "${TMPDIR:-/tmp}/release-mutants.XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
tree=$tmp/tree
mkdir "$tree"
# Only what git tracks or would track: an ignored path may hold raw output.
(cd "$root" && git ls-files -z --cached --others --exclude-standard | while IFS= read -r -d '' f; do
  [[ -e "$f" ]] && printf '%s\0' "$f"
done | tar --null -T - -cf -) | tar -C "$tree" -xf -
# The tests list the test roost through git.
git -C "$tree" init -q && git -C "$tree" add -A

# Uncached: go test's cache keys on the test binary, which a mutant reached only through a build the test makes leaves
# unchanged.
pass() { make -C "$tree" --no-print-directory test-release COUNT=1 > "$tmp/log" 2>&1; }

if ! pass; then
  cat "$tmp/log"; echo "release-mutants: the untagged pass fails with no mutant"; exit 1
fi
survived=0
# mutant NAME FILE PERL: PERL rewrites FILE, whole, and must change it.
mutant() {
  local name=$1 file=$tree/$2 prog=$3
  cp "$file" "$tmp/orig"
  perl -0777 -pi -e "$prog" "$file"
  if cmp -s "$file" "$tmp/orig"; then
    echo "release-mutants: $name: no longer applies to $2"; exit 1
  fi
  if ! (cd "$tree" && go vet "./$(dirname "$2")" > "$tmp/log" 2>&1); then
    cat "$tmp/log"; echo "release-mutants: $name: does not build"; exit 1
  fi
  if pass; then
    echo "survived: $name"; survived=1
  else
    echo "killed:   $name"
  fi
  cp "$tmp/orig" "$file"
}

mutant 'a node refuses to start' node/hook.go \
  's/import \(\n/import (\n\t"errors"\n/ and '\
's/func started\(\) error \{ return nil \}/func started() error { return errors.New("x") }/'
mutant 'a node fails every snapshot' node/hook.go \
  's/import \(\n/import (\n\t"errors"\n/ and '\
's/func snapshotFault\(\) error \{ return nil \}/func snapshotFault() error { return errors.New("x") }/'
mutant 'a node times its lives on a clock that stands still' node/hook.go \
  's/import \(\n/import (\n\t"time"\n/ and '\
's/return clock.Real\(\)/return clock.NewDriven(time.Unix(0, 0))/'
mutant 'a node opens no virtual machine for its host' node/hook.go \
  's/import \(\n/import (\n\t"errors"\n/ and '\
's/v, err := vm.Open\(s, c\)/v, err := vm.Open(s, c); err = errors.Join(err, errors.New("x"))/'
mutant 'a node opens its host with no configuration of its own' node/hook.go \
  's/func hostConfig\(c vm.Config, _ int\) vm.Config \{ return c \}/func hostConfig(vm.Config, int) vm.Config { return vm.Config{} }/'
mutant 'a scaffold binds one signal fewer' author/hook.go \
  's/\{ return maxSignals \}/{ return maxSignals - 1 }/'
mutant 'the monitor stream of a host is wrapped' machine/vm/hook.go \
  's/\{ return p\.Monitor \}/{ return struct{ net.Conn }{p.Monitor} }/'
mutant 'a host panics on its console text' machine/vm/hook.go \
  's/tapConsole\(\*proc, \[\]byte\) \{\}/tapConsole(*proc, []byte) { panic("console") }/'
mutant 'an emulated controller stops at a hook' emulated/hook.go \
  's/func \(\*Controller\) hookQueued\(Word\)   \{\}/func (*Controller) hookQueued(Word) { panic("hook") }/'
mutant 'an emulated controller stops at its turn hook' emulated/hook.go \
  's/func \(\*Controller\) hookTurn\(\)         \{\}/func (*Controller) hookTurn() { panic("hook") }/'
mutant 'a relay of an emulated controller stops at its hook' node/board/hook.go \
  's/func relayAt\(string\) \{\}/func relayAt(string) { panic("hook") }/'
mutant 'a program runs under a reaper on Linux' internal/qemu/reaped_linux.go \
  's/const reaped = false/const reaped = true/'
exit $survived
