// SPDX-License-Identifier: BSD-3-Clause

// Package dirsync has the names in a directory outlast a loss of power.
package dirsync

import (
	"errors"
	"os"
)

// Sync writes the entries of dir to its disk, so that a file renamed into it is still there after a loss of power. The file's
// own bytes are its writer's to sync, before the rename. Some file systems refuse it, though the renames stand.
func Sync(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
