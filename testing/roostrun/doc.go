// SPDX-License-Identifier: BSD-3-Clause

// Package roostrun runs the scenarios of a roost on its machines. Each machine is served as a node serves it, through the
// admission of a start that names the machine, and driven by the scenario engine over the node's operator API. It is
// test code: the release binary does not link it.
package roostrun
