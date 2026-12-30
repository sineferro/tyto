// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/machine/null"
)

func basicValue(userPass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(userPass))
}

var basicCases = []struct {
	value, user, password string
	ok                    bool
}{
	{basicValue("alice:secret-1"), "alice", "secret-1", true},
	{"basic " + base64.StdEncoding.EncodeToString([]byte("alice:secret-1")), "alice", "secret-1", true},
	{"BASIC " + base64.StdEncoding.EncodeToString([]byte("bob:x")), "bob", "x", true},
	{basicValue("carol:pa:ss"), "carol", "pa:ss", true},
	{basicValue(strings.Repeat("u", maxCredential) + ":p"), strings.Repeat("u", maxCredential), "p", true},
	{basicValue("u:" + strings.Repeat("p", maxCredential)), "u", strings.Repeat("p", maxCredential), true},
	{"", "", "", false},
	{"Basic", "", "", false},
	{"Basic ", "", "", false},
	{"Basic !!!!", "", "", false},
	{"Basic" + base64.StdEncoding.EncodeToString([]byte("alice:secret-1")), "", "", false},
	{"Basic  " + base64.StdEncoding.EncodeToString([]byte("alice:secret-1")), "", "", false},
	{"Digest " + base64.StdEncoding.EncodeToString([]byte("alice:secret-1")), "", "", false},
	{basicValue("no-colon"), "", "", false},
	{basicValue(":secret"), "", "", false},
	{basicValue("alice:"), "", "", false},
	{basicValue("alice:secret-1") + "@@", "", "", false},
	{"Basic YWxpY2U6c2VjcmV0LTE\r\n=", "", "", false},
	{"Basic YWxpY2U6c2VjcmV0LTF=", "", "", false}, // non-canonical padding bits
	{basicValue("alice:\xff\xfe"), "", "", false},
	{basicValue("al\x00ice:secret"), "", "", false},
	{basicValue("alice:sec\nret"), "", "", false},
	{basicValue("alice:sec\rret"), "", "", false},
	{basicValue("alice:sec\x7fret"), "", "", false},
	{basicValue(strings.Repeat("u", maxCredential+1) + ":p"), "", "", false},
	{basicValue("u:" + strings.Repeat("p", maxCredential+1)), "", "", false},
	{basicValue("alice:secret-1") + " " + basicValue("bob:x")[len("Basic "):], "", "", false},
}

// referenceBasic is the Basic rule written out plainly, so a fuzzer can hold parseBasic to it both ways.
func referenceBasic(value string) (user, password string, ok bool) {
	scheme, encoded, found := strings.Cut(value, " ")
	if !found || !strings.EqualFold(scheme, "Basic") || len(encoded) > base64.StdEncoding.EncodedLen(2*maxCredential+1) {
		return "", "", false
	}
	if strings.ContainsAny(encoded, "\r\n") {
		return "", "", false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || !utf8.Valid(raw) || bytes.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", "", false
	}
	user, password, found = strings.Cut(string(raw), ":")
	if !found || user == "" || password == "" || len(user) > maxCredential || len(password) > maxCredential {
		return "", "", false
	}
	return user, password, true
}

func TestParseBasic(t *testing.T) {
	for _, c := range basicCases {
		user, password, ok := parseBasic(c.value)
		if ok != c.ok || user != c.user || password != c.password {
			t.Errorf("parseBasic(%.60q) = %.40q, %.40q, %v; want %.40q, %.40q, %v", c.value, user, password, ok, c.user,
				c.password, c.ok)
		}
		if u, p, ok := referenceBasic(c.value); ok != c.ok || u != c.user || p != c.password {
			t.Errorf("the reference reads %.60q as %.40q, %.40q, %v: the table and the reference disagree", c.value, u, p, ok)
		}
	}
}

func TestParseBasicBound(t *testing.T) {
	huge := "Basic " + strings.Repeat("QUFB", 1<<19)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, _, ok := parseBasic(huge)
	runtime.ReadMemStats(&after)
	if ok || after.TotalAlloc-before.TotalAlloc > 64<<10 {
		t.Errorf("a 2 MiB Basic value: ok %v after allocating %d bytes, want a refusal before decoding it", ok,
			after.TotalAlloc-before.TotalAlloc)
	}
	if _, _, ok := parseBasic(basicValue("alice:secret-1")); !ok {
		t.Error("parseBasic refuses a good value")
	}
}

