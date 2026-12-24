// SPDX-License-Identifier: BSD-3-Clause

// Package operator is the operator API under /admin/v1: the node's run-validity status and request log, its clock, its
// protocol faults and pins, and the acts, calls, snapshot and restore of a modelled node. Handler serves it, and
// describes it at /admin/v1/openapi.json, from the one list of operations it registers.
//
// A row that tells of a controller is the type, with its JSON names, of the package that keeps what it tells: the logs' and the
// unmodelled writes' of package controller, a pin's, a desync's, an update's. What tells of the node or its machine, the
// form a fault and the life of a surface are shown in, and every body a request carries are this package's. The names of the
// schemas are of neither, but of the table in schema.go.
//
// A request is judged in this order, and each step reads nothing the one before it refused:
//   - a request that does not bear the token is answered 401, whatever it asks for;
//   - a path that is not exactly one of the API's, or a method it does not take, is answered 404 or 405 (with Allow);
//   - a body declared longer than the route reads is answered 413;
//   - a body is read as strict JSON, within its cap and the backend's read guard: a name given twice, an unknown or
//     case-mismatched name, invalid UTF-8 and null anywhere a value is taken are all refused, as is a body that does
//     not fit the shape the document gives.
//
// Every refusal says nothing of the request. A 401, 404, 405, 413 and 500 are bare statuses, with no Content-Type and no
// body. A refusal of the request is 400, and a Backend part that wraps ErrConflict is 409: each has the body
// {"reason": "<word>"}, a fixed word that a part names with Conflict or Invalid, and otherwise "bad-body", "bad-request"
// or "conflict". A part that wraps ErrUnavailable is 500.
package operator
