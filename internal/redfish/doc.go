// SPDX-License-Identifier: BSD-3-Clause

// Package redfish reads the bodies of a Redfish service as bytes: the links a body holds, its members and the spans they
// sit at, JSON pointers, and what changed between two bodies. Members refuses a name given twice, as does Strict, which
// decodes a body into a Go value with names matched with case. Parse reads through the token reader of encoding/json
// instead, which allows a name given twice. The package decides nothing about what a crawl fetches or skips once a link is
// judged; that is the capture tool's.
package redfish