var loginCases = []struct {
	body, user, password string
	ok                   bool
}{
	{`{"UserName":"alice","Password":"secret-1"}`, "alice", "secret-1", true},
	{` { "Password" : "pA" , "UserName" : "bob" } `, "bob", "pA", true},
	{`{"UserName":"alice","Password":"secret-1","Id":"chosen","Token":"chosen-too"}`, "alice", "secret-1", true},
	{`{"UserName":"` + strings.Repeat("u", maxCredential) + `","Password":"p"}`, strings.Repeat("u", maxCredential), "p",
		true},
	{`{"UserName":"alice","Password":"secret-1"}` + strings.Repeat(" ", maxLogin-42), "alice", "secret-1", true},
	{`{"UserName":"alice","Password":"secret-1"}` + strings.Repeat(" ", maxLogin-41), "", "", false},
	{"", "", "", false},
	{"{", "", "", false},
	{"[]", "", "", false},
	{"null", "", "", false},
	{`"alice"`, "", "", false},
	{`{"UserName":"alice"}`, "", "", false},
	{`{"Password":"secret-1"}`, "", "", false},
	{`{"UserName":"","Password":"secret-1"}`, "", "", false},
	{`{"UserName":"alice","Password":""}`, "", "", false},
	{`{"UserName":1,"Password":"secret-1"}`, "", "", false},
	{`{"UserName":"alice","Password":null}`, "", "", false},
	{`{"UserName":null,"Password":"secret-1"}`, "", "", false},
	{`{"UserName":"alice","Password":"secret-1"}{}`, "", "", false},
	{`{"UserName":"alice","Password":"secret-1"} x`, "", "", false},
	{`{"UserName":"bob","UserName":"alice","Password":"secret-1"}`, "", "", false},
	{`{"username":"alice","Password":"secret-1"}`, "", "", false},
	{`{"UserName":"alice","password":"secret-1"}`, "", "", false},
	{`{"UserName":"alice","Password":"secret-1","Oem":{}}`, "", "", false},
	{`{"UserName":"alice","Password":"secret-1","Id":{"a":1,"a":2}}`, "", "", false},
	{`{"UserName":"alice","Password":"secret-1","Id":{"a":1,"A":2}}`, "alice", "secret-1", true},
	{`{"UserName":"al\u0000ice","Password":"secret-1"}`, "", "", false},
	{`{"UserName":"alice","Password":"sec\nret"}`, "", "", false},
	{`{"UserName":"alice","Password":"sec\u007fret"}`, "", "", false},
	{"{\"UserName\":\"al\xffice\",\"Password\":\"secret-1\"}", "", "", false},
	{`{"UserName":"` + strings.Repeat("u", maxCredential+1) + `","Password":"p"}`, "", "", false},
}

// referenceLogin is the login body rule written out plainly: exact member names, no repeats, nothing unknown.
func referenceLogin(body []byte) (user, password string, ok bool) {
	if len(body) > maxLogin || !utf8.Valid(body) || jsonv2.Unmarshal(body, new(any)) != nil {
		return "", "", false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", "", false
	}
	got := map[string]string{}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		key, isKey := tok.(string)
		if err != nil || !isKey || seen[key] {
			return "", "", false
		}
		seen[key] = true
		var raw json.RawMessage
		if dec.Decode(&raw) != nil {
			return "", "", false
		}
		switch key {
		case "Id", "Token":
		case "UserName", "Password":
			var s string
			if raw[0] != '"' || json.Unmarshal(raw, &s) != nil || s == "" || len(s) > maxCredential ||
				strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
				return "", "", false
			}
			got[key] = s
		default:
			return "", "", false
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return "", "", false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", "", false
	}
	if got["UserName"] == "" || got["Password"] == "" {
		return "", "", false
	}
	return got["UserName"], got["Password"], true
}

