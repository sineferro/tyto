// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/version"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/testkit"
)

const accountsURL = "/redfish/v1/AccountService/Accounts"

// heldPlanted says whether s holds a notation of a planted value of m but a timestamp, or of a trace secret.
func heldPlanted(t *testing.T, m fixtures.Manifest, s string) bool {
	t.Helper()
	for _, e := range m {
		if e.Class != identity.Timestamp && slices.ContainsFunc(e.Notations, func(n string) bool { return holdsFold(s, n) }) {
			return true
		}
	}
	return slices.ContainsFunc(secretForms(t), func(n string) bool { return holdsFold(s, n) })
}

// at is the value at a path of members and indexes in a decoded JSON document.
func at(t *testing.T, doc any, path ...any) any {
	t.Helper()
	for _, step := range path {
		switch s := step.(type) {
		case string:
			o, ok := doc.(map[string]any)
			if !ok {
				t.Fatalf("no member %s", s)
			}
			doc = o[s]
		case int:
			a, ok := doc.([]any)
			if !ok || s >= len(a) {
				t.Fatalf("no element %d", s)
			}
			doc = a[s]
		}
	}
	return doc
}

// redactedFrom requires got to be the redaction of the secret want.
func redactedFrom(t *testing.T, what string, got any, want any) {
	t.Helper()
	w, _ := want.(string)
	if got != redaction(len(w)) {
		t.Errorf("%s: %v, want %s", what, got, redaction(len(w)))
	}
}

// busyTrace is a hand trace of one plain-text error page that names the planted host, where no rule finds it.
func busyTrace(t *testing.T) string {
	t.Helper()
	return handTrace(t, "bmc.hand.example", []handLine{{line: trace.Line{RawPath: "/redfish/v1/Busy",
		Path: "/redfish/v1/Busy", Status: trace.Status{Code: 503}, RespHeaderList: fields("Content-Type", "text/plain")},
		resp: []byte("busy; retry " + plantedHost + "\n"), respType: "text/plain"}}, "", nil)
}

