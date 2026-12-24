// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package roost

// parse is parseMachine, which a test replaces to hold a parse under way.
var parse = parseMachine
