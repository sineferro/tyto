// SPDX-License-Identifier: BSD-3-Clause

// Package yamlread is the one bounded reader every YAML input goes through. It returns kinds of refusal, each a
// fixed error that quotes nothing it read, and each caller says them in its own words. It lists the directories a
// loader reads within a bound too.
package yamlread
