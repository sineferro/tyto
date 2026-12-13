// SPDX-License-Identifier: BSD-3-Clause

package stubbmc_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

func TestStub(t *testing.T) {
	t.Run("T-STUB-001", func(t *testing.T) {
		s, _ := start(t, headersScript())
		got := rawExchange(t, s.Addr(), get("/redfish/v1/Chassis/1"))
		want := "HTTP/1.1 200 OK\r\n" +
			"ETag: W/\"1\"\r\netag: \"2\"\r\nAllow: GET\r\nAllow: HEAD\r\nContent-Length: 2\r\n" +
			"\r\n{}"
		if string(got) != want {
			t.Fatalf("response =\n%q\nwant\n%q", got, want)
		}
	})

	t.Run("T-STUB-002", func(t *testing.T) {
		s, _ := start(t, bignumScript())
		body := "{ \"Big\" :1152921504606846977 ,\n\t\"Odd\":  [ ]   }\n"
		want := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 48\r\n\r\n" + body
		for i := 1; i <= 2; i++ {
			if got := rawExchange(t, s.Addr(), get("/redfish/v1/Odd")); string(got) != want {
				t.Fatalf("response %d =\n%q\nwant\n%q", i, got, want)
			}
		}
	})

	t.Run("T-STUB-006", func(t *testing.T) {
		s, d := start(t, mockupScript())
		reqs := []string{
			"GET /redfish/v1 HTTP/1.1\r\nHost: stub\r\n" + auth + "\r\nX-Case: one\r\nx-case: dup\r\n\r\n",
			"GET /redfish/v1/Systems HTTP/1.1\r\nHost: stub\r\n" + auth + "\r\n\r\n",
			"POST /redfish/v1/Chassis?$top=1&x=%2F HTTP/1.1\r\nHost: stub\r\n" + auth +
				"\r\nContent-Length: 3\r\nConnection: close\r\n\r\nabc",
		}
		a := dial(t, s.Addr())
		br := bufio.NewReader(a)
		for i, r := range reqs[:2] {
			if _, err := io.WriteString(a, r); err != nil {
				t.Fatalf("write %d: %v", i, err)
			}
			resp, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatalf("read %d: %v", i, err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			d.Advance(time.Duration(i+1) * time.Second)
		}
		a.Close()
		rawExchange(t, s.Addr(), reqs[2])

		log := s.Log()
		if len(log) != 3 {
			t.Fatalf("log has %d entries, want 3", len(log))
		}
		sum := sha256.Sum256([]byte("abc"))
		authHeader := wire.Header{Name: "Authorization", Value: basic("admin", "fake-pass"), Raw: auth}
		host := wire.Header{Name: "Host", Value: "stub", Raw: "Host: stub"}
		want := []stubbmc.Entry{
			{ConnID: 1, Method: "GET", Target: "/redfish/v1", Arrived: epoch, BodySHA256: emptySHA256,
				Headers: []wire.Header{host, authHeader,
					{Name: "X-Case", Value: "one", Raw: "X-Case: one"},
					{Name: "x-case", Value: "dup", Raw: "x-case: dup"},
				}},
			{ConnID: 1, Method: "GET", Target: "/redfish/v1/Systems", Arrived: epoch.Add(time.Second), BodySHA256: emptySHA256,
				Headers: []wire.Header{host, authHeader}},
			{ConnID: 2, Method: "POST", Target: "/redfish/v1/Chassis?$top=1&x=%2F", Arrived: epoch.Add(3 * time.Second),
				FirstByte: epoch.Add(3 * time.Second), BodyLen: 3, BodySHA256: hex.EncodeToString(sum[:]),
				Headers: []wire.Header{host, authHeader,
					{Name: "Content-Length", Value: "3", Raw: "Content-Length: 3"},
					{Name: "Connection", Value: "close", Raw: "Connection: close"},
				}},
		}
		for i := range want {
			if !reflect.DeepEqual(log[i], want[i]) {
				t.Errorf("entry %d =\n%+v\nwant\n%+v", i, log[i], want[i])
			}
		}
	})

	t.Run("T-STUB-007", func(t *testing.T) {
		s, _ := start(t, mockupScript())
		c := &http.Client{Timeout: failsafe, Transport: &http.Transport{TLSClientConfig: insecure}}
		fetch := func(p string) []byte {
			t.Helper()
			req, _ := http.NewRequest("GET", "https://"+s.Addr()+p, nil)
			req.Header.Set("Authorization", basic("admin", "fake-pass"))
			resp, err := c.Do(req)
			if err != nil {
				t.Fatalf("GET %s: %v", p, err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != 200 {
				t.Fatalf("GET %s = %d, %v; want 200", p, resp.StatusCode, err)
			}
			return body
		}
		check := func(p string, body []byte) {
			t.Helper()
			if err := sameBytes(body, mockupFile(t, p)); err != nil {
				t.Fatalf("GET %s: body and mockup file %v", p, err)
			}
		}
		seen := walk(t, func(p string) []byte { b := fetch(p); check(p, b); return b })
		check("/redfish/v1", fetch("/redfish/v1/")) // the mockup's own link to the root has the slash
		// Action-info resources are linked by @Redfish.ActionInfo, not @odata.id, so the walk misses them.
		for _, p := range allResources(t) {
			if !seen[p] {
				check(p, fetch(p))
			}
		}
	})

	t.Run("T-STUB-203", func(t *testing.T) {
		s, _ := start(t, mockupScript())
		resource := mockupFile(t, "/redfish/v1/Systems")
		refused := map[string]string{
			"no Authorization":   "",
			"wrong password":     "Authorization: " + basic("admin", "wrong"),
			"password too long":  "Authorization: " + basic("admin", "fake-pass2"),
			"password too short": "Authorization: " + basic("admin", "fake-pas"),
			"wrong user":         "Authorization: " + basic("root", "fake-pass"),
			"Bearer scheme":      "Authorization: Bearer YWRtaW46ZmFrZS1wYXNz",
			"malformed base64":   "Authorization: Basic !!!not-base64",
		}
		for name, authz := range refused {
			code, body := exchange(t, s.Addr(), request("GET", "/redfish/v1/Systems", authz))
			if code != 401 {
				t.Fatalf("%s: status %d, want 401", name, code)
			}
			noTree(t, name, body)
		}
		accepted := map[string]string{
			"scripted account":    auth,
			"scheme lower case":   "Authorization: basic YWRtaW46ZmFrZS1wYXNz",
			"scheme upper case":   "Authorization: BASIC YWRtaW46ZmFrZS1wYXNz",
			"scheme mixed case":   "Authorization: bAsIc YWRtaW46ZmFrZS1wYXNz",
			"header name lowered": "authorization: Basic YWRtaW46ZmFrZS1wYXNz",
		}
		for name, authz := range accepted {
			code, body := exchange(t, s.Addr(), request("GET", "/redfish/v1/Systems", authz))
			if code != 200 || !bytes.Equal(body, resource) {
				t.Fatalf("%s: status %d (body equal %v), want 200 with the resource", name, code, bytes.Equal(body, resource))
			}
		}
		if n, want := len(s.Log()), len(refused)+len(accepted); n != want {
			t.Fatalf("log has %d entries, want %d", n, want)
		}
	})

	t.Run("T-STUB-204", func(t *testing.T) {
		s, _ := start(t, rulesScript())
		chassis := string(mockupFile(t, "/redfish/v1/Chassis/1U"))
		systems := string(mockupFile(t, "/redfish/v1/Systems"))
		steps := []struct {
			why            string
			method, target string
			authz          string
			status         int
			body           string // "" checks the status only
		}{
			{"refused before any rule, and not counted", "GET", "/redfish/v1/Chassis/1U", "", 401, ""},
			{"first matching rule answers", "GET", "/redfish/v1/Chassis/1U?$expand=.", auth, 200, "expand"},
			{"ordinal counts what an earlier rule answered", "GET", "/redfish/v1/Chassis/1U", auth, 503, "second"},
			{"past the ordinal, no rule: the tree", "GET", "/redfish/v1/Chassis/1U", auth, 200, chassis},
			{"query matched as raw text", "GET", "/redfish/v1/Chassis/1U?only", auth, 200, "only"},
			{"query is not a prefix match", "GET", "/redfish/v1/Chassis/1U?$expand=.&x=1", auth, 200, chassis},
			{"method mismatch falls through to the tree", "POST", "/redfish/v1/Chassis/1U", auth, 405, ""},
			{"* matches one segment", "DELETE", "/redfish/v1/SessionService/Sessions/abc", auth, 204, ""},
			{"* does not match two", "DELETE", "/redfish/v1/SessionService/Sessions/abc/x", auth, 404, ""},
			{"empty method matches POST", "POST", "/redfish/v1/Any", auth, 200, "any"},
			{"empty method matches GET", "GET", "/redfish/v1/Any", auth, 200, "any"},
			{"noAuth rule needs no credentials", "GET", "/redfish/v1/Open", "", 200, "open"},
			{"noAuth covers only its own match", "POST", "/redfish/v1/Open", "", 401, ""},
			{"* may match an empty segment (path.Match)", "DELETE", "/redfish/v1/SessionService/Sessions/", auth, 204, ""},
			{"methods match with case", "get", "/redfish/v1/Chassis/1U?only", auth, 405, ""},
			{"a request the tree answers counts toward an ordinal", "GET", "/redfish/v1/Systems", auth, 200, systems},
			{"so the next is the 2nd match", "GET", "/redfish/v1/Systems", auth, 200, "systems-second"},
		}
		for i, st := range steps {
			code, body := exchange(t, s.Addr(), request(st.method, st.target, st.authz))
			if code != st.status || (st.body != "" && string(body) != st.body) {
				t.Fatalf("step %d (%s): %s %s = %d %.60q; want %d %.60q", i+1, st.why, st.method, st.target, code, body,
					st.status, st.body)
			}
			if code >= 400 {
				noTree(t, st.why, body)
			}
		}
		// The 204 script sets no Content-Length; the stub must not add one.
		got := rawExchange(t, s.Addr(), request("DELETE", "/redfish/v1/SessionService/Sessions/abc", auth))
		if want := "HTTP/1.1 204 No Content\r\n\r\n"; string(got) != want {
			t.Fatalf("scripted 204 = %q, want %q", got, want)
		}
	})

	t.Run("T-STUB-205", func(t *testing.T) {
		at := func(s int) time.Time { return epoch.Add(time.Duration(s) * time.Second) }
		log := []stubbmc.Entry{
			{Method: "GET", Target: "/redfish/v1/a", Arrived: at(0)},
			{Method: "GET", Target: "/redfish/v1/b", Arrived: at(1)},
			{Method: "DELETE", Target: "/redfish/v1/s/1", Arrived: at(3)},
			{Method: "GET", Target: "/redfish/v1/a?x=1", Arrived: at(4)},
		}
		all := []stubbmc.Req{{"GET", "/redfish/v1/a"}, {"GET", "/redfish/v1/b"}, {"DELETE", "/redfish/v1/s/1"},
			{"GET", "/redfish/v1/a?x=1"}}
		twoDeletes := append(append([]stubbmc.Entry(nil), log...), log[2])
		mustHold(t, "Exactly all", stubbmc.Exactly(log, all))
		mustBreak(t, "Exactly, one missing", stubbmc.Exactly(log[:3], all), "/redfish/v1/a?x=1")
		mustBreak(t, "Exactly, one extra", stubbmc.Exactly(log, all[:3]), "/redfish/v1/a?x=1")
		mustBreak(t, "Exactly, reordered", stubbmc.Exactly(log, []stubbmc.Req{all[1], all[0], all[2], all[3]}), "/redfish/v1/b")
		mustBreak(t, "Exactly, wrong method",
			stubbmc.Exactly(log, []stubbmc.Req{all[0], all[1], {"GET", "/redfish/v1/s/1"}, all[3]}),
			"DELETE")

		bad := stubbmc.Match{Path: "/redfish/v1/[s"}
		mustBreak(t, "NoneMatched, malformed pattern", stubbmc.NoneMatched(log, bad), "syntax error in pattern")
		mustBreak(t, "AtMostOne, malformed pattern", stubbmc.AtMostOne(log, bad), "syntax error in pattern")
		mustBreak(t, "MinGap, malformed pattern", stubbmc.MinGap(log, bad, time.Second), "syntax error in pattern")

		mustHold(t, "NoneMatched PATCH", stubbmc.NoneMatched(log, stubbmc.Match{Method: "PATCH"}))
		probed := []stubbmc.Entry{{Method: "GET", Target: "/redfish/v1/a", Headers: []wire.Header{{Name: "x-probe", Value: "a"}}}}
		probe := stubbmc.Match{Path: "/redfish/v1/a", Headers: []wire.Header{{Name: "X-Probe", Value: "a"}}}
		mustHold(t, "NoneMatched with a header the log lacks", stubbmc.NoneMatched(log, probe))
		mustBreak(t, "NoneMatched with a header the log has", stubbmc.NoneMatched(probed, probe), "/redfish/v1/a")
		twice := append(append([]stubbmc.Entry(nil), probed...), stubbmc.Entry{Method: "GET", Target: "/redfish/v1/a"}, probed[0])
		mustHold(t, "AtMostOne counts only requests with the header", stubbmc.AtMostOne(twice[:2], probe))
		mustBreak(t, "AtMostOne with the header twice", stubbmc.AtMostOne(twice, probe), "/redfish/v1/a")
		gapped := []stubbmc.Entry{
			{Method: "GET", Target: "/redfish/v1/a", Headers: probed[0].Headers, Arrived: at(0)},
			{Method: "GET", Target: "/redfish/v1/a", Arrived: at(1)},
			{Method: "GET", Target: "/redfish/v1/a", Headers: probed[0].Headers, Arrived: at(3)},
		}
		mustHold(t, "MinGap over requests with the header", stubbmc.MinGap(gapped, probe, 3*time.Second))
		mustBreak(t, "MinGap over all requests", stubbmc.MinGap(gapped, stubbmc.Match{Path: "/redfish/v1/a"}, 3*time.Second),
			"/redfish/v1/a")
		mustBreak(t, "NoneMatched DELETE /s/*",
			stubbmc.NoneMatched(log, stubbmc.Match{Method: "DELETE", Path: "/redfish/v1/s/*"}),
			"/redfish/v1/s/1")

		mustHold(t, "AtMostOne DELETE", stubbmc.AtMostOne(log, stubbmc.Match{Method: "DELETE"}))
		mustBreak(t, "AtMostOne DELETE, repeated", stubbmc.AtMostOne(twoDeletes, stubbmc.Match{Method: "DELETE"}),
			"/redfish/v1/s/1")
		mustHold(t, "AtMostOne /a?x=1", stubbmc.AtMostOne(log, stubbmc.Match{Path: "/redfish/v1/a", Query: "x=1"}))
		mustBreak(t, "AtMostOne /a, any query", stubbmc.AtMostOne(log, stubbmc.Match{Path: "/redfish/v1/a"}), "/redfish/v1/a")
		mustHold(t, "AtMostOne ignores Ordinal", stubbmc.AtMostOne(log, stubbmc.Match{Path: "/redfish/v1/b", Ordinal: 5}))

		mustHold(t, "MinGap GET 1s", stubbmc.MinGap(log, stubbmc.Match{Method: "GET"}, time.Second))
		mustBreak(t, "MinGap GET 2s", stubbmc.MinGap(log, stubbmc.Match{Method: "GET"}, 2*time.Second), "/redfish/v1/b")
		mustHold(t, "MinGap, one match", stubbmc.MinGap(log, stubbmc.Match{Method: "DELETE"}, time.Hour))
		spaced := []stubbmc.Entry{{Method: "GET", Target: "/x", Arrived: at(0)}, {Method: "GET", Target: "/y", Arrived: at(2)},
			{Method: "GET", Target: "/z", Arrived: at(3)}}
		mustBreak(t, "MinGap compares neighbours, not the first", stubbmc.MinGap(spaced, stubbmc.Match{}, 2*time.Second), "/z")

		s, d := start(t, mockupScript())
		exchange(t, s.Addr(), get("/redfish/v1"))
		d.Advance(2 * time.Second)
		exchange(t, s.Addr(), get("/redfish/v1/Systems"))
		mustHold(t, "Exactly on a live log",
			stubbmc.Exactly(s.Log(), []stubbmc.Req{{"GET", "/redfish/v1"}, {"GET", "/redfish/v1/Systems"}}))
		mustHold(t, "MinGap 2s on a live log", stubbmc.MinGap(s.Log(), stubbmc.Match{}, 2*time.Second))
		mustBreak(t, "MinGap 3s on a live log", stubbmc.MinGap(s.Log(), stubbmc.Match{}, 3*time.Second), "/redfish/v1/Systems")
	})

	t.Run("T-STUB-206", func(t *testing.T) {
		s, _ := start(t, mockupScript())
		systems := mockupFile(t, "/redfish/v1/Systems")
		want := treeHead("application/json", systems) + string(systems)
		for _, target := range []string{"/redfish/v1/Systems", "/redfish/v1/Systems", "/redfish/v1/Systems?$top=1"} {
			if err := sameBytes(rawExchange(t, s.Addr(), get(target)), []byte(want)); err != nil {
				t.Fatalf("GET %s: response and tree head plus file %v", target, err)
			}
		}
		if got, want := rawExchange(t, s.Addr(), request("HEAD", "/redfish/v1/Systems", auth)),
			treeHead("application/json", systems); string(got) != want {
			t.Fatalf("HEAD =\n%q\nwant\n%q", got, want)
		}
		meta, err := os.ReadFile(filepath.Join(tree, "$metadata", "index.xml"))
		if err != nil {
			t.Fatal(err)
		}
		if err := sameBytes(rawExchange(t, s.Addr(), get("/redfish/v1/$metadata")),
			[]byte(treeHead("application/xml", meta)+string(meta))); err != nil {
			t.Fatalf("GET $metadata: response and XML head plus index.xml %v", err)
		}
		code, body := exchange(t, s.Addr(), get("/redfish"))
		var version map[string]any
		if code != 200 || json.Unmarshal(body, &version) != nil ||
			!reflect.DeepEqual(version, map[string]any{"v1": "/redfish/v1/"}) {
			t.Fatalf("GET /redfish = %d %q, want 200 with the version object", code, body)
		}
		code, body = exchange(t, s.Addr(), get("/redfish/v1/NoSuchThing"))
		if code != 404 {
			t.Fatalf("GET unknown = %d, want 404", code)
		}
		noTree(t, "404", body)
	})

	t.Run("T-STUB-221", func(t *testing.T) {
		s, _ := start(t, headerRuleScript())
		meta, err := os.ReadFile(filepath.Join(tree, "$metadata", "index.xml"))
		if err != nil {
			t.Fatal(err)
		}
		root := mockupFile(t, "/redfish/v1")
		for target, want := range map[string][]byte{
			"/redfish":              []byte(`{"v1": "/redfish/v1/"}`),
			"/redfish/v1":           root,
			"/redfish/v1/":          root,
			"/redfish/v1/$metadata": meta,
			"/redfish/v1/odata":     mockupFile(t, "/redfish/v1/odata"),
		} {
			if code, body := exchange(t, s.Addr(), request("GET", target, "")); code != 200 || !bytes.Equal(body, want) {
				t.Errorf("GET %s without credentials = %d (body equal %v), want 200 with the tree's answer",
					target, code, bytes.Equal(body, want))
			}
		}
		for _, target := range []string{"/redfish/", "/redfish/v1/$metadata/", "/redfish/v1/odata/"} {
			if code, _ := exchange(t, s.Addr(), request("GET", target, "")); code != 200 {
				t.Errorf("GET %s without credentials = %d, want 200: one trailing slash is the same path", target, code)
			}
		}
		if raw := rawExchange(t, s.Addr(), request("HEAD", "/redfish/v1/", "")); !bytes.HasPrefix(raw, []byte("HTTP/1.1 200 ")) {
			t.Errorf("HEAD /redfish/v1/ without credentials = %q, want 200", raw)
		}
		code, body := exchange(t, s.Addr(), request("GET", "/redfish/v1/Systems", ""))
		if code != 401 {
			t.Errorf("GET /redfish/v1/Systems without credentials = %d, want 401", code)
		}
		noTree(t, "Systems without credentials", body)
		for _, r := range []struct{ method, target string }{
			{"POST", "/redfish/v1/"}, {"PATCH", "/redfish"}, {"DELETE", "/redfish/v1/odata"}, {"PUT", "/redfish/v1/$metadata"},
			{"GET", "/redfish/v1//"}, {"GET", "/redfish//"}, {"GET", "/redfish/v1/?$expand=*"}, {"GET", "/redfish/v1/odata?x"},
			{"GET", "/redfish/v1/odata//"},
		} {
			if code, body := exchange(t, s.Addr(), request(r.method, r.target, "")); code != 401 {
				t.Errorf("%s %s without credentials = %d (%q), want 401", r.method, r.target, code, body)
			}
		}
		code, body = exchange(t, s.Addr(), request("GET", "/redfish/v1/", "X-Case: rule"))
		if code != 200 || string(body) != "rule" {
			t.Errorf("GET /redfish/v1/ with the rule's header = %d %q, want the rule's answer", code, body)
		}
	})
}

func TestHangFault(t *testing.T) {
	t.Parallel()
	s, _ := start(t, hangScript())
	if code, _ := exchange(t, s.Addr(), get("/redfish/v1")); code != 200 {
		t.Fatalf("a request no fault matches = %d, want 200", code)
	}
	c := dial(t, s.Addr())
	send(t, c, "DELETE /redfish/v1/SessionService/Sessions/1 HTTP/1.1\r\nHost: stub\r\n"+auth+"\r\n\r\n"+
		"GET /redfish/v1 HTTP/1.1\r\nHost: stub\r\n"+auth+"\r\n\r\n")
	quiet(t, c, "after a hang")
	waitLog(t, s, 3)
	if err := stubbmc.Exactly(s.Log(),
		[]stubbmc.Req{{"GET", "/redfish/v1"}, {"DELETE", "/redfish/v1/SessionService/Sessions/1"},
			{"GET", "/redfish/v1"}}); err != nil {
		t.Fatalf("a request after the hang must still be logged: %v", err)
	}
	s.Close()
	if _, err := c.Read(make([]byte, 1)); err == nil || isTimeout(err) {
		t.Fatalf("Close did not end the hung connection (read: %v)", err)
	}
}

func TestKeepAlive(t *testing.T) {
	s, _ := start(t, mockupScript())
	// stillOpen sends req, reads its answer, then reports whether a second request is answered.
	stillOpen := func(t *testing.T, req string) bool {
		t.Helper()
		c := dial(t, s.Addr())
		io.WriteString(c, req)
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("first request: %v", err)
		}
		if resp.StatusCode != 200 {
			t.Fatalf("first request: status %d", resp.StatusCode)
		}
		io.Copy(io.Discard, resp.Body)
		io.WriteString(c, "GET /redfish/v1 HTTP/1.1\r\nHost: stub\r\n"+auth+"\r\n\r\n")
		_, err = http.ReadResponse(br, nil)
		return err == nil
	}
	req := func(proto, connection string) string {
		h := ""
		if connection != "" {
			h = "Connection: " + connection + "\r\n"
		}
		return "GET /redfish/v1 " + proto + "\r\nHost: stub\r\n" + auth + "\r\n" + h + "\r\n"
	}
	for _, c := range []struct {
		name, proto, connection string
		open                    bool
	}{
		{"HTTP/1.1 keeps it", "HTTP/1.1", "", true},
		{"HTTP/1.0 keep-alive keeps it", "HTTP/1.0", "keep-alive", true},
		{"HTTP/1.0 closes it", "HTTP/1.0", "", false},
		{"close in upper case", "HTTP/1.1", "CLOSE", false},
		{"close in a token list", "HTTP/1.1", "foo, close", false},
	} {
		if got := stillOpen(t, req(c.proto, c.connection)); got != c.open {
			t.Errorf("%s: connection open = %v, want %v", c.name, got, c.open)
		}
	}
}

func TestScriptedFraming(t *testing.T) {
	s, _ := start(t, scriptedFramingScript())
	keepAlive := func(method, path string) string {
		return method + " " + path + " HTTP/1.1\r\nHost: stub\r\n\r\n"
	}
	// rawExchange reads to EOF, so each of these returning at all proves the stub closed.
	for path, want := range map[string]string{
		"/redfish/v1/NoLength":     "HTTP/1.1 200 OK\r\n\r\nabc",
		"/redfish/v1/Closing":      "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok",
		"/redfish/v1/ClosingFirst": "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 2\r\n\r\nok",
	} {
		if got := rawExchange(t, s.Addr(), keepAlive("GET", path)); string(got) != want {
			t.Errorf("GET %s = %q, want %q and a close", path, got, want)
		}
	}
	c := dial(t, s.Addr())
	io.WriteString(c, keepAlive("GET", "/redfish/v1/Framed")+keepAlive("GET", "/redfish/v1/Framed"))
	br := bufio.NewReader(c)
	for i := 1; i <= 2; i++ {
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("framed response %d on one connection: %v", i, err)
		}
		io.Copy(io.Discard, resp.Body)
	}
	head := request("HEAD", "/redfish/v1/Head", "")
	if got, want := rawExchange(t, s.Addr(), head), "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\nbody"; string(got) != want {
		t.Errorf("scripted HEAD = %q, want the script's bytes, body included: %q", got, want)
	}
}

func TestStubErrors(t *testing.T) {
	s, _ := start(t, mockupScript())
	for name, c := range map[string]struct{ req, want string }{
		"401": {request("GET", "/redfish/v1/Systems", ""),
			"HTTP/1.1 401 Unauthorized\r\nWWW-Authenticate: Basic realm=\"stubbmc\"\r\nContent-Length: 0\r\n\r\n"},
		"404": {get("/redfish/v1/NoSuchThing"), "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n"},
		"405 PATCH": {request("PATCH", "/redfish/v1/Systems", auth),
			"HTTP/1.1 405 Method Not Allowed\r\nAllow: GET, HEAD\r\nContent-Length: 0\r\n\r\n"},
		"405 OPTIONS": {request("OPTIONS", "/redfish/v1/Systems", auth),
			"HTTP/1.1 405 Method Not Allowed\r\nAllow: GET, HEAD\r\nContent-Length: 0\r\n\r\n"},
	} {
		if got := rawExchange(t, s.Addr(), c.req); string(got) != c.want {
			t.Errorf("%s = %q, want %q", name, got, c.want)
		}
	}
}

func TestMalformedRequest(t *testing.T) {
	s, _ := start(t, mockupScript())
	const refused = "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n"
	// rawExchange reads to EOF, so getting an answer at all proves the stub closed after the 400.
	if got := rawExchange(t, s.Addr(), "GET /redfish/v1\r\n\r\n"); string(got) != refused {
		t.Fatalf("bad request line = %q, want %q", got, refused)
	}
	if got := rawExchange(t, s.Addr(), "GET /redfish/v1 HTTP/1.1\r\nBad Header\r\n\r\n"); string(got) != refused {
		t.Fatalf("bad header = %q, want %q", got, refused)
	}
	want := []stubbmc.Req{{"", ""}, {"GET", "/redfish/v1"}}
	if err := s.WaitLog(func(l []stubbmc.Entry) bool { return stubbmc.Exactly(l, want) == nil }, failsafe); err != nil {
		t.Fatalf("each refused request is logged as far as it was read: %v", err)
	}
}

func TestServerLifecycle(t *testing.T) {
	t.Run("Log returns a copy", func(t *testing.T) {
		s, _ := start(t, mockupScript())
		exchange(t, s.Addr(), get("/redfish/v1"))
		first := s.Log()
		first[0].Headers[0].Value = "changed"
		if s.Log()[0].Headers[0].Value == "changed" {
			t.Fatal("changing a returned entry changed the stub's log")
		}
	})
	t.Run("Events returns a copy", func(t *testing.T) {
		s, _ := start(t, mockupScript())
		dial(t, s.Addr())
		first := waitEvents(t, s, "the open", sawEvent(1, stubbmc.EventOpen))
		first[0].ConnID = 99
		if s.Events()[0].ConnID == 99 {
			t.Fatal("changing a returned event changed the stub's events")
		}
	})
	t.Run("Start twice, or after Close, is refused", func(t *testing.T) {
		s, _ := start(t, mockupScript())
		if s.Start() == nil {
			t.Fatal("second Start = nil")
		}
		sc := mockupScript()
		never := stubbmc.New(sc, clock.NewDriven(epoch))
		never.Close()
		if never.Start() == nil {
			t.Fatal("Start after Close = nil")
		}
	})
	t.Run("a body cut short is logged as the bytes that arrived", func(t *testing.T) {
		s, _ := start(t, mockupScript())
		c := dial(t, s.Addr())
		send(t, c, "POST /redfish/v1 HTTP/1.1\r\nHost: stub\r\n"+auth+"\r\nContent-Length: 100\r\n\r\nabcdef")
		c.Close()
		sum := sha256.Sum256([]byte("abcdef"))
		want := hex.EncodeToString(sum[:])
		cut := func(l []stubbmc.Entry) bool { return len(l) == 1 && l[0].BodyLen == 6 && l[0].BodySHA256 == want }
		if err := s.WaitLog(cut, failsafe); err != nil {
			t.Fatalf("log = %+v, want one entry with the 6 bytes received and their hash: %v", s.Log(), err)
		}
	})
	t.Run("a script without a tree answers 404 to tree paths", func(t *testing.T) {
		sc := noTreeScript()
		t.Chdir(tree) // a missing tree must not fall back to the working directory
		s := stubbmc.New(sc, clock.NewDriven(epoch))
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		if code, _ := exchange(t, s.Addr(), get("/redfish/v1")); code != 404 {
			t.Fatalf("GET /redfish/v1 = %d, want 404", code)
		}
	})
}

func TestAuthScope(t *testing.T) {
	t.Run("a script with no auth needs no credentials", func(t *testing.T) {
		s, _ := start(t, noAuthScript())
		code, body := exchange(t, s.Addr(), request("GET", "/redfish/v1/Systems", ""))
		if code != 200 || !bytes.Equal(body, mockupFile(t, "/redfish/v1/Systems")) {
			t.Fatalf("status %d, want 200 with the resource", code)
		}
	})
}

func TestConcurrentRequests(t *testing.T) {
	// Capture and the proxy drive the stub from many connections; run under -race (unit.yml).
	s, _ := start(t, concurrentScript())
	const n = 20
	bodies := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { bodies[i], errs[i] = fetchBody(s.Addr(), get("/redfish/v1/Hit")) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	count := map[string]int{}
	for _, b := range bodies {
		count[b]++
	}
	if count["tenth"] != 1 || count["hit"] != n-1 {
		t.Fatalf("answers = %v, want one tenth and %d hit", count, n-1)
	}
	ids := map[int]bool{}
	for _, e := range s.Log() {
		ids[e.ConnID] = true
	}
	if len(s.Log()) != n || len(ids) != n {
		t.Fatalf("log has %d entries on %d connections, want %d on %d", len(s.Log()), len(ids), n, n)
	}
}

// fetchBody returns errors because t.Fatal is not allowed off the test goroutine.
func fetchBody(addr, req string) (string, error) {
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", addr, insecure)
	if err != nil {
		return "", err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(failsafe))
	if _, err := io.WriteString(c, req); err != nil {
		return "", err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

func TestClose(t *testing.T) {
	sc := mockupScript()
	s := stubbmc.New(sc, clock.NewDriven(epoch))
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	c := dial(t, s.Addr())
	// An unfinished head keeps the connection's goroutine inside ReadRequest, so only Close can end it.
	io.WriteString(c, "GET /redfish/v1 HTTP/1.1\r\nHost: stub\r\n")
	done := make(chan error, 1)
	go func() { done <- s.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(failsafe):
		t.Fatal("Close did not return with a connection open")
	}
	c.SetReadDeadline(time.Now().Add(failsafe))
	if _, err := c.Read(make([]byte, 1)); err == nil || isTimeout(err) {
		t.Fatalf("the open connection was not closed (read: %v)", err)
	}
	if nc, err := net.DialTimeout("tcp", s.Addr(), time.Second); err == nil {
		nc.Close()
		t.Fatal("the stub still accepts connections after Close")
	}
}

func walk(t *testing.T, get func(path string) []byte) map[string]bool {
	t.Helper()
	seen := map[string]bool{}
	queue := []string{"/redfish/v1"}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if seen[p] {
			continue
		}
		seen[p] = true
		var doc any
		if err := json.Unmarshal(get(p), &doc); err != nil {
			t.Fatalf("%s: body is not JSON: %v", p, err)
		}
		queue = append(queue, links(doc)...)
	}
	return seen
}

func allResources(t *testing.T) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(tree, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.Name() != "index.json" {
			return err
		}
		rel, _ := filepath.Rel(tree, filepath.Dir(path))
		p := "/redfish/v1"
		if rel != "." {
			p += "/" + filepath.ToSlash(rel)
		}
		out = append(out, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// links skips absolute URIs: the mockup links one PDU outlet on another host.
func links(doc any) []string {
	var out []string
	var visit func(any)
	visit = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) { // stable walk order, so failures repeat
				val := x[k]
				if s, ok := val.(string); ok && k == "@odata.id" {
					s, _, _ = strings.Cut(s, "#")
					if strings.HasPrefix(s, "/redfish/v1") {
						out = append(out, strings.TrimSuffix(s, "/"))
					}
					continue
				}
				visit(val)
			}
		case []any:
			for _, e := range x {
				visit(e)
			}
		}
	}
	visit(doc)
	return out
}
