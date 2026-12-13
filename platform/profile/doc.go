// SPDX-License-Identifier: BSD-3-Clause

// Package profile holds the protocol profiles as data, keyed by family and BMC image, and selects one by exact
// match.
//
// A family is a file of defaults and per-level profiles over a baseline. Select takes the profile whose key equals
// the BMC image's key part for part as text, and a key that matches none gets the family's defaults; nothing is
// matched by pattern or by range. A family file is decoded strictly: an unknown field, a repeated key or a value with
// no source is refused, so a misspelt field is an error rather than a default.
//
// Every value is a Value, which pairs it with the source it came from: Capture where a capture holds it, and Manual,
// Emulated or Provisional where it does not. A node lists every value in use whose source is not a capture;
// Profile.Sourced gives those rows, one for each Value, and fails at start if a Value has none.
//
// A profile only grows by adding a field. A new field must default to the behaviour of the profiles written
// before it, so an old family file keeps its meaning; a field that changes what an existing one means is a new field,
// not an edit.
package profile
