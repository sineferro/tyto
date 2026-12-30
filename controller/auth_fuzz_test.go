// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/machine/null"
)

func FuzzParseBasic(f *testing.F) {
	for _, c := range basicCases {
		f.Add(c.value)
	}
	f.Fuzz(func(t *testing.T, value string) {
		user, password, ok := parseBasic(value)
		wantUser, wantPassword, wantOK := referenceBasic(value)
		if ok != wantOK || user != wantUser || password != wantPassword {
			t.Fatalf("parseBasic(%q) = %q, %q, %v; the rule gives %q, %q, %v", value, user, password, ok, wantUser,
				wantPassword, wantOK)
		}
	})
}

func FuzzParseLogin(f *testing.F) {
	for _, c := range loginCases {
		f.Add([]byte(c.body))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		user, password, ok := parseLogin(body)
		wantUser, wantPassword, wantOK := referenceLogin(body)
		if ok != wantOK || user != wantUser || password != wantPassword {
			t.Fatalf("parseLogin(%q) = %q, %q, %v; the rule gives %q, %q, %v", body, user, password, ok, wantUser,
				wantPassword, wantOK)
		}
	})
}

// fuzzRules' forms are fixed, so an answer that quotes client bytes cannot equal them.
var fuzzRules = profile.Sessions{
	Cap: manual(2), Timeout: manual(time.Hour),
	Unauthorized: status(401, `{"error":"unauthorized"}`),
	LoginRefused: status(401, `{"error":"login"}`),
	Full:         status(503),
	NotFound:     status(404, `{"error":"gone"}`),
	Malformed:    status(400, `{"error":"malformed"}`),
	Forbidden:    status(403),
	Logout:       status(200, `{"logout":"fuzz"}`),
	Session:      manual(profile.Named{Type: "#Session.v1_9_0.Session", Name: "Fuzz Session"}),
	Token:        manual(profile.Token{Alphabet: "0123456789abcdef", Length: 32}),
	Collection:   manual(`{"Name":"Fuzz Sessions"}`),
}

type oneResource struct{}

func (oneResource) Captured(path string) (Resource, bool) {
	if path == "/redfish/v1/Systems" || path == "/redfish/v1" {
		return Resource{Status: 200, Body: []byte(`{"Members":[]}`)}, true
	}
	return Resource{}, false
}

func (oneResource) Query(string, string) (Resource, bool) { return Resource{}, false }
func (oneResource) Example(profile.Form) (Resource, bool) { return Resource{}, false }
func (oneResource) Head() []wire.Header                   { return nil }

// openPaths are answered without credentials; nothing else is.
var openPaths = map[string]bool{"/redfish": true, "/redfish/v1": true, "/redfish/v1/": true,
	"/redfish/v1/$metadata": true, "/redfish/v1/odata": true}

// isAnswer reports whether a is exactly the form want.
func isAnswer(a, want Answer) bool {
	return a.Status == want.Status && len(a.Header) == len(want.Header) && string(a.Body) == string(want.Body)
}

