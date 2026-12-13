// SPDX-License-Identifier: BSD-3-Clause

package importer

import "golang.org/x/sys/unix"

// parentFlags open a parent directory to look in, needing no right to list it.
const parentFlags = unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
