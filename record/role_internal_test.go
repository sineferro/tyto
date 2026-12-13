// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"bytes"
	"encoding/base64"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
)

// fzUnreserved says whether s is one or more of the characters a URI never escapes, and no dot segment.
func fzUnreserved(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, c := range []byte(s) {
		alnum := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
		if !alnum && strings.IndexByte("-._~", c) < 0 {
			return false
		}
	}
	return true
}

func FuzzMember(f *testing.F) {
	for _, link := range []string{AccountsPath + "/1", AccountsPath + "/Administrator", AccountsPath + "/a-b.c_d~e"} {
		f.Add(link)
	}
	for _, link := range []string{AccountsPath, AccountsPath + "/", AccountsPath + "/1/", AccountsPath + "/1?x=1",
		AccountsPath + "/1#f", AccountsPath + "/1/Actions/x", AccountsPath + "/%2e%2e", AccountsPath + "/..",
		AccountsPath + "/.", AccountsPath + "/a b", AccountsPath + "/a\tb", AccountsPath + "/1\r\nGET /x HTTP/1.1",
		"/redfish/v1/AccountService/AccountsEvil/1", "https://bmc.example" + AccountsPath + "/1",
		"//bmc.example" + AccountsPath + "/1", AccountsPath + "/../../Systems", "/redfish/v1/accountservice/accounts/1",
		AccountsPath + "/caf\xc3\xa9"} {
		f.Add(link)
	}
	f.Fuzz(func(t *testing.T, link string) {
		rest, under := strings.CutPrefix(link, AccountsPath+"/")
		want := under && fzUnreserved(rest)
		if got := isMember(link); got != want {
			t.Fatalf("isMember(%q) = %v, want %v", link, got, want)
		}
	})
}

// fzWalks is what the two walks make of body, read whole.
type fzWalks struct {
	links      []string
	ok         bool
	role       string
	match      bool
	underCap   bool
	collection bool
}

func FuzzAccountWalks(f *testing.F) {
	member := func(n string) string { return `{"@odata.id":"` + AccountsPath + "/" + n + `"}` }
	seeds := []struct {
		body, user string
		want       fzWalks
	}{
		{`{"@odata.id":"` + AccountsPath + `","Members":[` + member("1") + `,` + member("2") + `]}`, "x",
			fzWalks{links: []string{AccountsPath + "/1", AccountsPath + "/2"}, ok: true, collection: true}},
		{`{"Members@odata.nextLink":"` + AccountsPath + `?$skip=1","Members":[` + member("1") + `]}`, "x",
			fzWalks{links: []string{AccountsPath + "/1"}, ok: true, collection: true}},
		{`{"Members":[` + member("..") + `,{"@odata.id":"` + AccountsPath + `/1\r\nX: y"},` + member("3") + `]}`, "x",
			fzWalks{links: []string{AccountsPath + "/3"}, ok: true, collection: true}},
		{`{"Members":{"@odata.id":"` + AccountsPath + `/1"}}`, "x", fzWalks{collection: true}},
		{`{"Oem":{"Members":[` + member("1") + `]}}`, "x", fzWalks{collection: true}},
		{`{"UserName":"Administrator","RoleId":"Operator"}`, "Administrator", fzWalks{role: "Operator", match: true}},
		{`{"UserName":"administrator","RoleId":"Operator"}`, "Administrator", fzWalks{}},
		{`{"Oem":{"UserName":"Administrator"},"UserName":"other","RoleId":"Operator"}`, "Administrator", fzWalks{}},
		{`{"UserName":"Administrator","RoleId":7}`, "Administrator", fzWalks{role: trace.RoleUnknown, match: true}},
		{`{"UserName":"Administrator"}`, "Administrator", fzWalks{role: trace.RoleUnknown, match: true}},
		{`{"UserName":"Administrator","RoleId":"` + strings.Repeat("r", 65) + `"}`, "Administrator",
			fzWalks{role: trace.RoleUnknown, match: true}},
		{`{"UserName":"Administrator","RoleId":"` + strings.Repeat("r", 64) + `"}`, "Administrator",
			fzWalks{role: strings.Repeat("r", 64), match: true}},
	}
	var many, first []string
	for i := range MaxRoleMembers + 3 {
		many = append(many, member(strconv.Itoa(i)))
		if i < MaxRoleMembers {
			first = append(first, AccountsPath+"/"+strconv.Itoa(i))
		}
	}
	seeds = append(seeds, struct {
		body, user string
		want       fzWalks
	}{`{"Members":[` + strings.Join(many, ",") + `]}`, "x", fzWalks{links: first, ok: true, collection: true}})
	for _, s := range seeds {
		f.Add([]byte(s.body), s.user, 7)
	}
	f.Add([]byte(`{"UserName":"Administrator","Pad":"`+strings.Repeat("p", MaxRoleBody)+`","RoleId":"Operator"}`),
		"Administrator", 65536)
	f.Fuzz(func(t *testing.T, body []byte, user string, split int) {
		walk := func(r func() io.Reader) fzWalks {
			var w fzWalks
			w.links, w.ok = AccountMembers(r())
			w.role, w.match = AccountRole(r(), user)
			return w
		}
		whole := walk(func() io.Reader { return bytes.NewReader(body) })
		if split < 1 {
			split = 1
		}
		pieces := walk(func() io.Reader { return iotest.HalfReader(&fzSplit{b: body, n: split}) })
		if !slices.Equal(whole.links, pieces.links) || whole.ok != pieces.ok || whole.role != pieces.role ||
			whole.match != pieces.match {
			t.Fatalf("read whole %+v, in pieces of %d %+v", whole, split, pieces)
		}
		for _, s := range seeds {
			if string(body) != s.body || user != s.user {
				continue
			}
			if s.want.collection && (!slices.Equal(whole.links, s.want.links) || whole.ok != s.want.ok) {
				t.Fatalf("the seed's members %q ok %v, want %q %v", whole.links, whole.ok, s.want.links, s.want.ok)
			}
			if !s.want.collection && (whole.role != s.want.role || whole.match != s.want.match) {
				t.Fatalf("the seed's role %q match %v, want %q %v", whole.role, whole.match, s.want.role, s.want.match)
			}
		}
		if len(whole.links) > MaxRoleMembers || len(body) > MaxRoleBody && (whole.ok || whole.match) {
			t.Fatalf("%d links, ok %v, match %v from %d bytes: over a cap", len(whole.links), whole.ok, whole.match, len(body))
		}
		for _, l := range whole.links {
			if !isMember(l) {
				t.Fatalf("a link isMember refuses was taken: %q", l)
			}
		}
		if whole.match && whole.role != trace.RoleUnknown && (whole.role == "" || len(whole.role) > trace.MaxRole ||
			!utf8.ValidString(whole.role)) {
			t.Fatalf("role %q is neither the unknown role nor a short string", whole.role)
		}
		if !whole.match && whole.role != "" {
			t.Fatalf("role %q without a match", whole.role)
		}
	})
}

