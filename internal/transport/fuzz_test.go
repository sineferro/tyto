// SPDX-License-Identifier: BSD-3-Clause

package transport_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/transport"
	"github.com/sineferro/tyto/internal/wire"
)

func FuzzGuard(f *testing.F) {
	const set, create, check, stale = 0, 1, 2, 3
	op := func(kind, path, method byte) byte { return kind | path<<2 | method<<4 }
	login := []byte{op(check, 0, 1), op(set, 0, 0), op(check, 0, 1), op(check, 0, 1), op(create, 1, 0), op(check, 1, 2),
		op(check, 0, 1), op(check, 0, 1), op(check, 2, 2), op(check, 3, 1), op(check, 1, 3), op(check, 2, 0)}
	f.Add(login, "PATCH", coll, coll+"/1")
	f.Add(login, "get", coll, coll)
	f.Add(login, "DELETE", "/redfish/v1/Systems/1/Actions/Reset", "/redfish/v1/Systems/1/Actions/Reset/1")
	f.Add(login, "DELETE", "/redfish/v1/x/..", "/redfish/v1/x/../1")
	f.Add(login, "DELETE", `/redfish/v1/a\..`, coll+`/1\..`)
	f.Add([]byte{op(create, 0, 0), op(create, 0, 0), op(set, 1, 0), op(check, 1, 1), op(check, 1, 1), op(check, 1, 1),
		op(set, 2, 0), op(check, 1, 1), op(check, 2, 1)}, "DELETE", "", "/redfish/v1/Systems")
	// An earlier run's session, held from a journal: its DELETE is allowed, and no POST more.
	f.Add([]byte{op(set, 0, 0), op(stale, 1, 0), op(check, 1, 2), op(check, 0, 1), op(check, 0, 1), op(stale, 2, 0),
		op(check, 2, 2)}, "PUT", coll, coll+"/7")
	f.Fuzz(func(t *testing.T, ops []byte, method, p, q string) {
		methods := []string{"GET", "POST", "DELETE", method}
		paths := []string{p, q, p + "/", p + "?x"}
		var g transport.Guard
		var collection string
		created := map[string]bool{}
		sessions, posts := 0, 0
		for _, path := range paths {
			if transport.PlainPath(path) != oracleSaysPlain(path) {
				t.Fatalf("PlainPath(%q) = %v", path, !oracleSaysPlain(path))
			}
		}
		for _, b := range ops {
			m, path := methods[b>>4&3], paths[b>>2&3]
			switch b & 3 {
			case set:
				if err := g.SetCollection(path); err == nil {
					if collection != "" {
						t.Fatalf("a second collection %q accepted after %q", path, collection)
					}
					collection = path
					plain(t, path)
				}
			case create:
				if err := g.Created(path); err == nil {
					child(t, collection, path)
					created[path] = true
					sessions++
				}
			case stale:
				if err := g.Stale(path); err == nil {
					child(t, collection, path)
					created[path] = true
				}
			default:
				err := g.Check(m, path)
				if err != nil {
					refusedByPolicy(t, m+" "+path, err)
				}
				switch {
				case m == "GET", m == "DELETE" && created[path], m == "POST" && collection != "" && path == collection &&
					posts < 1+sessions:
					allowed(t, m+" "+path, err)
				case err == nil:
					t.Fatalf("%s %q allowed; the collection is %q, created %v, %d POSTs", m, path, collection, created, posts)
				}
				if m == "POST" && err == nil {
					posts++
				}
			}
		}
	})
}

// plain fails the test unless p is a plain path under /redfish/v1/.
func plain(t *testing.T, p string) {
	t.Helper()
	if !oracleSaysPlain(p) {
		t.Fatalf("%q accepted as the session collection", p)
	}
}

func oracleSaysPlain(p string) bool {
	rest, ok := strings.CutPrefix(p, "/redfish/v1/")
	segments := strings.Split(strings.TrimSuffix(rest, "/"), "/")
	return ok && !slices.ContainsFunc(segments, func(s string) bool {
		return s == "" || s == "." || s == ".." || s == "Actions" || strings.ContainsFunc(s, func(r rune) bool {
			return r <= ' ' || r >= 0x7f || strings.ContainsRune("?#%\\", r)
		})
	})
}

