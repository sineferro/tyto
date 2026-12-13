// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// bearer refuses every request that does not bear token with one bare 401, before anything else is decided or read.
func bearer(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !bears(r, token) {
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

// statusOnly makes every answer of 400 or more a bare status: no Content-Type, no Content-Length and no body,
// whoever wrote it, so no refusal says anything of the request.
func statusOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&bareWriter{ResponseWriter: w}, r)
	})
}

type bareWriter struct {
	http.ResponseWriter
	refused bool
}

func (w *bareWriter) WriteHeader(code int) {
	if code >= 400 {
		w.refused = true
		w.Header().Del("Content-Type")
		w.Header().Del("Content-Length")
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *bareWriter) Write(b []byte) (int, error) {
	if w.refused {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

func (w *bareWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// gate answers what the registration list says no operation serves, before the mux and before a body byte is read:
// 404 for a path it does not hold, an escaped one included, 405 with Allow for another method (HEAD too), and 413 for
// a declared length over the route's cap. A body route takes any Content-Type, as it always did, and its body is
// read as JSON whatever the header says.
func gate(table map[string]route, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt, ok := table[r.URL.Path]
		switch {
		case !ok || r.URL.RawPath != "":
			w.WriteHeader(http.StatusNotFound)
			return
		case r.Method != rt.method:
			w.Header().Set("Allow", rt.method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		case rt.max > 0 && r.ContentLength > rt.max:
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if rt.max > 0 {
			r.Header.Del("Content-Type")
		}
		next.ServeHTTP(w, r)
	})
}
