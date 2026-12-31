#!/bin/sh
# SPDX-License-Identifier: BSD-3-Clause
#
# Fetches the kernel, its modules and the EFI stub that the test guest is built from, so that every machine builds
# the same guest: the packages of Ubuntu 26.04, from a dated snapshot of the archive, pinned by version and sha256.
# Unpacks them without root into the cache directory given as the first argument, runs depmod on the modules, and
# prints the assignments the guest build reads, one per line:
#
#	TYTO_TEST_KERNEL=... TYTO_TEST_MODULES=... TYTO_TEST_STUB=...
#
# Needs curl, sha256sum, tar, depmod, flock, and dpkg-deb or ar. A package already in the cache is checked again before it is
# unpacked, but a tree already unpacked from the pinned one is taken as it is. To move a pin, take the Filename and SHA256
# of the new package from the snapshot's dists/resolute-updates/*/binary-amd64/Packages.xz, and the release it holds.
set -eu

snapshot=https://snapshot.ubuntu.com/ubuntu/20261215T000000Z
release=7.0.0-48-generic

image_deb=pool/main/l/linux-signed/linux-image-7.0.0-48-generic_7.0.0-48.48_amd64.deb
image_sha=2dbea377706d1344c0bd9e98d094356e9698311bdc4d7b0aa457b42417e7d109
modules_deb=pool/main/l/linux/linux-modules-7.0.0-48-generic_7.0.0-48.48_amd64.deb
modules_sha=0f87d62c2a7204e4e27e7b7f7a3915d39b920fc1fac145fc315564b2d3a0f39b
stub_deb=pool/universe/s/systemd/systemd-boot-efi_259.9-0ubuntu0.1_amd64.deb
stub_sha=d36e67be760f93c7dbca2e865667d7b235653c1843d83aa7e21d35ace52905e3

die() {
	echo "guest-kernel.sh: $*" >&2
	exit 1
}

[ $# -eq 1 ] && [ -n "$1" ] || die "usage: guest-kernel.sh CACHE_DIR"
for tool in curl sha256sum tar depmod flock; do
	command -v "$tool" >/dev/null 2>&1 || die "missing tool: $tool"
done
if ! command -v dpkg-deb >/dev/null 2>&1; then
	command -v ar >/dev/null 2>&1 || die "missing tool: dpkg-deb or ar"
fi

mkdir -p "$1"
cache=$(cd "$1" && pwd -P)
# Runs that share a cache take it in turn, so none reads a tree another is still making.
exec 9>"$cache/.lock"
flock 9 || die "cannot lock $cache"

# fetch DEB SHA: the verified package file under the cache; a bad download is removed.
fetch() {
	file=$cache/$(basename "$1")
	if [ -f "$file" ] && [ "$(sha256sum "$file" | cut -d' ' -f1)" = "$2" ]; then
		return 0
	fi
	rm -f "$file"
	curl -fsSL --retry 3 -o "$file.part" "$snapshot/$1" >&2 || die "cannot fetch $snapshot/$1"
	got=$(sha256sum "$file.part" | cut -d' ' -f1)
	if [ "$got" != "$2" ]; then
		rm -f "$file.part"
		die "sha256 mismatch for $(basename "$1"): want $2, got $got"
	fi
	mv "$file.part" "$file"
}

# unpack FILE DIR: the package's files under DIR, which is made fresh.
unpack() {
	rm -rf "$2"
	mkdir -p "$2"
	if command -v dpkg-deb >/dev/null 2>&1; then
		dpkg-deb -x "$1" "$2" || die "cannot unpack $(basename "$1")"
		return 0
	fi
	tmp=$2.ar
	rm -rf "$tmp"
	mkdir -p "$tmp"
	(cd "$tmp" && ar x "$1") || die "cannot unpack $(basename "$1")"
	for data in "$tmp"/data.tar*; do
		[ -f "$data" ] || die "no data member in $(basename "$1")"
		tar -xf "$data" -C "$2" || die "cannot unpack $(basename "$1")"
	done
	rm -rf "$tmp"
}

# unpacked NAME DEB SHA [FINISH]: the package's tree under the cache, unpacked once per pin and finished by FINISH where
# given. Its marker, naming the sha, is written last, so a run cut short leaves a tree the next run makes again.
unpacked() {
	dir=$cache/$1
	if [ "$(cat "$dir/.sha256" 2>/dev/null)" = "$3" ]; then
		return 0
	fi
	fetch "$2" "$3"
	unpack "$cache/$(basename "$2")" "$dir"
	if [ $# -eq 4 ]; then
		"$4"
	fi
	echo "$3" >"$dir/.sha256"
}

# The package keeps its modules under usr/lib; tools look under lib.
modules_indexed() {
	ln -s usr/lib "$cache/modules/lib" || die "cannot link the modules"
	depmod -b "$cache/modules" "$release" || die "depmod failed"
}

unpacked image "$image_deb" "$image_sha"
unpacked stub "$stub_deb" "$stub_sha"
unpacked modules "$modules_deb" "$modules_sha" modules_indexed

kernel=$cache/image/boot/vmlinuz-$release
stub=$cache/stub/usr/lib/systemd/boot/efi/linuxx64.efi.stub
[ -f "$kernel" ] || die "kernel image missing after unpack: $kernel"
[ -f "$stub" ] || die "stub missing after unpack: $stub"
[ -f "$cache/modules/lib/modules/$release/modules.dep" ] || die "modules.dep missing after depmod"

echo "TYTO_TEST_KERNEL=$kernel"
echo "TYTO_TEST_MODULES=$cache/modules"
echo "TYTO_TEST_STUB=$stub"
