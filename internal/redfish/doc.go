// SPDX-License-Identifier: BSD-3-Clause

// Package redfish reads the bodies of a Redfish service as bytes: JSON pointers and the spans they name, the links a
// body holds, the $expand and query forms, the session collection a root names, and the properties a write sets.
// Members, Locate and the readers of spans refuse a name given twice, as does Strict, which decodes a body into a
// Go value with names matched with case. Parse and Fields read through the token reader of encoding/json instead,
// which allows a name given twice: Fields reports how many times a member was given, so that its caller can
// refuse it. The package decides nothing about what a crawl fetches or skips once a link is judged; that is the
// capture tool's.
package redfish
