// SPDX-License-Identifier: BSD-3-Clause

// Package rfbody is what the simulator's side does with the bodies of a Redfish service: it finds the value a pointer or
// a metric report's entry names, visits a body's scalars, splices an $expand, reads a request's query and the properties a
// write sets, and says which session collection a root names and which fault a captured body holds. Fields reads through the
// token reader of encoding/json, which allows a name given twice, and reports how many times a member was given, so that
// its caller can refuse it; Locate, VisitScalars and Sets refuse such a body, and VisitStrict takes its caller's word that
// there is none. Reading a body for its links or its members, and the shape of a pointer, are package redfish's.
package rfbody