func TestTraceRules(t *testing.T) {
	in, m := tracePlanted(t, hostAuthority)
	base := t.TempDir()
	mapDir := filepath.Join(base, "map")
	// The run of the capture, the trace and the metrics in one invocation is made once, by the first case that reads
	// it, so each case stands alone. It keeps the log entries, so the trace's lines pair one for one with the input's.
	var out string
	together := func(t *testing.T) string {
		t.Helper()
		if out == "" {
			out, _ = sanitizePairIn(t, base, in, testKey, allParts, "--emit-map", mapDir, "--keep-logs")
		}
		return out
	}
	tdir := func(root string) string { return filepath.Join(root, partTrace) }
	// lines are the trace's lines before and after, which must pair one for one.
	lines := func(t *testing.T, out string) (*trace.Trace, *trace.Trace) {
		t.Helper()
		a, b := readTraced(t, tdir(in)), readTraced(t, tdir(out))
		if len(a.Lines) != len(b.Lines) {
			t.Fatalf("the output has %d lines, the input %d", len(b.Lines), len(a.Lines))
		}
		return a, b
	}

	t.Run("T-SAN-037", func(t *testing.T) {
		shared := [][2]string{{"serial", plantedSerial}, {"mac", plantedMAC}, {"name", plantedHost}, {"name", plantedBMC}}
		out := together(t)
		for _, v := range shared {
			agrees(t, m, outsOf(out, allParts...), mapDir, v[0], v[1])
		}
		sameFamilies(t, mapDir, in, out)

		carried := filepath.Join(t.TempDir(), "carried")
		capOut, _ := sanitizePair(t, in, testKey, []string{partCapture}, "--emit-map", carried)
		trOut, _ := sanitizePair(t, in, testKey, []string{partTrace}, "--map-in", carried, "--keep-logs")
		mOut, _ := sanitizePair(t, in, testKey, []string{partMetrics}, "--map-in", carried)
		outs := map[string]string{partCapture: capOut, partTrace: trOut, partMetrics: mOut}
		for _, v := range shared {
			agrees(t, m, outs, carried, v[0], v[1])
		}
		sameFamilies(t, carried, in, mOut)

		// In one invocation the mapping is one: an original the capture classes is swept from a trace that holds it
		// only where no rule finds it.
		base, hmap := t.TempDir(), filepath.Join(t.TempDir(), "map")
		hout := filepath.Join(base, "trace")
		r := runTraced(t, "--in", filepath.Join(in, partCapture), "--out", filepath.Join(base, "capture"),
			"--trace", busyTrace(t), "--trace-out", hout, "--key", keyFile(t, testKey),
			"--report", filepath.Join(base, "report.json"), "--emit-map", hmap)
		if r.code != 0 && r.code != 1 {
			t.Fatalf("exit %d (%q)", r.code, r.stderr)
		}
		want := "busy; retry " + pseudonymOf(t, hmap, "name", plantedHost) + "\n"
		if got := string(sideOf(t, hout, readTraced(t, hout).Lines[0].RespBody)); got != want {
			t.Errorf("the trace beside the capture: %q, want %q", got, want)
		}
	})

	t.Run("T-SAN-065", func(t *testing.T) {
		out := together(t)
		tin, tout := lines(t, out)
		swap := strings.NewReplacer(plantedSerial, pseudonymOf(t, mapDir, "serial", plantedSerial),
			plantedHost, pseudonymOf(t, mapDir, "name", plantedHost), plantedBMC, pseudonymOf(t, mapDir, "name", plantedBMC),
			plantedMAC, pseudonymOf(t, mapDir, "mac", plantedMAC))
		system := "/redfish/v1/Systems/" + plantedSerial
		for _, c := range []struct {
			method, target string
			req            bool
		}{
			{"PATCH", system, true},                 // a request body echoing identifiers
			{"PATCH", system, false},                // the JSON error body echoing them back
			{"GET", system + "/Oem/Missing", false}, // an HTML error body
			{"GET", system + "/Oem/Busy", false},    // a plain-text one
		} {
			i, li := tracedLine(t, tin, c.method, c.target, 1)
			lo := tout.Lines[i]
			bi, bo := li.RespBody, lo.RespBody
			if c.req {
				bi, bo = li.ReqBody, lo.ReqBody
			}
			before, after := string(sideOf(t, tdir(in), bi)), string(sideOf(t, tdir(out), bo))
			if !heldPlanted(t, m, before) {
				t.Fatalf("%s %s: the input's body holds nothing planted", c.method, c.target)
			}
			if want := swap.Replace(before); after != want {
				t.Errorf("%s %s (request %v):\n%s\nwant\n%s", c.method, c.target, c.req, after, want)
			}
		}
		// A body that holds nothing planted is left as it was.
		i, li := tracedLine(t, tin, "PATCH", "/redfish/v1/AccountService", 2)
		if a, b := sideOf(t, tdir(in), li.RespBody), sideOf(t, tdir(out), tout.Lines[i].RespBody); string(a) != string(b) {
			t.Errorf("a body with nothing planted became %q", b)
		}
		if ok, err := marker.Present(os.DirFS(tdir(out))); err != nil || !ok {
			t.Errorf("the trace's output has no marker (%v)", err)
		}
	})

	t.Run("T-SAN-200", func(t *testing.T) {
		out := together(t)
		tin, tout := lines(t, out)
		redacted := map[string]int{}
		for i, li := range tin.Lines {
			lo := tout.Lines[i]
			for _, side := range []struct {
				name     string
				was, now []trace.Field
			}{{"request", li.ReqHeaderList, lo.ReqHeaderList}, {"response", li.RespHeaderList, lo.RespHeaderList}} {
				if len(side.was) != len(side.now) {
					t.Errorf("line %d: %s headers %d, want %d", i+1, side.name, len(side.now), len(side.was))
					continue
				}
				for j, f := range side.was {
					g := side.now[j]
					v := string(f.Value)
					switch {
					case g.Name != f.Name:
						t.Errorf("line %d: %s header %d is named %q, want %q", i+1, side.name, j, g.Name, f.Name)
					case secretHeader(string(f.Name)):
						if string(g.Value) != redaction(len(v)) {
							t.Errorf("line %d: %s %s is %q, want %s", i+1, side.name, f.Name, g.Value, redaction(len(v)))
						}
						kind, _, _ := strings.Cut(v, " ")
						redacted[side.name+" "+string(f.Name)+" "+kind]++
						redacted[side.name+" "+string(f.Name)]++
					case strings.EqualFold(string(f.Name), "Content-Length"):
						// It follows its body's new length.
					case !heldPlanted(t, m, v) && g.Value != f.Value:
						t.Errorf("line %d: %s %s became %q, want it kept", i+1, side.name, f.Name, g.Value)
					}
				}
			}
		}
		for _, want := range []string{"request Authorization Basic", "request Authorization Bearer",
			"request Proxy-Authorization", "request X-Auth-Token", "request Cookie", "request X-Vendor-Token",
			"request X-Session-Id", "request X-Auth-Key", "response Set-Cookie", "response X-Auth-Token",
			"response X-Vendor-Token", "response X-Session-Id", "response X-Auth-Key"} {
			if redacted[want] == 0 {
				t.Errorf("no %s header was seen redacted", want)
			}
		}

		// Names are matched without case and by what they contain; a Basic credential's user name is collected and
		// swept from the rest of the trace.
		const lonely = "lonely-operator"
		cred := base64.StdEncoding.EncodeToString([]byte(lonely + ":hand-pw-1"))
		dir := handTrace(t, "bmc.hand.example", []handLine{{line: trace.Line{RawPath: "/redfish/v1/Systems",
			Path: "/redfish/v1/Systems", Auth: "basic", Status: trace.Status{Code: 400},
			ReqHeaderList: fields("Host", "bmc.hand.example", "Authorization", "Basic "+cred, "x-auth-token", "lower-1",
				"X-SESSION-REF", "ref-1", "X-Vendor-Cookie-Jar", "jar-1", "X-Authority-Hint", "hint-1",
				"Accept", "application/json"),
			RespHeaderList: fields("Content-Type", "text/plain", "Set-Cookie", "a=b", "X-Session-Ref", "r1")},
			resp: []byte("refused for " + lonely + "\n"), respType: "text/plain"}}, "", nil)
		r, hout := sanitizeHand(t, dir, testKey)
		if r.code != 0 && r.code != 1 {
			t.Fatalf("exit %d (%q)", r.code, r.stderr)
		}
		l := readTraced(t, hout).Lines[0]
		want := []string{"Host", "bmc.hand.example", "Authorization", redaction(len("Basic " + cred)), "x-auth-token",
			redaction(7), "X-SESSION-REF", redaction(5), "X-Vendor-Cookie-Jar", redaction(5), "X-Authority-Hint",
			redaction(6), "Accept", "application/json"}
		var got []string
		for _, f := range l.ReqHeaderList {
			got = append(got, string(f.Name), string(f.Value))
		}
		if got[1] == "bmc.hand.example" {
			t.Errorf("the Host header kept the upstream authority")
		}
		got[1] = "bmc.hand.example"
		if !slices.Equal(got, want) {
			t.Errorf("request headers %q, want %q", got, want)
		}
		// Values too weak to be swept as secrets elsewhere are still redacted where a secret header holds them.
		got = nil
		for _, f := range l.RespHeaderList {
			got = append(got, string(f.Name), string(f.Value))
		}
		want = []string{"Content-Type", "text/plain", "Set-Cookie", redaction(3), "X-Session-Ref", redaction(2)}
		if !slices.Equal(got, want) {
			t.Errorf("response headers %q, want %q", got, want)
		}
		body := string(sideOf(t, hout, l.RespBody))
		if !userForm.MatchString(strings.TrimSuffix(strings.TrimPrefix(body, "refused for "), "\n")) {
			t.Errorf("the body is %q, want the user name's account pseudonym in its place", body)
		}
		for name, data := range files(t, hout) {
			if holdsFold(string(data), lonely) || holdsFold(string(data), "hand-pw-1") {
				t.Errorf("%s holds the Basic credential's user name or password", name)
			}
		}
	})

	t.Run("T-SAN-201", func(t *testing.T) {
		out := together(t)
		tin, tout := lines(t, out)
		account := pseudonymOf(t, mapDir, "account", fixtures.TraceAccount)
		if !userForm.MatchString(account) {
			t.Errorf("the account's pseudonym is %q", account)
		}
		req := func(method, target string, nth int) (before, after any) {
			t.Helper()
			i, li := tracedLine(t, tin, method, target, nth)
			var a, b any
			if err := json.Unmarshal(sideOf(t, tdir(in), li.ReqBody), &a); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(sideOf(t, tdir(out), tout.Lines[i].ReqBody), &b); err != nil {
				t.Fatalf("%s %s: the request body is no longer JSON: %v", method, target, err)
			}
			return a, b
		}
		for nth := 1; nth <= 2; nth++ {
			a, b := req("POST", sessionsURL, nth)
			redactedFrom(t, "a session create's Password", at(t, b, "Password"), at(t, a, "Password"))
			if at(t, b, "UserName") != account {
				t.Errorf("a session create's UserName is %v, want %s", at(t, b, "UserName"), account)
			}
		}
		a, b := req("POST", accountsURL, 1)
		redactedFrom(t, "an account create's Password", at(t, b, "Password"), at(t, a, "Password"))
		if at(t, b, "UserName") != account || at(t, b, "RoleId") != "Operator" || at(t, b, "Enabled") != true {
			t.Errorf("an account create is %v; want the account pseudonym, RoleId and Enabled kept", b)
		}
		a, b = req("PATCH", accountsURL+"/1", 1)
		redactedFrom(t, "an account patch's Password", at(t, b, "Password"), at(t, a, "Password"))
		a, b = req("PATCH", "/redfish/v1/AccountService", 1)
		redactedFrom(t, "the account service's LDAP Password", at(t, b, "LDAP", "Authentication", "Password"),
			at(t, a, "LDAP", "Authentication", "Password"))
		if at(t, b, "AccountLockoutThreshold") != 5.0 {
			t.Errorf("AccountLockoutThreshold is %v, want it kept", at(t, b, "AccountLockoutThreshold"))
		}
		a, b = req("POST", "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate", 1)
		redactedFrom(t, "SimpleUpdate's Password", at(t, b, "Password"), at(t, a, "Password"))
		a, b = req("POST", "/redfish/v1/Systems/"+plantedSerial+"/VirtualMedia/CD1/Actions/VirtualMedia.InsertMedia", 1)
		redactedFrom(t, "InsertMedia's Password", at(t, b, "Password"), at(t, a, "Password"))
		if at(t, b, "Inserted") != true {
			t.Errorf("InsertMedia's Inserted is %v, want it kept", at(t, b, "Inserted"))
		}
		// A body that is not JSON, to the account service, is blanked whole; its line's Content-Type stays.
		i, li := tracedLine(t, tin, "PATCH", "/redfish/v1/AccountService", 2)
		lo := tout.Lines[i]
		before := sideOf(t, tdir(in), li.ReqBody)
		if got := string(sideOf(t, tdir(out), lo.ReqBody)); got != redaction(len(before)) {
			t.Errorf("the form body is %q, want %s", got, redaction(len(before)))
		}
		if lo.ReqHeaders.ContentType != li.ReqHeaders.ContentType {
			t.Errorf("its Content-Type became %q", lo.ReqHeaders.ContentType)
		}
		// Properties that name no credential take the ordinary passes.
		_, b = req("PATCH", "/redfish/v1/Systems/"+plantedSerial, 1)
		if at(t, b, "AssetTag") != pseudonymOf(t, mapDir, "serial", plantedSerial) ||
			at(t, b, "HostName") != pseudonymOf(t, mapDir, "name", plantedHost) {
			t.Errorf("the system patch is %v; want its serial and host name pseudonymised, not blanked", b)
		}

		// Anywhere, a property whose name holds Password, Secret, Token or Key is blanked; a body that is not JSON
		// is blanked whole only on the two services.
		oem := `{"SecretAnswer": "sa-1", "ApiKey": "ak-1", "RefreshToken": "rt-1", "Name": "keep-me", ` +
			`"Nested": {"PassPhrasePassword": "pp-1"}}`
		dir := handTrace(t, "bmc.hand.example", []handLine{
			{line: trace.Line{Method: "POST", RawPath: "/redfish/v1/Systems/1/Actions/Oem.Thing",
				Path: "/redfish/v1/Systems/1/Actions/Oem.Thing"}, req: []byte(oem), reqType: "application/json"},
			{line: trace.Line{Method: "POST", RawPath: "/redfish/v1/Systems/1/Actions/Oem.Note",
				Path: "/redfish/v1/Systems/1/Actions/Oem.Note"}, req: []byte("note to keep\n"), reqType: "text/plain"},
			{line: trace.Line{Method: "POST", RawPath: sessionsURL, Path: sessionsURL},
				req: []byte("user=x&pass=y"), reqType: "text/plain"},
		}, "", nil)
		r, hout := sanitizeHand(t, dir, testKey)
		if r.code != 0 && r.code != 1 {
			t.Fatalf("exit %d (%q)", r.code, r.stderr)
		}
		hl := readTraced(t, hout).Lines
		doc := jsonOf(t, sideOf(t, hout, hl[0].ReqBody))
		for k, was := range map[string]string{"SecretAnswer": "sa-1", "ApiKey": "ak-1", "RefreshToken": "rt-1"} {
			redactedFrom(t, k, doc[k], was)
		}
		redactedFrom(t, "PassPhrasePassword", at(t, doc, "Nested", "PassPhrasePassword"), "pp-1")
		if doc["Name"] != "keep-me" {
			t.Errorf("Name is %v, want it kept", doc["Name"])
		}
		if got := string(sideOf(t, hout, hl[1].ReqBody)); got != "note to keep\n" {
			t.Errorf("a text body off the two services became %q", got)
		}
		if got := string(sideOf(t, hout, hl[2].ReqBody)); got != redaction(len("user=x&pass=y")) {
			t.Errorf("a text body to the session service became %q", got)
		}
	})

	t.Run("T-SAN-202", func(t *testing.T) {
		out := together(t)
		tin, tout := lines(t, out)
		forms := secretForms(t)
		search := files(t, tdir(out))
		search["(report)"] = readFile(t, filepath.Join(out, "report.json"))
		search["(map)"] = readFile(t, filepath.Join(mapDir, identityMapFile))
		for name, data := range search {
			for _, s := range texts(data) {
				for _, f := range forms {
					if holdsFold(s, f) {
						t.Errorf("%s holds the secret form %q", name, f)
					}
				}
			}
		}
		i, _ := tracedLine(t, tin, "POST", accountsURL, 1)
		doc := jsonOf(t, sideOf(t, tdir(out), tout.Lines[i].RespBody))
		info := at(t, doc, "error", "@Message.ExtendedInfo", 0)
		args, _ := at(t, info, "MessageArgs").([]any)
		if len(args) != 2 || !strings.HasPrefix(args[0].(string), "<redacted:") || args[1] != "Password" {
			t.Errorf("MessageArgs are %v, want the password blanked and Password kept", args)
		}
		msg, _ := at(t, doc, "error", "message").(string)
		if !strings.HasPrefix(msg, "The value '<redacted:") || !strings.HasSuffix(msg, "' for Password is not valid.") {
			t.Errorf("message is %q, want the password blanked in it and its words kept", msg)
		}
		if m, _ := at(t, info, "Message").(string); !strings.HasPrefix(m, "Rejected <redacted:") ||
			strings.Count(m, "<redacted:") != 2 {
			t.Errorf("Message is %q, want its escaped and base64 passwords blanked", m)
		}
		i, _ = tracedLine(t, tin, "POST", "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate", 1)
		text := string(sideOf(t, tdir(out), tout.Lines[i].RespBody))
		if !strings.HasPrefix(text, "image fetch refused for ") || !strings.Contains(text, "with password <redacted:") {
			t.Errorf("the plain-text refusal is %q, want the password blanked in it", text)
		}
		// The first GET of the session is the client's read of the collection's member; the second is answered with the note.
		i, _ = tracedLine(t, tin, "GET", sessionsURL+"/"+fixtures.TraceSession, 2)
		note := slices.IndexFunc(tout.Lines[i].RespHeaderList, func(f trace.Field) bool { return f.Name == "X-Request-Note" })
		if note < 0 || !strings.HasPrefix(string(tout.Lines[i].RespHeaderList[note].Value), "issued <redacted:") {
			t.Errorf("the token in a header that names no secret was not blanked")
		}
		i, _ = tracedLine(t, tin, "GET", "/redfish/v1/Systems", 2)
		if q := string(tout.Lines[i].RawQuery); !strings.Contains(q, "&sig=") || !strings.Contains(q, "$filter=") {
			t.Errorf("the query is %q, want its names kept", q)
		}

		// A secret collected from a body is blanked wherever it is echoed, in each of its forms.
		const echoed = `hand@"secret9`
		ef, _ := identity.Notations(identity.Secret, echoed)
		dir := handTrace(t, "bmc.hand.example", []handLine{
			{line: trace.Line{Method: "POST", RawPath: accountsURL, Path: accountsURL},
				req: []byte(`{"Password": "` + ef[1] + `"}`), reqType: "application/json"},
			{line: trace.Line{RawPath: "/redfish/v1/Echo", Path: "/redfish/v1/Echo", RawQuery: trace.Text("q=" + ef[2]),
				Status: trace.Status{Code: 400}, RespHeaderList: fields("X-Echo", ef[0], "Content-Type", "text/plain")},
				resp: []byte("echo " + ef[1] + " and " + ef[3] + "\n"), respType: "text/plain"},
		}, "", nil)
		r, hout := sanitizeHand(t, dir, testKey)
		if r.code != 0 && r.code != 1 {
			t.Fatalf("exit %d (%q)", r.code, r.stderr)
		}
		for name, data := range files(t, hout) {
			for _, s := range texts(data) {
				for _, f := range ef {
					if strings.Contains(s, f) {
						t.Errorf("%s holds the echoed secret as %q", name, f)
					}
				}
			}
		}
		if body := string(sideOf(t, hout, readTraced(t, hout).Lines[1].RespBody)); !strings.HasPrefix(body, "echo <redacted:") {
			t.Errorf("the echo is %q, want its words kept", body)
		}
	})

	t.Run("T-SAN-203", func(t *testing.T) {
		out := together(t)
		tin, tout := lines(t, out)
		p := pseudonymOf(t, mapDir, "session", fixtures.TraceSession)
		bmc := pseudonymOf(t, mapDir, "name", plantedBMC)
		member := sessionsURL + "/" + p
		location := func(l trace.Line) string {
			for _, f := range l.RespHeaderList {
				if f.Name == "Location" {
					return string(f.Value)
				}
			}
			return ""
		}
		i, _ := tracedLine(t, tin, "POST", sessionsURL, 1)
		if got := location(tout.Lines[i]); got != member {
			t.Errorf("the path-form Location is %q, want %q", got, member)
		}
		j, _ := tracedLine(t, tin, "POST", sessionsURL, 2)
		if got := location(tout.Lines[j]); got != "https://"+bmc+":443"+member {
			t.Errorf("the absolute Location is %q, want %q", got, "https://"+bmc+":443"+member)
		}
		for _, k := range []int{i, j} {
			doc := jsonOf(t, sideOf(t, tdir(out), tout.Lines[k].RespBody))
			if doc["Id"] != p || doc["@odata.id"] != member {
				t.Errorf("a create's body names %v at %v, want %s at %s", doc["Id"], doc["@odata.id"], p, member)
			}
		}
		g, gl := tracedLine(t, tin, "GET", sessionsURL+"/"+fixtures.TraceSession, 1)
		d, dl := tracedLine(t, tin, "DELETE", sessionsURL+"/"+fixtures.TraceSession, 1)
		if string(tout.Lines[g].RawPath) != member || string(tout.Lines[d].RawPath) != location(tout.Lines[i]) {
			t.Errorf("GET %s and DELETE %s, want both at %s, as the create's Location", tout.Lines[g].RawPath,
				tout.Lines[d].RawPath, member)
		}
		if tout.Lines[g].Path != gl.Path || tout.Lines[d].Path != dl.Path {
			t.Errorf("the templated paths became %s and %s, want %s and %s", tout.Lines[g].Path, tout.Lines[d].Path,
				gl.Path, dl.Path)
		}
		logins := 0
		for k, l := range tin.Lines {
			if l.RespBody == nil || l.RespBody.File == "" ||
				!strings.Contains(string(sideOf(t, tdir(in), l.RespBody)), "Login session "+fixtures.TraceSession) {
				continue
			}
			logins++
			if body := string(sideOf(t, tdir(out), tout.Lines[k].RespBody)); !strings.Contains(body, "Login session "+p) {
				t.Errorf("the login event reads %.120q, want the session's pseudonym in it", body)
			}
		}
		if logins == 0 {
			t.Error("the trace holds no login event")
		}
		agrees(t, m, outsOf(out, partCapture, partTrace), mapDir, "session", fixtures.TraceSession)
		// The token, the builder's and the plant's, is gone from every file.
		var tokens []string
		for _, l := range tin.Lines {
			for _, f := range l.RespHeaderList {
				if f.Name == "X-Auth-Token" {
					tokens = append(tokens, string(f.Value))
				}
			}
		}
		for name, data := range files(t, tdir(out)) {
			for _, tok := range tokens {
				if strings.Contains(string(data), tok) {
					t.Errorf("%s holds a session token", name)
				}
			}
		}

		// A trace alone collects the sessions it creates: the create, its read and its logout still pair.
		const id = "HandSess0042"
		member = sessionsURL + "/" + id
		dir := handTrace(t, "bmc.hand.example", []handLine{
			{line: trace.Line{Method: "POST", RawPath: sessionsURL, Path: sessionsURL, Status: trace.Status{Code: 201},
				RespHeaderList: fields("Location", member, "Content-Type", "application/json")},
				resp: []byte(`{"Id": "` + id + `"}`), respType: "application/json"},
			{line: trace.Line{RawPath: trace.Text(member), Path: sessionsURL + "/{id1}"}},
			{line: trace.Line{Method: "DELETE", RawPath: trace.Text(member), Path: sessionsURL + "/{id1}"}},
		}, "", nil)
		r, hout := sanitizeHand(t, dir, testKey)
		if r.code != 0 && r.code != 1 {
			t.Fatalf("exit %d (%q)", r.code, r.stderr)
		}
		hl := readTraced(t, hout).Lines
		loc := location(hl[0])
		pseudo := strings.TrimPrefix(loc, sessionsURL+"/")
		if pseudo == loc || pseudo == id || string(hl[1].RawPath) != loc || string(hl[2].RawPath) != loc ||
			jsonOf(t, sideOf(t, hout, hl[0].RespBody))["Id"] != pseudo {
			t.Errorf("Location %s, GET %s, DELETE %s; want one pseudonym of the session in each and in the body", loc,
				hl[1].RawPath, hl[2].RawPath)
		}
		for name, data := range files(t, hout) {
			if strings.Contains(string(data), id) {
				t.Errorf("%s holds the session's ID", name)
			}
		}
	})

	t.Run("T-SAN-204", func(t *testing.T) {
		out := together(t)
		tin, tout := lines(t, out)
		serial := pseudonymOf(t, mapDir, "serial", plantedSerial)
		system := "/redfish/v1/Systems/" + plantedSerial
		i, _ := tracedLine(t, tin, "GET", system, 1)
		if got := string(tout.Lines[i].RawPath); got != "/redfish/v1/Systems/"+serial {
			t.Errorf("rawPath %s, want the serial's pseudonym in it", got)
		}
		i, li := tracedLine(t, tin, "GET", "/redfish/v1/Systems", 2)
		lo := tout.Lines[i]
		// No parameter of this query is one whose value the proxy records, so every value is redacted.
		var want []string
		for _, part := range strings.Split(string(li.RawQuery), "&") {
			name, v, _ := strings.Cut(part, "=")
			want = append(want, name+"="+redaction(len(v)))
		}
		if wantQuery := strings.Join(want, "&"); string(lo.RawQuery) != wantQuery {
			t.Errorf("rawQuery %q, want %q", lo.RawQuery, wantQuery)
		}
		if a, b := jsonText(t, li.Query), jsonText(t, lo.Query); a != b {
			t.Errorf("the query list became %s, want %s", b, a)
		}
		templated, held := 0, 0
		for k, l := range tin.Lines {
			o := tout.Lines[k]
			if want := trace.Text(strings.ReplaceAll(string(l.Path), plantedSerial, serial)); o.Path != want {
				t.Errorf("line %d: path %s, want %s", k+1, o.Path, want)
			}
			want := trace.Text(strings.ReplaceAll(string(l.RespHeaders.Location), plantedSerial, serial))
			if o.RespHeaders.Location != want {
				t.Errorf("line %d: the templated Location %s, want %s", k+1, o.RespHeaders.Location, want)
			}
			if strings.Contains(string(l.Path), "{id") {
				templated++
			}
			if strings.Contains(string(l.Path), plantedSerial) {
				held++
			}
		}
		if templated == 0 || held == 0 {
			t.Errorf("%d paths templated, %d holding the serial; want some of each", templated, held)
		}
		// Each body's line follows its new bytes: its length, the bytes counted, and a Content-Length that gave them.
		resized := 0
		for k, l := range tin.Lines {
			o := tout.Lines[k]
			for _, s := range []struct {
				name           string
				was, now       *trace.Body
				wasN, nowN     int64
				wasHdr, nowHdr []trace.Field
			}{{"request", l.ReqBody, o.ReqBody, l.ReqBytes, o.ReqBytes, l.ReqHeaderList, o.ReqHeaderList},
				{"response", l.RespBody, o.RespBody, l.RespBytes, o.RespBytes, l.RespHeaderList, o.RespHeaderList}} {
				if s.was == nil || s.was.File == "" {
					continue
				}
				delta := s.now.Len - s.was.Len
				if delta != 0 {
					resized++
				}
				if s.nowN-s.wasN != delta {
					t.Errorf("line %d: %s bytes %d, want %d", k+1, s.name, s.nowN, s.wasN+delta)
				}
				for h, f := range s.wasHdr {
					length := strings.EqualFold(string(f.Name), "Content-Length")
					if length && string(f.Value) == strconv.FormatInt(s.was.Len, 10) &&
						string(s.nowHdr[h].Value) != strconv.FormatInt(s.now.Len, 10) {
						t.Errorf("line %d: %s Content-Length %s, want %d", k+1, s.name, s.nowHdr[h].Value, s.now.Len)
					}
				}
			}
		}
		if resized == 0 {
			t.Error("no body changed length")
		}
		// The upstream authority, as a host name and as an address, is swept from the header, the Host headers,
		// an absolute Location and an error body.
		ipIn, _ := tracePlanted(t, ipAuthority)
		ipMap := filepath.Join(t.TempDir(), "map")
		ipOut, _ := sanitizePair(t, ipIn, testKey, allParts, "--emit-map", ipMap, "--keep-logs")
		for _, c := range []struct{ in, out, host, pseudonym string }{
			{in, out, plantedBMC, pseudonymOf(t, mapDir, "name", plantedBMC)},
			{ipIn, ipOut, plantedIP, pseudonymOf(t, ipMap, "ip", plantedIP)},
		} {
			ti, to := readTraced(t, tdir(c.in)), readTraced(t, tdir(c.out))
			if to.Header.Upstream != c.pseudonym+":443" {
				t.Errorf("%s: the header's upstream is %q, want %q", c.host, to.Header.Upstream, c.pseudonym+":443")
			}
			for k, l := range ti.Lines {
				for h, f := range l.ReqHeaderList {
					if f.Name == "Host" && string(to.Lines[k].ReqHeaderList[h].Value) != c.pseudonym+":443" {
						t.Errorf("%s: line %d Host %q", c.host, k+1, to.Lines[k].ReqHeaderList[h].Value)
					}
				}
			}
			j, _ := tracedLine(t, ti, "POST", sessionsURL, 2)
			loc := slices.IndexFunc(to.Lines[j].RespHeaderList, func(f trace.Field) bool { return f.Name == "Location" })
			if loc < 0 || !strings.HasPrefix(string(to.Lines[j].RespHeaderList[loc].Value), "https://"+c.pseudonym+":443/") {
				t.Errorf("%s: the absolute Location does not name the pseudonym", c.host)
			}
			j, _ = tracedLine(t, ti, "GET", system+"/Oem/Missing", 1)
			body := string(sideOf(t, tdir(c.out), to.Lines[j].RespBody))
			if !strings.Contains(body, "behind "+c.pseudonym+":443") {
				t.Errorf("%s: the error body reads %q", c.host, body)
			}
			for name, data := range files(t, tdir(c.out)) {
				if holdsFold(string(data), c.host) {
					t.Errorf("%s: %s still holds it", c.host, name)
				}
			}
		}
	})

	t.Run("T-SAN-206", func(t *testing.T) {
		out := together(t)
		requireAllFound(t, m, in)
		// Member names are kept as they are, and reported where they keep an original.
		all := map[string][]byte{}
		for _, part := range append(slices.Clone(allParts), "report.json") {
			from := files(t, filepath.Join(out, part))
			if part == partMetrics || part == "report.json" {
				from = map[string][]byte{"": readFile(t, filepath.Join(out, part))}
			}
			for name, data := range withoutNames(t, from) {
				all[part+"/"+name] = data
				all["(name) "+part+"/"+name] = []byte(name)
			}
		}
		for v, where := range found(t, m, all) {
			t.Errorf("%.40q is in %v", v, where)
		}
	})

	t.Run("T-SAN-207", func(t *testing.T) {
		carried := filepath.Join(t.TempDir(), "map")
		capOut, _ := sanitizePair(t, in, testKey, []string{partCapture}, "--emit-map", carried)
		if info, err := os.Lstat(carried); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Fatalf("the map directory is missing or not 0700: %v", err)
		}
		names := files(t, carried)
		if len(names) != 2 || names[marker.Name] == nil || names[identityMapFile] == nil {
			t.Errorf("the map directory holds %d files, want the marker and the map", len(names))
		}
		for name := range names {
			if info, err := os.Lstat(filepath.Join(carried, name)); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("%s is not 0600: %v", name, err)
			}
		}
		h, _ := identityMapOf(t, carried)
		if h.IdentityMap != 1 || h.KeyID != wantKeyID(testKey) || h.Sanitizer != version.String() {
			t.Errorf("the header is %+v; want version 1, keyId %s, sanitizer %s", h, wantKeyID(testKey), version.String())
		}
		if c, err := time.Parse(time.RFC3339, h.Created); err != nil || !strings.HasSuffix(h.Created, "Z") || c.IsZero() {
			t.Errorf("created %q is not a UTC time (%v)", h.Created, err)
		}
		for _, f := range secretForms(t) {
			if holdsFold(string(names[identityMapFile]), f) {
				t.Errorf("the map holds a secret")
			}
		}

		trOut, _ := sanitizePair(t, in, testKey, []string{partTrace}, "--map-in", carried, "--keep-logs")
		outs := map[string]string{partCapture: capOut, partTrace: trOut}
		for _, v := range [][2]string{{"serial", plantedSerial}, {"account", fixtures.TraceAccount}, {"ip", plantedIP},
			{"name", plantedBMC}, {"name", plantedHost}, {"session", fixtures.TraceSession}} {
			agrees(t, m, outs, carried, v[0], v[1])
		}
		// A capture's original that the trace holds only where no rule finds it is swept with the carried map, and
		// only with it.
		dir := busyTrace(t)
		r, hout := sanitizeHand(t, dir, testKey, "--map-in", carried)
		if r.code != 0 && r.code != 1 {
			t.Fatalf("exit %d (%q)", r.code, r.stderr)
		}
		want := "busy; retry " + pseudonymOf(t, carried, "name", plantedHost) + "\n"
		if got := string(sideOf(t, hout, readTraced(t, hout).Lines[0].RespBody)); got != want {
			t.Errorf("with the map: %q, want %q", got, want)
		}
		r, hout = sanitizeHand(t, dir, testKey)
		if r.code != 0 && r.code != 1 {
			t.Fatalf("exit %d (%q)", r.code, r.stderr)
		}
		if got := string(sideOf(t, hout, readTraced(t, hout).Lines[0].RespBody)); got != "busy; retry "+plantedHost+"\n" {
			t.Errorf("without the map: %q; the run had nothing to sweep it with", got)
		}

		parent := t.TempDir()
		r = runTraced(t, "--trace", filepath.Join(in, partTrace), "--trace-out", filepath.Join(parent, "trace"),
			"--key", keyFile(t, otherKey), "--map-in", carried, "--report", filepath.Join(parent, "report.json"))
		if r.code != 2 {
			t.Errorf("another key: exit %d, want 2", r.code)
		}
		for _, p := range []string{"trace", "report.json"} {
			if _, err := os.Lstat(filepath.Join(parent, p)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("another key: %s was written (%v)", p, err)
			}
		}
	})
}

