// SPDX-License-Identifier: BSD-3-Clause

// Package pins is a node's pin table: values forced into the resources its controllers answer, until cleared.
//
// A pin names a controller, a path and a place in the body, a JSON pointer or a metric report's entry, and gives one
// JSON value. Over applies the pins to a body on its way out in the captured value's form and changes nothing else in
// it. The table is bounded in count and in bytes, safe for concurrent use, and never part of a node's state: a pin
// bypasses what the node holds, so no snapshot keeps it.
package pins
