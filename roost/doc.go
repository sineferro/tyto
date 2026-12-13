// SPDX-License-Identifier: BSD-3-Clause

// Package roost is the layout of a roost: a directory holding one site's characterization data, its families,
// platform trees and machines, beside its captures. tyto creates a roost, checks one, and points its runs at one; the
// simulator never reads it. A machine is the oracle a test builds its fixture from: its resources and the way its BMC
// answers, as plain data, each resource there in the variants its condition on the machine's switches selects.
package roost