// stampOf is the sanitized member of the trace's first line at dir, raw; nil when it has none.
func stampOf(t *testing.T, dir string) (stamp json.RawMessage, first string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, trace.File))
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ = strings.Cut(string(data), "\n")
	var h map[string]json.RawMessage
	if err := json.Unmarshal([]byte(first), &h); err != nil {
		t.Fatal(err)
	}
	return h["sanitized"], first
}

// recordVerify runs tyto record verify with args and returns its exit code.
func recordVerify(t *testing.T, args ...string) int {
	t.Helper()
	var stdout, stderr bytes.Buffer
	set, rest, err := cli.Parse(record.VerifyFlags, args)
	testkit.Must(t, err)
	return exit.Code(record.Verify(record.Env{Stdout: &stdout, Stderr: &stderr}, set, rest))
}

func hasMarker(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, marker.Name))
	return err == nil && info.Mode().IsRegular()
}

// keptTrace is a hand trace whose answer keeps its upstream's host as a member name, a kept finding alone.
func keptTrace(t *testing.T) string {
	t.Helper()
	return handTrace(t, "bmc.hand.example", []handLine{{line: trace.Line{RawPath: "/redfish/v1", Path: "/redfish/v1",
		RespHeaderList: fields("Content-Type", "application/json")}, resp: []byte(`{"Oem":{"bmc.hand.example":{"A":1}}}`),
		respType: "application/json"}}, "", nil)
}

