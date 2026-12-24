// SPDX-License-Identifier: BSD-3-Clause

// Package config resolves a command's settings from its flags, the --config file, the few environment variables it
// reads, and its defaults, and records where each value came from. It is no general library for three reasons:
//   - Provenance is part of the contract. A capture resume refuses a value only when it came from the command line,
//     and only the command line can skip sanitizing. That needs each value's source, per key.
//   - Secrets come from the environment alone. A secret given in a file or as a flag is refused, never ignored.
//   - The file is read as untrusted input: one bounded, strict YAML document, a regular file never waited on, with
//     unknown and repeated keys refused in fixed words.
//
// The general libraries bind every key to the environment by a prefix, which is the stale-variable hole this package
// closes. They read YAML unbounded, aliases included, fold the case of keys, and do not say per key where a value came
// from.
package config