func TestParseLogin(t *testing.T) {
	for _, c := range loginCases {
		user, password, ok := parseLogin([]byte(c.body))
		if ok != c.ok || user != c.user || password != c.password {
			t.Errorf("parseLogin(%.60q) = %.40q, %.40q, %v; want %.40q, %.40q, %v", c.body, user, password, ok, c.user,
				c.password, c.ok)
		}
		if u, p, ok := referenceLogin([]byte(c.body)); ok != c.ok || u != c.user || p != c.password {
			t.Errorf("the reference reads %.60q as %.40q, %.40q, %v: the table and the reference disagree", c.body, u, p, ok)
		}
	}
}

func TestDerivation(t *testing.T) {
	t.Run("tokens and ids are HMAC-SHA256 of the counter under their own labels", func(t *testing.T) {
		seed := []byte("kat-seed")
		for _, c := range []struct {
			mac  func([]byte, uint64) [32]byte
			n    uint64
			want string
		}{
			{tokenMAC, 1, "703ea3e4f46b416cc0016b962f0092f4bad8ec0e3de7752497a54297c326d074"},
			{tokenMAC, 2, "f1fc6b6a228f3b7ec4d24a063528f9be86d1296c968e496c0b300362e90536b3"},
			{idMAC, 1, "adbf2037a67a2002c0a3ca5b8fc35f0e06b8fceaa5026d08eeaa0dcaf1fa86d7"},
			{idMAC, 2, "0f11b751729ae4517d50821a4485ed7e6cae50e6e8de662a0204f89e01641093"},
		} {
			if got := c.mac(seed, c.n); hex.EncodeToString(got[:]) != c.want {
				t.Errorf("derivation %d gives %x, want %s", c.n, got, c.want)
			}
		}
		if a, b := tokenMAC([]byte("other-seed"), 1), tokenMAC(seed, 1); a == b {
			t.Error("two seeds derive the same token")
		}
	})
	t.Run("a token prints as the MAC's value in the family's digits", func(t *testing.T) {
		const alnum, hexDigits = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789", "0123456789abcdef"
		seed := []byte("kat-seed")
		for _, c := range []struct {
			n    uint64
			form profile.Token
			want string
		}{
			{1, profile.Token{Alphabet: alnum, Length: 20}, "1SkKArQNI8EwCOjYUYle"},
			{2, profile.Token{Alphabet: alnum, Length: 20}, "DTvyKERBdQgaJtgLbdXV"},
			{1, profile.Token{Alphabet: hexDigits, Length: 32}, "bad8ec0e3de7752497a54297c326d074"},
			{2, profile.Token{Alphabet: hexDigits, Length: 32}, "86d1296c968e496c0b300362e90536b3"},
		} {
			if got := printed(tokenMAC(seed, c.n), c.form); got != c.want {
				t.Errorf("token %d in %d of %d characters prints %q, want %q", c.n, c.form.Length, len(c.form.Alphabet),
					got, c.want)
			}
		}
	})
}

// A token longer than any the controller prints is refused before it is looked up, whatever the table holds.
func TestTokenCap(t *testing.T) {
	clk := clock.NewDriven(time.Unix(0, 0))
	s, err := New(oneResource{}, testErrs, null.New(clk), clk, WithSessions(Sessions{
		Seed: []byte("seed"), Profile: logRules, Accounts: []Account{{UserName: "u", RoleID: "Administrator"}}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{maxCredential, maxCredential + 1} {
		tok := strings.Repeat("t", n)
		planted := &session{id: "planted", user: "u", key: sha256.Sum256([]byte(tok)),
			last: time.Unix(0, 0)}
		s.table.mu.Lock()
		s.table.live = append(s.table.live, planted)
		s.table.byKey[planted.key] = planted
		s.table.mu.Unlock()
		got := s.Do(context.Background(), &Request{Method: "GET", Path: "/redfish/v1/Systems",
			Header: []wire.Header{{Name: "X-Auth-Token", Value: tok}}})
		if (got.Status == 200) != (n <= maxCredential) {
			t.Errorf("a planted session's token of %d bytes reads %d, want 200 only within %d", n, got.Status,
				maxCredential)
		}
	}
}

// A session of a user that no account has is none.
func TestSessionWithoutAccount(t *testing.T) {
	clk := clock.NewDriven(time.Unix(0, 0))
	s, err := New(oneResource{}, testErrs, null.New(clk), clk, WithSessions(Sessions{
		Seed: []byte("seed"), Profile: logRules, Accounts: []Account{{UserName: "u", RoleID: "Administrator"}}}))
	if err != nil {
		t.Fatal(err)
	}
	s.table.byKey[sha256.Sum256([]byte("tok"))] = &session{id: "planted", user: "gone", last: time.Unix(0, 0)}
	s.table.live = append(s.table.live, s.table.byKey[sha256.Sum256([]byte("tok"))])
	got := s.Do(context.Background(), &Request{Method: "GET", Path: "/redfish/v1/Systems",
		Header: []wire.Header{{Name: "X-Auth-Token", Value: "tok"}}})
	if got.Status != 401 {
		t.Errorf("a read in it = %d, want 401", got.Status)
	}
}

// nonTestFiles parses the package's non-test sources.
func nonTestFiles(t *testing.T) (*token.FileSet, []*ast.File) {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	return fset, files
}

func calls(n ast.Node, pkg, name string) int {
	var count int
	ast.Inspect(n, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == pkg && sel.Sel.Name == name {
					count++
				}
			}
		}
		return true
	})
	return count
}