// stampedInput is the plain trace with a stamp of another run on its header.
func stampedInput(t *testing.T) string {
	t.Helper()
	dir := plainTrace(t)
	p := filepath.Join(dir, trace.File)
	data := readFile(t, p)
	first, rest, _ := strings.Cut(string(data), "\n")
	h := strings.Repeat("0123456789abcdef", 4)
	first = strings.TrimSuffix(first, "}") + `,"sanitized":{"sanitizer":"tyto sanitize 0.0.1","rules":[],"output":"` + h +
		`","report":"` + h + `"}}`
	if err := os.WriteFile(p, []byte(first+"\n"+rest), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestTraceStamp(t *testing.T) {
	t.Run("T-SAN-205", func(t *testing.T) {
		deny := writeTemp(t, "deny.txt", "plain\n")
		t.Run("a trace that comes out clean keeps the marker and is stamped; record verify exits 0 and removes it",
			func(t *testing.T) {
				// The planted trace holds what no rule of a trace alone removes; a plain one comes out clean.
				r, tout := sanitizeHand(t, plainTrace(t), testKey)
				if r.code != 0 || !hasMarker(tout) {
					t.Fatalf("sanitize exited %d (%q), marker %v; want a clean run and the marker", r.code, r.stderr,
						hasMarker(tout))
				}
				if raw, first := stampOf(t, tout); raw == nil {
					t.Fatalf("the header %s holds no stamp", first)
				}
				if code := recordVerify(t, tout); code != 0 || hasMarker(tout) {
					t.Errorf("record verify exited %d, marker %v; want 0 and the marker gone", code, hasMarker(tout))
				}
			})
		t.Run("one with an unwaived finding is not stamped; record verify exits 1 and the marker stays", func(t *testing.T) {
			r, out := sanitizeHand(t, plainTrace(t), testKey, "--denylist", deny)
			if r.code != 1 {
				t.Fatalf("sanitize exited %d, want 1 for the denied word", r.code)
			}
			if code := recordVerify(t, "--denylist", deny, out); code != 1 || !hasMarker(out) {
				t.Errorf("record verify exited %d, marker %v; want 1 and the marker", code, hasMarker(out))
			}
		})
		t.Run("one that exits 1 on a kept finding alone is not stamped; record verify, which cannot see it, keeps the marker",
			func(t *testing.T) {
				r, out := sanitizeHand(t, keptTrace(t), testKey)
				if r.code != 1 {
					t.Fatalf("sanitize exited %d, want 1 for the kept name", r.code)
				}
				if code := recordVerify(t, out); (code != 0 && code != 1) || !hasMarker(out) {
					t.Errorf("record verify exited %d, marker %v; want the marker kept", code, hasMarker(out))
				}
			})
		paired := func(t *testing.T, extra ...string) (ran, string) {
			t.Helper()
			in, _ := slimBuild(t)
			parent := t.TempDir()
			tout := filepath.Join(parent, "trace")
			r := runTraced(t, append([]string{"--in", in, "--out", filepath.Join(parent, "capture"), "--trace", plainTrace(t),
				"--trace-out", tout, "--key", keyFile(t, testKey), "--report", filepath.Join(parent, "report.json"),
				"--waivers", slimWaivers(t)}, extra...)...)
			return r, tout
		}
		t.Run("paired with a capture and clean: stamped; record verify exits 0 and removes the marker", func(t *testing.T) {
			r, tout := paired(t)
			if r.code != 0 {
				t.Fatalf("sanitize exited %d (%q), want 0", r.code, r.stderr)
			}
			if code := recordVerify(t, tout); code != 0 || hasMarker(tout) {
				t.Errorf("record verify exited %d, marker %v; want 0 and the marker gone", code, hasMarker(tout))
			}
		})
		t.Run("paired with a capture and a finding in the trace: not stamped; record verify exits 1, the marker kept",
			func(t *testing.T) {
				r, tout := paired(t, "--denylist", deny)
				if r.code != 1 {
					t.Fatalf("sanitize exited %d, want 1", r.code)
				}
				if code := recordVerify(t, "--denylist", deny, tout); code != 1 || !hasMarker(tout) {
					t.Errorf("record verify exited %d, marker %v; want 1 and the marker", code, hasMarker(tout))
				}
			})
	})
}

// A stamp on the input is never carried: a run that exits 1 writes none, and one that exits 0 writes its own.
func TestTraceStampedInput(t *testing.T) {
	r, _ := sanitizeHand(t, stampedInput(t), testKey, "--denylist", writeTemp(t, "deny.txt", "plain\n"))
	if r.code != 1 {
		t.Errorf("with a finding: exit %d, want 1", r.code)
	}
	if r, _ := sanitizeHand(t, stampedInput(t), testKey); r.code != 0 {
		t.Errorf("clean: exit %d, want 0", r.code)
	}
}

func TestTraceCredentials(t *testing.T) {
	t.Run("T-SAN-282", func(t *testing.T) {
		const url = "/redfish/v1/Managers/1"
		t.Run("an answer's credential no rule classes fails the run and record verify, its value shown nowhere",
			func(t *testing.T) {
				const value = "rvPlanted41"
				dir := handTrace(t, handHost, []handLine{get(url, 200, jsonType, `{"Oem": {"Rv": {"BmcPwd": "`+value+`"}}}`)},
					"", nil)
				r, tout := sanitizeHand(t, dir, testKey)
				if r.code != 1 {
					t.Fatalf("sanitize exited %d, want 1 (%q)", r.code, r.stderr)
				}
				if raw, _ := stampOf(t, tout); raw != nil {
					t.Error("the trace was stamped")
				}
				report := readFile(t, filepath.Join(filepath.Dir(tout), "report.json"))
				if strings.Contains(string(report)+r.stdout+r.stderr, value) {
					t.Error("the report or the run shows the value")
				}
				if code := recordVerify(t, tout); code != 1 {
					t.Errorf("record verify exited %d, want 1", code)
				}
			})
		t.Run("one a rule replaces or keeps stands as the rule says, and the trace comes out clean", func(t *testing.T) {
			dir := handTrace(t, handHost, []handLine{get(url, 200, jsonType,
				`{"Oem": {"Rv": {"AdminPassword": "rvPlanted42", "TokenVersion": "1.2.3"}}}`)}, "", nil)
			r, tout := sanitizeHand(t, dir, testKey)
			if r.code != 0 {
				t.Fatalf("sanitize exited %d, want 0 (%q)", r.code, r.stderr)
			}
			if code := recordVerify(t, tout); code != 0 {
				t.Errorf("record verify exited %d, want 0", code)
			}
		})
	})
}
