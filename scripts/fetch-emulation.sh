#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# Fetches what CI's live lanes run on into the directory DIR: the release of the project's QEMU build (qemu), and the public
# firmware images of the journeys of make emulation (sdk, catalina, romulus, gb200nvl, cpld), each pinned here by its URL and
# sha256. A part of the journey sdk, such as sdk-flash, names that image too. Prints the assignments that the make targets read,
# one per line, such as TYTO_TEST_BMC_IMAGE=... A download is kept in DIR/downloads, and one that is there is checked again,
# never trusted. Needs curl, sha256sum, tar and xz.
set -euo pipefail
if [ $# -lt 2 ]; then
	echo "usage: fetch-emulation.sh DIR NAME..." >&2
	exit 2
fi
mkdir -p "$1/downloads"
dir=$(cd "$1" && pwd -P)
shift

boot=https://github.com/legoater/qemu-aspeed-boot/raw

# fetched URL SHA: the path of the download, checked.
fetched() {
	local file=$dir/downloads/${1##*/}
	[ -f "$file" ] || { curl -fsSL --retry 3 -o "$file.part" "$1" && mv "$file.part" "$file"; }
	echo "$2  $file" | sha256sum -c - >&2 || { rm -f "$file"; exit 1; }
	echo "$file"
}

# image NAME VARIABLE SHA: takes the image from the standard input, checks it and prints its assignment.
image() {
	cat > "$dir/$1"
	echo "$3  $dir/$1" | sha256sum -c - >&2
	echo "$2=$dir/$1"
}

for name in "$@"; do
	case $name in
	qemu)
		got=$(fetched \
			https://github.com/sineferro/qemu-build/releases/download/11.2.0-sineferro-6/qemu-build-11.2.0-7af4558cf1dc-linux-x86_64.tar.xz \
			b8722e74fc97c46e6e726ce08833eecc9549cfff0a37f915c6a6c588210d713b)
		rm -rf "$dir/qemu"
		mkdir "$dir/qemu"
		tar -xJf "$got" -C "$dir/qemu" --strip-components=1
		# The release links its libraries statically but for the C library; one that is lacking fails here, with the loader's
		# own words, not as a guest that never started.
		"$dir/qemu/bin/qemu-system-x86_64" -version >&2
		"$dir/qemu/bin/qemu-system-arm" -version >&2
		echo "TYTO_TEST_QEMU=$dir/qemu/bin/qemu-system-x86_64"
		echo "TYTO_TEST_QEMU_ARM=$dir/qemu/bin/qemu-system-arm"
		;;
	sdk | sdk-*)
		got=$(fetched https://github.com/AspeedTech-BMC/openbmc/releases/download/v11.01/ast2600-default-image.tar.gz \
			3c5b4d4ccf27b0d208a073f98426db54cd751b96143180cd15df1a83978f832c)
		tar -xzOf "$got" ast2600-default-image/image-bmc |
			image sdk TYTO_TEST_BMC_IMAGE 78edb5c2b18c3fc253a035d324594f0b4df13c9f292867e8f7bbdde9ad3fc72f
		;;
	catalina)
		got=$(fetched \
			"$boot/a866feb5ef81245b4827a214584bf6bcc72939f6/images/catalina-bmc/obmc-phosphor-image-catalina-20250619123021.static.mtd.xz" \
			287402e1ba021991e06be1d098f509444a02a3d81a73a932f66528b159e864f9)
		xz -dc "$got" | image catalina TYTO_TEST_CATALINA_IMAGE 98d298c42b9141154b8891822f26d69a46ab94b270becda4a786acec6e0d87b9
		;;
	romulus)
		got=$(fetched \
			"$boot/52451b2472eeb40aa97e131aeea327e9d4a8a78a/images/romulus-bmc/openbmc-20250128071340/obmc-phosphor-image-romulus-20250128071340.static.mtd" \
			6d031376440c82ed9d087d25e9fa76aea75b42f80daa252ec402c0bc3cf6cf5b)
		image romulus TYTO_TEST_ROMULUS_IMAGE 6d031376440c82ed9d087d25e9fa76aea75b42f80daa252ec402c0bc3cf6cf5b < "$got"
		;;
	gb200nvl)
		got=$(fetched \
			"$boot/52451b2472eeb40aa97e131aeea327e9d4a8a78a/images/gb200nvl-bmc/openbmc-20250702182348/obmc-phosphor-image-gb200nvl-obmc-20250702182348.static.mtd.xz" \
			b84819317cb3dc762895ad507705978ef000bfc77c50c33a63bdd37921db0dbc)
		xz -dc "$got" | image gb200nvl TYTO_TEST_GB200NVL_IMAGE 2b54df16372483f17076ad5167c3b240922986a3b472e7534d9181da7946289a
		;;
	cpld)
		got=$(fetched \
			"$boot/52451b2472eeb40aa97e131aeea327e9d4a8a78a/images/catalina-bmc/openbmc-20251217025154/obmc-phosphor-image-catalina-20251217025154.static.mtd.xz" \
			23679fc8eb284d78163e271e13eccb0d16a459951632de3c6cf66b9b84d6972d)
		xz -dc "$got" | image cpld TYTO_TEST_CATALINA_CPLD_IMAGE f398fd49807dfdcaa3bfe9cbdb14929fdba354b18b5106da94683a1ac21f128a
		;;
	*)
		echo "fetch-emulation.sh: there is no $name" >&2
		exit 2
		;;
	esac
done