// A credential check's timing must not depend on how much of a guess was right: secrets cannot be compared with ==,
// and the one helper that compares them compares digests, in constant time.
func TestSecretComparison(t *testing.T) {
	if reflect.TypeFor[secret]().Comparable() {
		t.Error("secret is comparable with ==")
	}
	fset, files := nonTestFiles(t)
	var helper *ast.FuncDecl
	for _, f := range files {
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "math/rand" || p == "math/rand/v2" {
				t.Errorf("%s imports %s", fset.Position(imp.Pos()), p)
			}
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if fn.Name.Name == "sameSecret" && fn.Recv == nil {
				helper = fn
				continue
			}
			if n := calls(fn, "subtle", "ConstantTimeCompare"); n > 0 {
				t.Errorf("%s: %s compares in constant time itself, want sameSecret the only comparer",
					fset.Position(fn.Pos()), fn.Name.Name)
			}
		}
	}
	if helper == nil {
		t.Fatal("no sameSecret helper")
	}
	if calls(helper, "subtle", "ConstantTimeCompare") != 1 {
		t.Error("sameSecret does not compare the digests in constant time")
	}
}

// logRules lets New build a controller for tests that only exercise the log.
var logRules = profile.Sessions{Cap: manual(1), Timeout: manual(time.Hour), Unauthorized: status(401),
	LoginRefused: status(401), Full: status(503), NotFound: status(404), Malformed: status(400), Forbidden: status(403),
	Logout: status(204), Session: manual(profile.Named{Type: "#Session", Name: "S"}),
	Token: manual(profile.Token{Alphabet: "0123456789abcdef", Length: 32}), Collection: manual(`{}`)}

func manual[T any](v T) profile.Value[T] { return profile.Value[T]{V: v, From: profile.Manual} }

// status is an answer of s alone, or of s and the body given.
func status(s int, body ...string) profile.Value[profile.Answer] {
	return manual(profile.Answer{Status: s, Body: strings.Join(body, "")})
}

// ticking is a source holding the service root alone whose every lookup moves the node clock, so a request ends
// later than it arrived.
type ticking struct{ clk *clock.Driven }

func (s ticking) Captured(path string) (Resource, bool) {
	s.clk.Advance(5 * time.Second)
	if path == "/redfish/v1" {
		return Resource{Status: 200, Body: []byte(`{"Id":"RootService"}`)}, true
	}
	return Resource{}, false
}

func (ticking) Query(string, string) (Resource, bool) { return Resource{}, false }
func (ticking) Example(profile.Form) (Resource, bool) { return Resource{}, false }
func (ticking) Head() []wire.Header                   { return nil }

// testErrs are the error forms the package's own tests answer in.
var testErrs = profile.Errors{NotFound: profile.Value[profile.Form]{V: profile.Redfish},
	Envelope: profile.Value[profile.Envelope]{V: profile.Direct}, Code: profile.Value[string]{V: "Base.1.6.2."},
	MessageID: profile.Value[string]{V: "Base.1.6.2."}, NotAllowed: profile.Value[string]{V: "ResourceInUse"}}

