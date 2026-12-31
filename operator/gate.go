// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

// bearer refuses every request that bears no token of that moment with one bare 401, before anything else is decided or
// read, and marks one that bears the admin's. The program's own bear none: the tokens may change between the making of one
// and its judging.
func bearer(tokens func() Tokens, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !mayDoEverything(r.Context()) {
			admin, reader := borne(r, tokens())
			switch {
			case admin:
				r = r.WithContext(withEverything(r.Context()))
			case !reader:
				w.Header().Set("WWW-Authenticate", "Bearer")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// borne says which of the tokens r bears. It compares digests, and with every token whichever fits, so that the time it takes
// tells neither how near a guess came nor which token it came near to.
func borne(r *http.Request, tokens Tokens) (admin, reader bool) {
	scheme, got, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || got == "" {
		return false, false
	}
	sum := sha256.Sum256([]byte(got))
	same := func(token string) int {
		want := sha256.Sum256([]byte(token))
		return subtle.ConstantTimeCompare(sum[:], want[:])
	}
	readers := 0
	for _, token := range tokens.Readers {
		readers |= same(token)
	}
	return same(tokens.Admin) == 1, readers == 1
}

// statusOnly makes every answer of 400 or more a bare status, whoever wrote it: no Content-Type, no Content-Length and no
// body, so no refusal says anything of the request. The one exception is the reason that some give (see givesReason), which is
// let through only as JSON of exactly that form.
func statusOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := &bareWriter{ResponseWriter: w}
		next.ServeHTTP(b, r)
		b.answer(nil)
	})
}

type bareWriter struct {
	http.ResponseWriter
	refused int  // the status of a refusal, 0 for none
	held    bool // a refusal that may give a reason, not yet written: whether it does is its body's to say
}

func (w *bareWriter) WriteHeader(code int) {
	switch {
	case w.refused != 0:
	case code < 400:
		w.ResponseWriter.WriteHeader(code)
	default:
		w.refused, w.held = code, true
		w.Header().Del("Content-Length")
		if !givesReason(code) || w.Header().Get("Content-Type") != "application/json" {
			w.answer(nil)
		}
	}
}

func (w *bareWriter) Write(b []byte) (int, error) {
	if w.refused == 0 {
		return w.ResponseWriter.Write(b)
	}
	w.answer(b)
	return len(b), nil
}

// answer writes the refusal held, with b where that is a reason, and nothing where none is held.
func (w *bareWriter) answer(b []byte) {
	if !w.held {
		return
	}
	w.held = false
	reason := Reason(w.refused, b) != ""
	if !reason {
		w.Header().Del("Content-Type")
	}
	w.ResponseWriter.WriteHeader(w.refused)
	if reason {
		_, _ = w.ResponseWriter.Write(b)
	}
}

func (w *bareWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// gate answers what the registration list says no operation serves, before the mux and before a body byte is read: 404 for
// a path it does not hold, an escaped one included, 405 with Allow for another method (HEAD too), 403 for a call that a
// token which may only read is not enough for, and 413 for a declared length over the route's cap. A body route takes any
// Content-Type, as it always did, and its body is read as JSON whatever the header says. It hands on the node's handler of
// the route, in the request's context.
func gate(table routes, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at := table.at(r.URL.Path)
		rt, takes := at[r.Method]
		switch {
		case len(at) == 0 || r.URL.RawPath != "":
			w.WriteHeader(http.StatusNotFound)
			return
		case !takes:
			w.Header().Set("Allow", strings.Join(slices.Sorted(maps.Keys(at)), ", "))
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		case !rt.forReaders && !mayDoEverything(r.Context()):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = marshal(w, refusal{status: http.StatusForbidden, word: readOnly})
			return
		case rt.max > 0 && r.ContentLength > rt.max:
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if rt.max > 0 {
			r.Header.Del("Content-Type")
		}
		if rt.turn != nil {
			rt.turn.Lock()
			defer rt.turn.Unlock()
			if r.Body != nil {
				r.Body = &steady{ReadCloser: r.Body, conn: http.NewResponseController(w), end: time.Now().Add(rt.guard)}
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), handleKey{}, rt.handle)))
	})
}

// maxStall is how long a body that others wait for may stand still.
const maxStall = 10 * time.Second

// steady is a body that is cut off once its client has sent nothing for maxStall, and at end in any case.
type steady struct {
	io.ReadCloser
	conn *http.ResponseController
	end  time.Time
}

func (s *steady) Read(p []byte) (int, error) {
	until := time.Now().Add(maxStall)
	if until.After(s.end) {
		until = s.end
	}
	_ = s.conn.SetReadDeadline(until) // a schedule entry's call has no connection
	return s.ReadCloser.Read(p)
}
