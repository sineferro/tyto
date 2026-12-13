// SPDX-License-Identifier: BSD-3-Clause

// Package capdir reads and writes the capture directory: what a capture run leaves, and what the importer, the
// sanitizer and the tests read back.
//
// # Files
//
// A directory holds, in the order a run writes them: the marker (the first file, one line naming the tool and the
// format; a sanitized directory has none), capture.json (Capture, the run's metadata, written when the run starts and
// whole again when it ends), requests.jsonl (a Request per line, seq rising, each body kept in bodies/ and named, sized
// and hashed by its line), links.jsonl (a Link per line), probes.jsonl (a Probe per line, the catalogue's order),
// volatile.json (what the second pass found) and, while the capture can still be resumed, journal (Journal, the state
// no line can rebuild). It never holds a credential.
//
// # Reading
//
// The reader refuses whatever the format does not allow: a member that is unknown, missing, repeated, in another case or
// null, a time not in UTC, a seq that does not rise, a body that differs from its line, a symlink or a file that is not
// a regular one. Its errors name no byte of what it read, which is the BMC's. OpenRoot reads through a root the caller
// opened, under Bounds, leaving links.jsonl to EachLink; OpenCapture takes its bounds from capture.json's own limits.
// Open reads a directory a test made itself, under DefaultTotal alone, with the links read into Links; lint keeps it
// out of code that is not a test.
//
// # Vocabularies
//
// The closed words of the format are typed constants owned here: Phase, Action, Rule, Outcome, ProbeID and Stop. Their words
// on disk never change, and nothing outside the package spells one as a literal. Stop.Exit is the code a stop alone
// gives, the one table from stop to exit; a run resolves its stops and its logout by capture's precedence. A capture adds
// the codes ExitPartial, ExitAuth and ExitLogout to the shared ones of package exit.
//
// # Evolution
//
// The format changes in one of two ways. A new member of capture.json is optional (omitempty or omitzero) and has a
// stated default, which is its zero value: a capture.json from before the member reads as one that wrote the default.
// Anything else, which is a required member, a removed or renamed one, or a changed meaning, raises Format.
//
// Within a Format a newer reader reads the files of an older one, and an older reader refuses the files of a newer
// one, which hold a member it does not know. Across Formats nothing reads: a reader takes the Format it was built for
// and no other.
//
// A few optional members hold only under a condition (the host state's start, end and changed together, and a resumed
// run's staleLogout), and are omitted only as the condition says. The optional members and their defaults, and the required
// members of each format, are listed in the package's tests, which fail when a member is added to either side without
// its entry.
package capdir
