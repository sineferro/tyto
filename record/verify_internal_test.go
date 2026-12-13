// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"net"
	"regexp"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
)

var (
	oracleAbsolute = regexp.MustCompile(`(?is)^https?://([^/]*)(/.*)?$`)
	oracleCreate   = regexp.MustCompile(`(?s)^/redfish/v1/SessionService/Sessions/?(\?.*)?$`)
	oracleLogout   = regexp.MustCompile(`(?s)^/redfish/v1/SessionService/Sessions/([A-Za-z0-9._~-]+)(\?.*)?$`)
)

// oracleWrite is the write rule as the requirement states it, written apart from the judge: a 2xx answer to anything
// but a GET, a HEAD, a session's create or its logout, an absolute target taken only with a loopback address and a
// port as its authority.
func oracleWrite(method, target string, code int) bool {
	if code < 200 || code > 299 || method == "GET" || method == "HEAD" {
		return false
	}
	if m := oracleAbsolute.FindStringSubmatch(target); m != nil {
		auth, host := m[1], ""
		if rest, ok := strings.CutPrefix(auth, "["); ok {
			j := strings.IndexByte(rest, ']')
			if j < 0 || !strings.HasPrefix(rest[j+1:], ":") || strings.ContainsAny(rest[j+2:], "[]:") {
				return true
			}
			host = rest[:j]
		} else {
			i := strings.IndexByte(auth, ':')
			if i < 0 || strings.ContainsAny(auth, "[]") || strings.Count(auth, ":") > 1 {
				return true
			}
			host = auth[:i]
		}
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return true
		}
		target = cmpOr(m[2], "/")
	}
	switch method {
	case "POST":
		return !oracleCreate.MatchString(target)
	case "DELETE":
		m := oracleLogout.FindStringSubmatch(target)
		return m == nil || m[1] == "." || m[1] == ".."
	}
	return true
}

func cmpOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// The judge agrees with the requirement's rule written apart, over methods, targets and statuses alike.
func FuzzWriteRule(f *testing.F) {
	for _, s := range []struct {
		method, target string
		code           int
	}{
		{"GET", "/redfish/v1/Systems", 200}, {"POST", sessionPath, 201}, {"POST", sessionPath + "/?x=1", 201},
		{"DELETE", sessionPath + "/abc", 204}, {"DELETE", sessionPath + "/.", 204}, {"DELETE", sessionPath + "/..", 204},
		{"DELETE", sessionPath + "/a%2fb", 204},
		{"POST", "https://127.0.0.1:8443" + sessionPath, 201}, {"DELETE", "https://bmc.other.example" + sessionPath + "/a", 204},
		{"PATCH", "/redfish/v1/Systems/1", 299}, {"PATCH", "/redfish/v1/Systems/1", 300}, {"get", "/", 200},
		{"DELETE", "https://localhost:8443" + sessionPath + "/a", 204}, {"POST", "https://[::1]:8443" + sessionPath, 201},
		{"OPTIONS", "*", 200}, {"PATCH", "/", 100}, {"PUT", "/", 999},
	} {
		f.Add(s.method, s.target, s.code)
	}
	f.Fuzz(func(t *testing.T, method, target string, code int) {
		l := trace.Line{Method: trace.Text(method), RawPath: trace.Text(target), Status: trace.Status{Code: code}}
		if got, want := isWrite(l), oracleWrite(method, target, code); got != want {
			t.Fatalf("%s %q answered %d: judged a write %v, the rule says %v", method, target, code, got, want)
		}
		l.Status = trace.Status{Failure: trace.Reset}
		if isWrite(l) {
			t.Fatalf("%s %q failed judged a write", method, target)
		}
	})
}