// child fails the test unless p is a direct child of the collection.
func child(t *testing.T, collection, p string) {
	t.Helper()
	name, ok := strings.CutPrefix(p, strings.TrimSuffix(collection, "/")+"/")
	if collection == "" || !ok || name == "" || name == "." || name == ".." || strings.ContainsFunc(name, func(r rune) bool {
		return r <= ' ' || r >= 0x7f || strings.ContainsRune("/?#%\\", r)
	}) {
		t.Fatalf("%q accepted as a session of %q", p, collection)
	}
}

func FuzzProbeHeaders(f *testing.F) {
	for _, seed := range []struct {
		method  uint8
		headers string
	}{
		{0, "X-Auth-Token: " + token + "\nIf-None-Match: \"e1\""}, {0, "X-Auth-Token: not-a-token"}, {0, ""},
		{0, "X-Auth-Token: " + token + "\nx-auth-token: x"}, {1, "Content-Length: 0"}, {2, "X-Auth-Token: " + token},
		{0, "if-none-match: *"}, {3, "If-None-Match: *"}, {0, "X-Auth-Token: " + token + "1"}, {0, "X-Auth-Token: "},
		{'U', "Content-Length:4"}, {0, "raw:If-None-Match: *"}, {2, "raw:X-Auth-Token: x"},
		{0, "raw:X-Auth-Token: " + token + "\nraw:X-Auth-Token: " + token}, {1, "raw:X-Other: 1"}, {1, "raw:"},
	} {
		f.Add(seed.method, seed.headers)
	}
	addr := answerEveryRequest(f)
	tap := &wireTap{}
	client := wireTo(addr, tap.dial)
	f.Fuzz(func(t *testing.T, method uint8, lines string) {
		m := []string{"GET", "POST", "DELETE", "PATCH"}[method%4]
		target := map[string]string{"POST": coll, "DELETE": coll + "/1"}[m]
		if target == "" {
			target = "/redfish/v1/"
		}
		headers := []wire.Header{{Name: "Host", Value: "bmc"}}
		tokens, conditional, foreign, raw := 0, false, false, false
		for line := range strings.Lines(lines) {
			line = strings.TrimSuffix(line, "\n")
			if rest, ok := strings.CutPrefix(line, "raw:"); ok && rest != "" {
				headers, raw = append(headers, wire.Header{Raw: rest}), true
				continue
			}
			name, value, _ := strings.Cut(line, ":")
			value = strings.TrimSpace(value)
			// The framing of a body is not the guard's, and a length with no body would leave the server waiting.
			if strings.EqualFold(name, "Content-Length") || strings.EqualFold(name, "Transfer-Encoding") {
				continue
			}
			headers = append(headers, wire.Header{Name: name, Value: value})
			switch {
			case strings.EqualFold(name, "X-Auth-Token"):
				tokens++
				foreign = foreign || value != token
			case strings.EqualFold(name, "If-None-Match"):
				conditional = true
			}
		}
		for _, probe := range []bool{true, false} {
			c := &transport.Client{Guard: loggedIn(t), Wire: client}
			r := &wire.Request{Method: m, Target: target, Proto: "HTTP/1.1", Headers: headers}
			send, admitted := c.Do, m != "PATCH" && !conditional && !foreign && !raw
			if probe {
				send, admitted = c.Probe, m == "GET" && tokens <= 1 && !raw
			}
			dials, written := tap.counts()
			resp, _, err := send(t.Context(), r, discard)
			var refused *exit.Error
			policy := errors.As(err, &refused) && refused.Kind == exit.Policy
			switch {
			case !admitted && !policy:
				t.Fatalf("%s %q (probe %v): %v, want a refusal by policy", m, lines, probe, err)
			case admitted && policy:
				t.Fatalf("%s %q (probe %v) refused by policy: %v", m, lines, probe, err)
			case admitted && err == nil && resp.Status != 200:
				t.Fatalf("%s %q (probe %v) answered %d", m, lines, probe, resp.Status)
			}
			if d, w := tap.counts(); policy && (d != dials || w != written) {
				t.Fatalf("%s %q (probe %v) refused, but %d dials and %d bytes went out", m, lines, probe, d-dials, w-written)
			}
		}
	})
}

