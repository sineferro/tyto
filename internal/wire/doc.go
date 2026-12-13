// SPDX-License-Identifier: BSD-3-Clause

// Package wire reads and writes HTTP/1.1 keeping header order, case, duplicates and raw body bytes.
//
// It exists because net/http canonicalises header names, loses their order and adds headers of its own, and so hides
// the bytes a capture must record and a node must answer with. A message wire reads keeps each header line as it came,
// and a message it writes holds exactly the lines it was given, adding nothing: a caller that wants a Date or a
// Content-Length writes it.
//
// Every read is bounded: a line, a head and the count of headers have fixed caps (docs/bounds.md lists them), the
// interim answers before a final one are counted, and no length a peer sends sizes memory; a body is read through a
// reader that ends at its framing, under a cap the caller sets. A request framed by Transfer-Encoding is refused rather
// than half understood, since misframing one desynchronises the connection. The answer to a HEAD, and a 204 or 304, has
// no body, whatever its headers declare. Every refusal of a message's bytes wraps ErrMalformed, names the rule they
// broke and quotes none of them, since they may hold a credential.
package wire