// fzSplit reads b at most n bytes at a time.
type fzSplit struct {
	b []byte
	n int
}

func (s *fzSplit) Read(p []byte) (int, error) {
	if len(s.b) == 0 {
		return 0, io.EOF
	}
	k := copy(p[:min(len(p), s.n)], s.b)
	s.b = s.b[k:]
	return k, nil
}

func FuzzRelay(f *testing.F) {
	const own = "127.0.0.1:8443"
	seeds := []struct {
		method, target string
		relay          bool
	}{
		{"GET", "/redfish/v1/", false},
		{"GET", "https://" + own + "/redfish/v1/", false},
		{"GET", "HTTPS://" + own + "/redfish/v1/", false},
		{"GET", "hTtPs://" + own + "/redfish/v1/?$top=1", false},
		{"OPTIONS", "*", false},
		{"CONNECT", own, true},
		{"CONNECT", "other.example:443", true},
		{"GET", own, true},
		{"GET", "other.example:443", true},
		{"GET", "https://other.example/redfish/v1/", true},
		{"GET", "http://" + own + "/redfish/v1/", true},
		{"GET", "https://user@" + own + "/redfish/v1/", true},
		{"GET", "https://" + own + "@other.example/redfish/v1/", true},
		{"GET", "https://localhost:8443/redfish/v1/", true},
		{"GET", "https://127.0.0.1:8444/redfish/v1/", true},
		{"GET", "https://127.0.0.1:8443.other.example/redfish/v1/", true},
		{"GET", "https://127.000.0.1:8443/redfish/v1/", true},
		{"GET", "ftp://" + own + "/x", true},
	}
	for _, s := range seeds {
		f.Add(s.method, s.target)
	}
	f.Fuzz(func(t *testing.T, method, target string) {
		got := isRelay(method, target, own)
		for _, s := range seeds {
			if s.method == method && s.target == target && got != s.relay {
				t.Fatalf("isRelay(%q, %q) = %v, want %v", method, target, got, s.relay)
			}
		}
		if method == "CONNECT" && !got {
			t.Fatalf("CONNECT %q forwarded", target)
		}
		if got || strings.HasPrefix(target, "/") || method == "OPTIONS" && target == "*" {
			return
		}
		// Anything else forwarded names the run itself, as https, with nothing between the scheme and its authority.
		rest := ""
		if len(target) >= len("https://") && strings.EqualFold(target[:len("https://")], "https://") {
			rest = target[len("https://"):]
		}
		after, mine := strings.CutPrefix(rest, own)
		if !mine || after != "" && after[0] != '/' && after[0] != '?' {
			t.Fatalf("isRelay(%q, %q) forwards a target that is not the run's own", method, target)
		}
	})
}