// FuzzAuth sends hostile credentials, paths and session bodies, and holds every answer to what it may earn.
func FuzzAuth(f *testing.F) {
	const user, password = "fuzz-admin", "fuzz-pass-1"
	good := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
	login := []byte(`{"UserName":"fuzz-admin","Password":"fuzz-pass-1"}`)
	for _, c := range basicCases {
		f.Add(c.value, "", "GET", "/redfish/v1/Systems", []byte(nil))
	}
	for _, c := range loginCases {
		f.Add("", "", "GET", "/redfish/v1/Systems", []byte(c.body))
	}
	for p := range openPaths {
		f.Add("", "", "GET", p, []byte(nil))
		f.Add("", "", "POST", p, []byte(nil))
	}
	for _, m := range []string{"GET", "HEAD", "OPTIONS", "POST", "PUT", "PATCH", "DELETE", "get", ""} {
		f.Add("", "", m, "/redfish/v1/Systems", []byte(nil))
		f.Add(good, "", m, "/redfish/v1/Systems", login)
		f.Add(good, "a-token", m, "/redfish/v1/Systems", []byte(nil))
		f.Add("", "", m, "/redfish/v1/SessionService/Sessions", login)
	}
	f.Add("", "not-a-token", "GET", "/redfish/v1/Systems", []byte(nil))
	f.Add("", "", "GET", "/redfish/v1/NoSuchThing", []byte(nil))
	f.Add("", "", "DELETE", "/redfish/v1/SessionService/Sessions/nobody", []byte(nil))
	f.Fuzz(func(t *testing.T, authorization, xAuthToken, method, path string, body []byte) {
		clk := clock.NewDriven(time.Unix(0, 0))
		s, err := New(oneResource{}, testErrs, null.New(clk), clk, WithSessions(Sessions{
			Seed: []byte("fuzz"), Accounts: []Account{{UserName: user, Password: password, RoleID: "Administrator"}},
			Profile: fuzzRules}))
		if err != nil {
			t.Fatal(err)
		}
		var h []wire.Header
		if authorization != "" {
			h = append(h, wire.Header{Name: "Authorization", Value: authorization})
		}
		if xAuthToken != "" {
			h = append(h, wire.Header{Name: "X-Auth-Token", Value: xAuthToken})
		}
		create := s.Do(context.Background(), &Request{Method: "POST", Path: "/redfish/v1/SessionService/Sessions",
			Header: h, Body: body})
		u, p, ok := referenceLogin(body)
		switch {
		case create.Status == 201:
			if !ok || u != user || p != password {
				t.Fatalf("a create succeeded on a body that is not the account's login")
			}
			if bytes.Contains(create.Body, []byte(password)) {
				t.Fatalf("the create's body holds the password")
			}
			for _, x := range create.Header {
				if x.Name == "X-Auth-Token" && bytes.Contains(create.Body, []byte(x.Value)) {
					t.Fatalf("the create's body holds the token")
				}
			}
		case ok && u == user && p == password:
			t.Fatalf("the account's login = %d %q, want 201 whatever credentials come with it", create.Status,
				create.Body)
		case !isAnswer(create, profiled(fuzzRules.LoginRefused)) && !isAnswer(create, profiled(fuzzRules.Malformed)):
			t.Fatalf("a create = %d %q, want 201 or a fixed form", create.Status, create.Body)
		}
		read := s.Do(context.Background(), &Request{Method: method, Path: path, Header: h})
		bu, bp, bok := referenceBasic(authorization)
		rightBasic := bok && bu == user && bp == password && xAuthToken == ""
		reads := method == "GET" || method == "HEAD"
		open := reads && openPaths[path]
		switch {
		case method == "POST" && (path == "/redfish/v1/SessionService/Sessions" ||
			path == "/redfish/v1/SessionService/Sessions/"):
			if !isAnswer(read, profiled(fuzzRules.Malformed)) {
				t.Fatalf("a create with no body = %d %q, want the malformed form", read.Status, read.Body)
			}
		case open && len(h) == 0:
			if isAnswer(read, profiled(fuzzRules.Unauthorized)) {
				t.Fatalf("%s of the open path %q was refused", method, path)
			}
		case open:
		case !rightBasic:
			if !isAnswer(read, profiled(fuzzRules.Unauthorized)) {
				t.Fatalf("%q %q with credentials that are not the account's alone = %d %q, want the unauthorised form",
					method, path, read.Status, read.Body)
			}
		case reads && path == "/redfish/v1/Systems":
			if read.Status != 200 {
				t.Fatalf("good Basic credentials = %d %q, want 200", read.Status, read.Body)
			}
		case isAnswer(read, profiled(fuzzRules.Unauthorized)):
			t.Fatalf("%q %q with the account's Basic credentials got the unauthorised form", method, path)
		}
	})
}

// asJSON is s as a JSON string carries it: each byte that is not UTF-8 a replacement character of its own.
func asJSON(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			b.WriteRune(utf8.RuneError)
		} else {
			b.WriteString(s[:n])
		}
		s = s[n:]
	}
	return b.String()
}

// FuzzUnauthorisedPath sends any path without credentials to a controller whose unauthorised form names its path,
// and holds the answer to valid JSON naming that path and no other.
func FuzzUnauthorisedPath(f *testing.F) {
	for _, p := range []string{"/redfish/v1/Systems", "/redfish/v1/Chassis", `/a"b`, `/a\b`, "/a\x01b", "/a\xffb", "/a<b>&c",
		"", "/redfish/v1/Systems/1", "/redfish/v1/Systemsx", "\u2028", "/redfish/v1/Systems/redfish/v1/Systems"} {
		f.Add(p)
	}
	const target = "/redfish/v1/Systems"
	rules := fuzzRules
	rules.Unauthorized = status(401, `{"error":{"message":"The resource at the URI '`+target+
		`' is unauthorized.","MessageArgs":["`+target+`"],"Longer":"`+target+`/1","Shorter":"/redfish/v1"}}`)
	clk := clock.NewDriven(time.Unix(0, 0))
	s, err := New(oneResource{}, testErrs, null.New(clk), clk, WithSessions(Sessions{
		Seed: []byte("fuzz"), Profile: rules, UnauthorizedPath: target}))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, path string) {
		a := s.Do(context.Background(), &Request{Method: "GET", Path: path})
		if openPaths[path] {
			return
		}
		var body struct {
			Error struct {
				Message         string `json:"message"`
				MessageArgs     []string
				Longer, Shorter string
			} `json:"error"`
		}
		named := asJSON(path)
		if err := json.Unmarshal(a.Body, &body); err != nil || a.Status != 401 ||
			body.Error.Message != "The resource at the URI '"+named+"' is unauthorized." ||
			len(body.Error.MessageArgs) != 1 || body.Error.MessageArgs[0] != named || body.Error.Longer != target+"/1" ||
			body.Error.Shorter != "/redfish/v1" {
			t.Fatalf("GET %q = %d %q (%v), want the form naming the path", path, a.Status, a.Body, err)
		}
	})
}