// FuzzGuardedRequest fuzzes every field of a request the wire writes: method, target, protocol, each
// header's name, value and raw line apart, and the body with its framing. Whatever the guard admits
// must reach the wire byte for byte as the guard saw it, its head free of control bytes.
func FuzzGuardedRequest(f *testing.F) {
	// A header is name, value and raw line, split by \x1f; headers are split by \x1e, so each field can
	// hold CR, LF and every other byte.
	for _, seed := range []struct {
		method, target, proto, headers string
		body                           []byte
		framing                        uint8
	}{
		{"GET", "/redfish/v1/", "HTTP/1.1", "X-Auth-Token\x1f" + token + "\x1eIf-None-Match\x1f\"e1\"", nil, 0},
		{"GET", "/redfish/v1/", "HTTP/1.1", "x-auth-token\x1f" + token + "\x1eX-AUTH-TOKEN\x1f" + token, nil, 0},
		{"GET", "/redfish/v1/", "HTTP/1.1", "X-Auth-Token\x1f" + token + " ", nil, 0},
		{"GET", "/redfish/v1/", "HTTP/1.1", "x-auth-token\x1fnot-the-token", nil, 0},
		{"GET", "/redfish/v1/", "HTTP/1.1", "X-Auth-Token\x1f\x1fX-Auth-Token: " + token, nil, 0},
		{"GET", "/redfish/v1/", "HTTP/1.1", "X-Other\x1f1\x1fIf-None-Match: *", nil, 0},
		{"GET", "/redfish/v1/", "HTTP/1.1", "\x1f\x1fX-Other: 1", nil, 0},
		{"GET", "/redfish/v1/", "HTTP/1.1", "X-Auth-Token \x1fforeign\x1eif-none-match\x1f*", nil, 0},
		{"GET", "/redfish/v1/", "HTTP/1.0", "X-Auth-Token\x1f" + token, nil, 0},
		{"GET", "/redfish/v1/ x", "HTTP/1.1", "", nil, 0},
		{"get", "/redfish/v1/", "HTTP/1.1", "", nil, 0},
		{"POST", coll, "HTTP/1.1", "X-Auth-Token\x1f" + token + "\x1eContent-Type\x1fapplication/json", []byte(`{}`), 1},
		{"POST", coll, "HTTP/1.1", "If-None-Match\x1f*", []byte(`{}`), 1},
		{"POST", "/redfish/v1/Systems", "HTTP/1.1", "X-Auth-Token\x1f" + token, []byte(`{}`), 1},
		{"DELETE", coll + "/1", "HTTP/1.1", "X-Auth-Token\x1f" + token, nil, 0},
		{"DELETE", coll + "/2", "HTTP/1.1", "X-Auth-Token\x1f" + token, nil, 0},
		{"PATCH", "/redfish/v1/", "HTTP/1.1", "Content-Length\x1f2", []byte(`{}`), 2},
		{"GET", "/redfish/v1/", "HTTP/1.1", "X-Auth-Token\x1f" + token, []byte("abc"), 3},
		// A token whose value goes on to a line of its own, an If-None-Match.
		{"GET", "/redfish/v1/", "HTTP/1.1", "X-Auth-Token\x1f" + token + "\r\nIf-None-Match: *", nil, 0},
		{"GET", "/redfish/v1/", "HTTP/1.1", "X-Other\x1fa\nIf-None-Match: *", nil, 0},
		{"GET", "/redfish/v1/", "HTTP/1.1", "X-Other\x1fa\x00b", nil, 0},
		{"GET", "/redfish/v1/", "HTTP/1.1", strings.Repeat("X-Other\x1f1\x1e", 257), nil, 0},
		{"GET", "/redfish/v1/", "HTTP/1.1", "X-Other\x1f" + strings.Repeat("v", 70000), nil, 0},
	} {
		f.Add(seed.method, seed.target, seed.proto, seed.headers, seed.body, seed.framing)
	}
	tap := &wireTap{pipes: true}
	client := wireTo("bmc:443", tap.dial)
	f.Fuzz(func(t *testing.T, method, target, proto, lines string, body []byte, framing uint8) {
		var headers []wire.Header
		for line := range strings.SplitSeq(lines, "\x1e") {
			if line == "" {
				continue
			}
			fields := append(strings.SplitN(line, "\x1f", 3), "", "")
			h := wire.Header{Name: fields[0], Value: fields[1], Raw: fields[2]}
			// The framing is set below, to agree with the body.
			if h.Raw == "" && (strings.EqualFold(h.Name, "Content-Length") || strings.EqualFold(h.Name, "Transfer-Encoding")) {
				continue
			}
			headers = append(headers, h)
		}
		r := &wire.Request{Method: method, Target: target, Proto: proto, Headers: headers}
		var payload []byte
		switch framing % 4 {
		case 1:
			r.Headers = append(r.Headers, wire.Header{Name: "Content-Length", Value: strconv.Itoa(len(body))})
			payload = body
		case 2:
			r.Headers = append(r.Headers, wire.Header{Name: "content-length", Value: strconv.Itoa(len(body))})
			payload = body
		case 3:
			r.Headers = append(r.Headers, wire.Header{Name: "Transfer-Encoding", Value: "chunked"})
			payload = fmt.Appendf(nil, "%x\r\n%s\r\n0\r\n\r\n", len(body), body)
		}
		tokens, conditional, foreign, raw := 0, false, false, false
		for _, h := range r.Headers {
			raw = raw || h.Raw != ""
			switch {
			case strings.EqualFold(h.Name, "X-Auth-Token"):
				tokens++
				foreign = foreign || h.Value != token
			case strings.EqualFold(h.Name, "If-None-Match"):
				conditional = true
			}
		}
		permitted := method == "GET" || method == "DELETE" && target == coll+"/1" || method == "POST" && target == coll
		for _, probe := range []bool{true, false} {
			c := &transport.Client{Guard: loggedIn(t), Wire: client}
			send, admitted := c.Do, permitted && !conditional && !foreign && !raw
			if probe {
				send, admitted = c.Probe, method == "GET" && tokens <= 1 && !raw
			}
			if payload != nil {
				r.Body = bytes.NewReader(payload)
			}
			dials, written := tap.counts()
			tap.take()
			resp, _, err := send(t.Context(), r, discard)
			var refused *exit.Error
			policy := errors.As(err, &refused) && refused.Kind == exit.Policy
			what := fmt.Sprintf("%q %q %q %q, framing %d (probe %v)", method, target, proto, lines, framing%4, probe)
			switch {
			case !admitted && !policy:
				t.Fatalf("%s: %v, want a refusal by policy", what, err)
			case admitted && policy:
				t.Fatalf("%s refused by policy: %v", what, err)
			case admitted && err == nil && resp.Status != 200:
				t.Fatalf("%s answered %d", what, resp.Status)
			}
			if d, w := tap.counts(); policy && (d != dials || w != written) {
				t.Fatalf("%s refused, but %d dials and %d bytes went out", what, d-dials, w-written)
			}
			if sent := tap.take(); len(sent) > 0 {
				asSeen(t, what, sent, r, payload, probe, token)
			}
		}
	})
}