func FuzzOwnPath(f *testing.F) {
	const own = "127.0.0.1:8443"
	seeds := []struct{ method, target, path string }{
		{"GET", "/redfish/v1/Systems", "/redfish/v1/Systems"},
		{"GET", "https://" + own + "/redfish/v1/Systems", "/redfish/v1/Systems"},
		{"POST", "HTTPS://" + own + "/redfish/v1/SessionService/Sessions/?x=1", "/redfish/v1/SessionService/Sessions/"},
		{"GET", "https://" + own, "/"},
		{"GET", "https://" + own + "?$top=1", "/"},
		{"OPTIONS", "*", "*"},
		{"GET", "//" + own + "/redfish/v1/", "//" + own + "/redfish/v1/"},
	}
	for _, s := range seeds {
		f.Add(s.method, s.target)
	}
	f.Fuzz(func(t *testing.T, method, target string) {
		if isRelay(method, target, own) {
			return
		}
		sent, _, _ := strings.Cut(target, "?")
		got := ownPath(sent, own)
		for _, s := range seeds {
			if s.method == method && s.target == target && got != s.path {
				t.Fatalf("ownPath(%q) = %q, want %q", sent, got, s.path)
			}
		}
		switch {
		case strings.HasPrefix(target, "/"), method == "OPTIONS" && target == "*":
			if got != sent {
				t.Fatalf("ownPath(%q) = %q, want a path form kept as sent", sent, got)
			}
		case !strings.HasPrefix(got, "/"):
			t.Fatalf("ownPath(%q) = %q, not a path", sent, got)
		case sent[len("https://"):] != own+got && (got != "/" || sent[len("https://"):] != own):
			t.Fatalf("ownPath(%q) = %q, not what follows the run's authority", sent, got)
		}
	})
}

func TestRoleBodiesRead(t *testing.T) {
	link := func(n string) string { return `{"@odata.id":"` + AccountsPath + "/" + n + `"}` }
	for _, c := range []struct {
		name, body string
		links      []string
		ok         bool
	}{
		{"read", `{"Members":[` + link("1") + `]}`, []string{AccountsPath + "/1"}, true},
		{"a name of another case", `{"members":[` + link("1") + `]}`, nil, false},
		{"a name given twice below", `{"Oem":{"X":1,"X":2},"Members":[` + link("1") + `]}`, nil, false},
		{"a member's id given twice", `{"Members":[{"@odata.id":"` + AccountsPath + `/1","@odata.id":"` + AccountsPath +
			`/2"},` + link("3") + `]}`, nil, false},
	} {
		links, ok := AccountMembers(strings.NewReader(c.body))
		if ok != c.ok || !slices.Equal(links, c.links) {
			t.Errorf("%s: AccountMembers = %q, %v; want %q, %v", c.name, links, ok, c.links, c.ok)
		}
	}
	for _, c := range []struct {
		name, body, role string
		match            bool
	}{
		{"read", `{"UserName":"u","RoleId":"Operator"}`, "Operator", true},
		{"a name of another case", `{"username":"u","RoleId":"Operator"}`, "", false},
		{"a name given twice below", `{"UserName":"u","Oem":{"X":1,"X":2},"RoleId":"Operator"}`, "", false},
	} {
		role, match := AccountRole(strings.NewReader(c.body), "u")
		if role != c.role || match != c.match {
			t.Errorf("%s: AccountRole = %q, %v; want %q, %v", c.name, role, match, c.role, c.match)
		}
	}
}

// A credential a client or a BMC gives on more than one line is none the run can name: the read starts with
// nothing, so the role is unknown.
func TestCredentialsOfRepeatedLines(t *testing.T) {
	line := func(name, value string) wire.Header { return wire.Header{Name: name, Value: value} }
	create := func(tokens ...string) *wire.Incoming {
		var hs []wire.Header
		for _, v := range tokens {
			hs = append(hs, line("X-Auth-Token", v))
		}
		return &wire.Incoming{Head: &wire.Response{Status: 201, Headers: hs}}
	}
	x := &exch{req: &wire.Request{Method: "POST", Target: sessionsPath}, path: sessionsPath}
	for name, c := range map[string]struct {
		in   *wire.Incoming
		want string
	}{
		"one token":         {create("t1"), "t1"},
		"two tokens":        {create("t1", "t2"), ""},
		"no token answered": {create(), ""},
	} {
		got, ok := x.credentials(c.in)
		if !ok || got.value != c.want {
			t.Errorf("%s: credentials = %+v, %v; want value %q", name, got, ok, c.want)
		}
	}
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("u:p"))
	y := &exch{path: "/redfish/v1/Systems"}
	for name, c := range map[string]struct {
		lines []wire.Header
		want  string
	}{
		"one line":   {[]wire.Header{line("Authorization", basic)}, basic},
		"two lines":  {[]wire.Header{line("Authorization", basic), line("authorization", basic)}, ""},
		"with token": {[]wire.Header{line("Authorization", basic), line("X-Auth-Token", "t")}, ""},
	} {
		y.req = &wire.Request{Method: "GET", Target: y.path, Headers: c.lines}
		got, ok := y.credentials(&wire.Incoming{Head: &wire.Response{Status: 200}})
		if !ok || got.value != c.want {
			t.Errorf("%s: credentials = %+v, %v; want value %q", name, got, ok, c.want)
		}
	}
}
