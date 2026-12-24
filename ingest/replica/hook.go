// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package replica

import "github.com/sineferro/tyto/internal/identity"

// draw draws pseudonyms.
func draw(key []byte, values []identity.Original, o identity.Options) ([]string, error) {
	return identity.Pseudonyms(key, values, o)
}
