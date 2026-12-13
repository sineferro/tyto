// SPDX-License-Identifier: BSD-3-Clause

//go:build unix && !linux && !darwin && !freebsd

package importer

import "golang.org/x/sys/unix"

// parentFlags open a parent directory to look in.
const parentFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
