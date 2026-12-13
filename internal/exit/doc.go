// SPDX-License-Identifier: BSD-3-Clause

// Package exit maps errors to the process exit codes of tyto's commands.
//
// A Kind is an exit code. Codes 0 to 5 are shared by every command:
//
//   - OK: the run succeeded.
//   - Findings: the run finished and reported problems in what it examined, such as residual findings left in a
//     sanitized capture or a recording that fails verification. Returned by sanitize and record.
//   - Usage: a flag, argument, setting or input file the operator gave is unknown or malformed. Returned by every command.
//   - Unreachable: no connection to the upstream succeeded. Returned by capture and record.
//   - Policy: the tool refused to proceed on a safety rule, such as a request its allowlist does not hold, input that is
//     not sanitized, or a model the node cannot serve. Returned by capture, record, serve and roost.
//   - Internal: a failure of the tool itself, and the code of anything that is not an Error, so a crash never exits as an
//     ordinary condition.
//
// Codes 6 to 9 are kept for the exit codes of programs a command runs (Child), which no Kind may take. A tool adds its
// own codes from 10 to 255 with Tool, and defines them beside the code that stops with them: capture's are in the capture
// directory format's vocabulary, record's in its run. A command's help names them.
//
// An Error carries the Kind and the words that say why. Code reads the exit code of the outermost
// Error in an error's chain, and anything that is no Error, or has the kind OK or one out of range, is Internal. Resolve
// picks one code of several a run met, by the precedence the tool gives, Internal first always.
package exit
