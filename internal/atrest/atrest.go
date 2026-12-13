// SPDX-License-Identifier: BSD-3-Clause

package atrest

import (
	"errors"
	"os"
)

// WriteFile writes data to a new file at path, readable by its owner alone. It never writes over
// an existing file.
func WriteFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}
