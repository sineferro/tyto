// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"maps"
	"net/http"
	"slices"
	"strings"
)

// ownKey marks, in its context, a request that the program makes of itself. No request off a connection can hold it.
type ownKey struct{}

// bearer refuses every request that does not bear the token of that moment with one bare 401, before anything else is
// decided or read. The program's own bear none: the token may change between the making of one and its judging.
func bearer(token func() string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(ownKey{}) == nil && !bears(r, token()) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// bears compares digests, so the comparison takes the same time whatever the lengths.
func bears(r *http.Request, token string) bool {
	scheme, got, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return false
	}
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// statusOnly makes every answer of 400 or more a bare status, whoever wrote it: no Content-Type, no Content-Length and no
// body, so no refusal says anything of the request. The one exception is the reason a 400 or a 409 gives, which is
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
		if code != http.StatusBadRequest && code != http.StatusConflict ||
			w.Header().Get("Content-Type") != "application/json" {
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

// gate answers what the registration list says no operation serves, before the mux and before a body byte is read:
// 404 for a path it does not hold, an escaped one included, 405 with Allow for another method (HEAD too), and 413 for
// a declared length over the route's cap. A body route takes any Content-Type, as it always did, and its body is
// read as JSON whatever the header says. It hands on the node's handler of the route, in the request's context.
func gate(table routes, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at, ok := table[r.URL.Path]
		rt, takes := at[r.Method]
		switch {
		case !ok || r.URL.RawPath != "":
			w.WriteHeader(http.StatusNotFound)
			return
		case !takes:
			w.Header().Set("Allow", strings.Join(slices.Sorted(maps.Keys(at)), ", "))
			w.WriteHeader(http.StatusMethodNotAllowed)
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
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), handleKey{}, rt.handle)))
	})
}
