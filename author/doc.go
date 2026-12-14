// SPDX-License-Identifier: BSD-3-Clause

// Package author writes the roost files a characteriser would otherwise type, and says what a capture shows that a roost
// does not yet say. Scaffold turns one verified, sanitized capture of a roost into a platform tree, and optionally a
// machine, as new files only; Gaps lists, in a fixed vocabulary and by JSON pointer, what the capture shows that its
// family and platform tree leave unsaid, and never a value the capture holds.
//
// Everything the capture cannot say is left for the characteriser to state: the files hold no value that came from a
// guess, and the run-validity listing of a node served on them names each stand-in.
package author
