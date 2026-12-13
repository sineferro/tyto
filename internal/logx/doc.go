// SPDX-License-Identifier: BSD-3-Clause

// Package logx builds the loggers tyto's tools write to, so that no secret reaches a log by way of a value. A logger is
// a log/slog logger that writes JSON lines, one per record, and every line carries ts (UTC, from an injected clock),
// level (lower case), msg, and the mode, node and component the logger was made for.
//
// A logger redacts by key. An attribute whose key is redacted, a key within a map or struct it holds, a group named for
// a redacted key, and a header whose name is redacted, at any depth and without regard to case, is written as
// "[redacted]". Redaction is by name alone: a secret under a key that is not listed, in a message, or in an error's text
// is written as it is, so a caller keeps secrets out of messages and errors itself. A slog.LogValuer is resolved and
// its value walked like any other. A value that renders itself, a json.Marshaler or an encoding.TextMarshaler, is
// trusted to keep its own secrets. A value nested deeper than a fixed bound is written as "[too deep]", so a cyclic one
// ends. Bytes are written in base64.
//
// A logger does not choose where lines go, and its threshold is fixed at Info. It is as safe for concurrent use as the
// writer it is given, which slog serializes writes to, and a write error is dropped.
package logx
