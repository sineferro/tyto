// SPDX-License-Identifier: BSD-3-Clause

//go:build !linux

package vm

// hasTaps is false where the program has no tap to give a card: a setting that names one is refused.
const hasTaps = false

func openTap(name string) error { return &TapError{name} }