// asSeen fails the test unless the bytes sent are r as the guard saw it, head and body, with no control
// byte in the head but tab and the CRLF ending each line, and r carries what the guard lets through
// alone: for a probe a GET with at most one token, otherwise no If-None-Match and no token but the named
// one.
func asSeen(t *testing.T, what string, sent []byte, r *wire.Request, payload []byte, probe bool, token string) {
	t.Helper()
	want := []byte(r.Method + " " + r.Target + " " + r.Proto + "\r\n")
	for _, h := range r.Headers {
		want = append(want, h.Name+": "+h.Value+"\r\n"...)
	}
	want = append(want, "\r\n"...)
	head := len(want)
	want = append(want, payload...)
	if !bytes.Equal(sent, want) {
		t.Fatalf("%s: sent %q, want %q", what, sent, want)
	}
	for i, line := range bytes.Split(sent[:head-4], []byte("\r\n")) {
		if j := bytes.IndexFunc(line, func(c rune) bool { return c != '\t' && (c < ' ' || c == 0x7f) }); j >= 0 {
			t.Fatalf("%s: line %d of the head sent holds the control byte %q", what, i+1, line[j])
		}
	}
	tokens := 0
	for _, h := range r.Headers {
		switch {
		case strings.EqualFold(h.Name, "X-Auth-Token"):
			tokens++
			if !probe && h.Value != token {
				t.Fatalf("%s: a token other than the named one sent", what)
			}
		case strings.EqualFold(h.Name, "If-None-Match") && !probe:
			t.Fatalf("%s: an If-None-Match sent", what)
		}
	}
	if probe && (r.Method != "GET" || tokens > 1) {
		t.Fatalf("%s: a probe sent as %s with %d tokens", what, r.Method, tokens)
	}
}
