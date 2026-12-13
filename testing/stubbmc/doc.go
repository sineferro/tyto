// SPDX-License-Identifier: BSD-3-Clause

// Package stubbmc is a scripted BMC for tests: an HTTPS server on a loopback port, or on a Pipes network, that answers
// from a DMTF mockup directory and from rules, and records what it was asked.
//
// A test scripts it with a Script built in Go: the tree to serve, the Basic
// credentials it takes, the rules that answer or fault matching requests, faults on whole connections, windows in which
// it refuses connections, a delay on tree answers, the built-in session service and the certificates it presents. Of
// the requests that the credentials let in, the first rule that matches one answers it. A request no rule matches is
// answered from the tree, and a request the tree cannot answer is a 404. With credentials scripted, a request without
// them is a 401, except the session create, reads of the version, the service root, $metadata and odata, and requests
// a rule marked NoAuth takes. With sessions scripted, the session service answers the session collection.
//
// The test asserts on what the stub saw. Log and Events return snapshots of every request, refused ones included, and
// every connection event; WaitLog and WaitEvents wait for the stub's own goroutines to record them. Exactly, NoneMatched,
// AtMostOne, MinGap, MaxConcurrent and ClosedWithin check a snapshot and return nil, or an error that names the
// offending request or connection.
//
// A Server takes its time from the clock it is given. On clock.Real every delay and window runs in wall time. On a
// clock.Driven they move only as the test advances it, and each wait arms one timer, so a test drives a back-off or an
// idle timeout by waiting with BlockUntil for the timer and then advancing, never by sleeping. Only HTTPS is spoken: the
// certificate is the script's, or one made for the run that clients are not expected to verify.
//
// The stub is a test double, not a BMC. It frames requests but does not check what a client sends beyond matching rules,
// and a rule's answer goes out byte for byte as scripted, so a test may send a client any head, well formed or not. It
// bounds the requests it logs, the bytes of their heads, the connection events, the open connections and the session
// create body it keeps. The bounds are far above any test's use. Past a bound on requests, head bytes, events or
// connections, a request is answered 503 and not logged, or a connection is closed unserved, and Close reports the
// overflow. A session create body past its bound is read as empty, and refused as unauthorised.
//
// A Server is safe for concurrent use. It serves each connection on its own goroutines and runs a rule's Func on the
// connection's, so Func may be called concurrently. A Server starts once and closes once: Close ends every connection and
// timed wait, and a test must call it.
package stubbmc