func TestLogBounds(t *testing.T) {
	built := func(t *testing.T) (*Sim, *clock.Driven) {
		t.Helper()
		clk := clock.NewDriven(time.Unix(0, 0))
		s, err := New(ticking{clk}, testErrs, null.New(clk), clk, WithSessions(Sessions{Seed: []byte("seed"), Profile: logRules,
			Accounts: []Account{{UserName: "log-admin", Password: "log-pw-1", RoleID: "Administrator"}}}))
		if err != nil {
			t.Fatal(err)
		}
		return s, clk
	}
	t.Run("the log keeps the newest entries up to its count", func(t *testing.T) {
		s, _ := built(t)
		for i := range maxLog + 5 {
			s.Do(context.Background(), &Request{Method: "GET", Path: "/redfish/v1", RawQuery: "n=" + strconv.Itoa(i)})
		}
		got := s.Log()
		if len(got) != maxLog || got[0].RawQuery != "n=5" || got[len(got)-1].RawQuery != "n="+strconv.Itoa(maxLog+4) {
			t.Fatalf("the log holds %d entries, want the newest %d", len(got), maxLog)
		}
		if n := s.Dropped(); n != 5 {
			t.Errorf("%d entries counted as dropped, want the 5 that gave way", n)
		}
		next, _ := built(t)
		next.Continue(s)
		if again := next.Log(); len(again) != maxLog || again[0].RawQuery != "n=5" || next.Dropped() != 5 {
			t.Errorf("continued, the log holds %d entries with %d dropped, want the %d and the 5", len(again),
				next.Dropped(), maxLog)
		}
	})
	t.Run("an entry keeps a bounded prefix of its method, path and query, and the log its bytes", func(t *testing.T) {
		s, _ := built(t)
		big := strings.Repeat("q", 60<<10)
		n := maxLogBytes/(3*maxLogField) + 2
		for i := range n {
			s.Do(context.Background(), &Request{Method: big, Path: "/" + big, RawQuery: strconv.Itoa(i) + big})
		}
		got := s.Log()
		var kept int
		for _, e := range got {
			if len(e.Method) > maxLogField || len(e.Path) > maxLogField || len(e.RawQuery) > maxLogField {
				t.Fatalf("an entry keeps %d, %d and %d bytes, past %d", len(e.Method), len(e.Path), len(e.RawQuery),
					maxLogField)
			}
			kept += len(e.Method) + len(e.Path) + len(e.RawQuery) + len(e.Auth)
		}
		if len(got) == 0 || kept > maxLogBytes || !strings.HasPrefix(got[len(got)-1].RawQuery, strconv.Itoa(n-1)+"q") {
			t.Fatalf("the log holds %d entries of %d bytes, want the newest within %d bytes", len(got), kept, maxLogBytes)
		}
		if d := s.Dropped(); d != n-len(got) || d == 0 {
			t.Errorf("%d entries counted as dropped, want the %d that gave way", d, n-len(got))
		}
	})
	t.Run("the log is a copy, every answer is logged, and an entry ends when its answer does", func(t *testing.T) {
		s, clk := built(t)
		start := clk.Now()
		s.Do(context.Background(), &Request{Method: "GET", Path: "/redfish/v1"})
		s.Do(context.Background(), &Request{Method: "PATCH", Path: "/redfish/v1",
			Header: []wire.Header{{Name: "Authorization", Value: basicValue("log-admin:log-pw-1")}}})
		got := s.Log()
		if len(got) != 2 || got[1].Method != "PATCH" || got[1].Status != 405 || got[1].Auth != "basic" {
			t.Fatalf("after a read and a refused PATCH the log is %+v, want both, the PATCH with its 405", got)
		}
		if n := s.Dropped(); n != 0 {
			t.Errorf("%d entries counted as dropped from a log within its bounds", n)
		}
		if !got[0].At.Equal(start) || !got[0].Done.After(got[0].At) {
			t.Errorf("the entry spans %v to %v, want from %v to the answer's later time", got[0].At, got[0].Done, start)
		}
		got[0].Path = "changed"
		if again := s.Log(); again[0].Path != "/redfish/v1" {
			t.Errorf("changing a returned entry changed the log: %+v", again[0])
		}
	})
}
