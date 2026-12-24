// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package roost

import "github.com/sineferro/tyto/internal/yamlread"

// parse is parseMachine, whose calls a test holds under way.
func parse(key string, data []byte, shared *yamlread.Reader) (*Oracle, bool, error) {
	return parseMachine(key, data, shared)
}
