// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"fmt"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
)

func TestLinks(t *testing.T) {
	t.Run("T-CAP-040", func(t *testing.T) {
		body := `{
  "@odata.id": "\/redfish\/v1\/Chassis\/1",
  "@odata.context": "/redfish/v1/$metadata#Chassis.Chassis",
  "Power": {"@odata.id": "/redfish/v1/Chassis/1/Power"},
  "Links": {"ManagedBy": [{"@odata.id": "/redfish/v1/Managers/1"}, {"@odata.id": "/redfish/v1/Managers/1"}]},
  "a/b~c": {"@odata.id": "/redfish/v1/Odd"},
  "Members@odata.nextLink": "/redfish/v1/Chassis/1/Sensors?$skip=2",
  "Nested": {"@odata.nextLink": "/redfish/v1/Next", "Location": [{"Uri": "/redfish/v1/NotTopLevel"}]},
  "Actions": {"#Chassis.Reset": {"target": "/redfish/v1/Chassis/1/Actions/Chassis.Reset",
    "@Redfish.ActionInfo": "/redfish/v1/Chassis/1/ResetActionInfo"},
    "Oem": {"#Oem.Dump": {"target": "/redfish/v1/Chassis/1/Actions/Oem/Oem.Dump"}}},
  "Location": [{"Language": "en", "Uri": "/redfish/v1/Registries/Base/Base.json", "PublicationUri": "https://www.dmtf.org/x.json",
    "Deeper": {"Uri": "/redfish/v1/NotDirect"}}],
  "Other": {"Uri": "/redfish/v1/NotARegistry", "target": "/not/an/action", "Name": "/redfish/v1/NotALink"},
  "Links": {"Oem": {"Actions": {"#Oem.Deep": {"target": "/redfish/v1/Oem/Deep"}}}},
  "EventService": {"ServerSentEventUri": "/redfish/v1/EventService/SSE"},
  "Update": {"HttpPushUri": "/FWUpdate", "MultipartHttpPushUri": "/redfish/v1/UpdateService/upload"},
  "Entry": {"AdditionalDataURI": "/redfish/v1/LogServices/Dump/Entries/1/attachment"},
  "Media": {"Image": "/redfish/v1/UpdateService/LocalImageStore/49", "ImageName": "/not/a/link", "Images": "/not/a/link"},
  "Console": {"ConsoleURI": "/redfish/v1/Systems/1/Console", "SupportUrl": "/redfish/v1/Support", "DocURL": "//docs.example/x",
    "TargetUri": "/redfish/v1/Target", "SupportsOneTimeURL": true, "uri": "/not/a/link", "url": "/not/a/link", "URIs": "/no"},
  "Empty": {"@odata.id": ""},
  "Odd": {"@odata.id": 7, "Image": null, "HttpPushUri": ["/not/a/string"]},
  "Huge": 1e400
}`
		want := []redfish.Link{
			{Pointer: "/@odata.id", Raw: "/redfish/v1/Chassis/1"},
			{Pointer: "/Power/@odata.id", Raw: "/redfish/v1/Chassis/1/Power"},
			{Pointer: "/Links/ManagedBy/0/@odata.id", Raw: "/redfish/v1/Managers/1"},
			{Pointer: "/Links/ManagedBy/1/@odata.id", Raw: "/redfish/v1/Managers/1"},
			{Pointer: "/a~1b~0c/@odata.id", Raw: "/redfish/v1/Odd"},
			{Pointer: "/Members@odata.nextLink", Raw: "/redfish/v1/Chassis/1/Sensors?$skip=2"},
			{Pointer: "/Nested/@odata.nextLink", Raw: "/redfish/v1/Next"},
			{Pointer: "/Nested/Location/0/Uri", Raw: "/redfish/v1/NotTopLevel", Rule: "uri"},
			{Pointer: "/Actions/#Chassis.Reset/target", Raw: "/redfish/v1/Chassis/1/Actions/Chassis.Reset", Rule: "action"},
			{Pointer: "/Actions/#Chassis.Reset/@Redfish.ActionInfo", Raw: "/redfish/v1/Chassis/1/ResetActionInfo"},
			{Pointer: "/Actions/Oem/#Oem.Dump/target", Raw: "/redfish/v1/Chassis/1/Actions/Oem/Oem.Dump", Rule: "action"},
			{Pointer: "/Location/0/Uri", Raw: "/redfish/v1/Registries/Base/Base.json"},
			{Pointer: "/Location/0/PublicationUri", Raw: "https://www.dmtf.org/x.json", Rule: "uri"},
			{Pointer: "/Location/0/Deeper/Uri", Raw: "/redfish/v1/NotDirect", Rule: "uri"},
			{Pointer: "/Other/Uri", Raw: "/redfish/v1/NotARegistry", Rule: "uri"},
			{Pointer: "/Links/Oem/Actions/#Oem.Deep/target", Raw: "/redfish/v1/Oem/Deep", Rule: "action"},
			{Pointer: "/EventService/ServerSentEventUri", Raw: "/redfish/v1/EventService/SSE", Rule: "sse"},
			{Pointer: "/Update/HttpPushUri", Raw: "/FWUpdate", Rule: "upload"},
			{Pointer: "/Update/MultipartHttpPushUri", Raw: "/redfish/v1/UpdateService/upload", Rule: "upload"},
			{Pointer: "/Entry/AdditionalDataURI", Raw: "/redfish/v1/LogServices/Dump/Entries/1/attachment", Rule: "attachment"},
			{Pointer: "/Media/Image", Raw: "/redfish/v1/UpdateService/LocalImageStore/49", Rule: "image"},
			{Pointer: "/Console/ConsoleURI", Raw: "/redfish/v1/Systems/1/Console", Rule: "uri"},
			{Pointer: "/Console/SupportUrl", Raw: "/redfish/v1/Support", Rule: "uri"},
			{Pointer: "/Console/DocURL", Raw: "//docs.example/x", Rule: "uri"},
			{Pointer: "/Console/TargetUri", Raw: "/redfish/v1/Target", Rule: "uri"},
			{Pointer: "/Empty/@odata.id", Raw: ""},
		}
		got, err := redfish.Links([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Links =\n%v\nwant\n%v", got, want)
		}
		if ref := redfish.ParseRef("https://www.dmtf.org/x.json"); !ref.External {
			t.Errorf("the PublicationUri parses to %+v, want it external", ref)
		}

		registry, err := os.ReadFile("../../testing/testdata/dmtf/public-rackmount1/Registries/Base.1.5.0/index.json")
		if err != nil {
			t.Fatal(err)
		}
		want = []redfish.Link{
			{Pointer: "/Location/0/PublicationUri", Raw: "https://redfish.contoso.org/registries/Base.1.5.0.json", Rule: "uri"},
			{Pointer: "/Location/0/Uri", Raw: "/redfish/v1/Registries/Base.1.5.0.json"},
			{Pointer: "/@odata.id", Raw: "/redfish/v1/Registries/Base.1.5.0"},
		}
		if got, err := redfish.Links(registry); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("Links(the mockup's registry file) = %v, %v; want %v", got, err, want)
		}
	})

	t.Run("a Uri outside a top-level Location entry is not a registry's", func(t *testing.T) {
		for body, pointer := range map[string]string{
			`{"Location": {"Uri": "/an/object/not/an/array"}}`:               "/Location/Uri",
			`{"Location": {"0": {"Uri": "/an/object/keyed/like/an/index"}}}`: "/Location/0/Uri",
			`{"Location": [[{"Uri": "/an/array/in/the/array"}]]}`:            "/Location/0/0/Uri",
			`{"Other": [{"Uri": "/another/top-level/array"}]}`:               "/Other/0/Uri",
		} {
			if l, err := redfish.Links([]byte(body)); err != nil || len(l) != 1 || l[0].Pointer != pointer || l[0].Rule != "uri" {
				t.Errorf("Links(%s) = %v, %v; want the Uri at %s, skipped by rule uri", body, l, err, pointer)
			}
		}
	})

	t.Run("a body nested deeper than 64 levels gives no links", func(t *testing.T) {
		nest := func(levels int) string {
			return strings.Repeat(`{"a":`, levels-1) + `{"@odata.id":"/redfish/v1/x"}` + strings.Repeat("}", levels-1)
		}
		if l, err := redfish.Links([]byte(nest(64))); err != nil || len(l) != 1 {
			t.Errorf("Links(a link 64 objects deep) = %v, %v; want the link", l, err)
		}
		if l, err := redfish.Links([]byte(nest(65))); err == nil {
			t.Errorf("Links(a link 65 objects deep) = %v, want an error", l)
		}
		beside := func(arrays int) string {
			return `{"@odata.id":"/redfish/v1/x","Deep":` + strings.Repeat("[", arrays) + strings.Repeat("]", arrays) + `}`
		}
		if l, err := redfish.Links([]byte(beside(64))); err == nil {
			t.Errorf("Links(a link beside arrays 65 levels deep) = %v, want an error", l)
		}
		if l, err := redfish.Links([]byte(beside(63))); err != nil || len(l) != 1 {
			t.Errorf("Links(a link beside arrays 64 levels deep) = %v, %v; want the link", l, err)
		}
	})

	t.Run("a body holding a link whose pointer is over 1 KiB gives no links", func(t *testing.T) {
		// The pointer is escaped: a / in a key takes two bytes.
		const tail = len("/") + len("/@odata.id")
		key := strings.Repeat("k", 1024-tail-2) + "/"
		at := func(key string) string { return `{"` + key + `":{"@odata.id":"/redfish/v1/x"}}` }
		if l, err := redfish.Links([]byte(at(key))); err != nil || len(l) != 1 || len(l[0].Pointer) != 1024 {
			t.Errorf("Links(a link at a pointer of 1024 bytes) = %v, %v; want the link", l, err)
		}
		if l, err := redfish.Links([]byte(at("k" + key))); err == nil {
			t.Errorf("Links(a link at a pointer of 1025 bytes) = %v, want an error", l)
		}
		long := strings.Repeat("k", 4096)
		body := `{"@odata.id":"/redfish/v1/x","` + long + `":{"` + long + `":1, "Name":"/redfish/v1/y"}}`
		if l, err := redfish.Links([]byte(body)); err != nil || len(l) != 1 {
			t.Errorf("Links(a long key with no link under it) = %v, %v; want the one link", l, err)
		}
	})

	t.Run("refuses a body that is not one JSON value", func(t *testing.T) {
		for name, body := range map[string]string{
			"not JSON":            "<html>404</html>",
			"cut short":           `{"@odata.id": "/a"`,
			"more after the body": `{"@odata.id": "/a"} x`,
			"two bodies":          `{"@odata.id": "/a"}{"@odata.id": "/b"}`,
		} {
			if l, err := redfish.Links([]byte(body)); err == nil {
				t.Errorf("Links(%s) = %v, want an error", name, l)
			}
		}
	})
}

func TestParse(t *testing.T) {
	intp := func(n int) *int { return &n }
	for body, want := range map[string]redfish.Doc{
		`{"@odata.type":"#LogEntryCollection.LogEntryCollection","Members@odata.count":3,"Members":[]}`: {
			Type: "#LogEntryCollection.LogEntryCollection", Count: intp(3), EmptyMembers: true},
		`{"Members":[{"@odata.id":"/redfish/v1/x"}],"Members@odata.count":0}`: {
			Links: []redfish.Link{{Pointer: "/Members/0/@odata.id", Raw: "/redfish/v1/x"}}, Count: intp(0), Members: 1},
		`{"Members":[1,{},[]]}`:  {Members: 3},
		`{"Members":{}}`:         {},
		`{"Members":null}`:       {},
		`{"Members":"[]"}`:       {},
		`{"Oem":{"Members":[]}}`: {},
		`{"Oem":{"@odata.type":"#X.Y","Members@odata.count":2,"Members":[1]}}`: {},
		`{"@odata.type":7}`:                                   {},
		`{"Members@odata.count":"12"}`:                        {},
		`{"Members@odata.count":2.5}`:                         {},
		`{"Members@odata.count":-1}`:                          {Count: intp(-1)},
		`{"Members@odata.count":-0}`:                          {Count: intp(0)},
		`{"Members@odata.count":1e2}`:                         {},
		`{"Members@odata.count":99999999999999999999}`:        {},
		`{"Members":[],"Members":[1]}`:                        {Members: 1},
		`{"Members":[1],"Members":[]}`:                        {EmptyMembers: true},
		`{"@odata.type":"#A.A","@odata.type":"#B.B"}`:         {Type: "#B.B"},
		`{"Members@odata.count":4,"Members@odata.count":"4"}`: {},
		`[{"@odata.type":"#A.A","Members":[]}]`:               {},
	} {
		if got, err := redfish.Parse([]byte(body), math.MaxInt, math.MaxInt64); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Parse(%s) = %+v, %v; want %+v", body, got, err, want)
		}
	}
	if got, err := redfish.Parse([]byte(`{"@odata.type":"#A.A","Members":[]`), math.MaxInt, math.MaxInt64); err == nil {
		t.Errorf("Parse(a body cut short) = %+v, want an error", got)
	}

	three := `{"@odata.id":"/a","B":{"@odata.id":"/b"},"C":{"@odata.id":"/c"},"Members":[],"Members@odata.count":1,` +
		`"@odata.type":"#T.T"}`
	all := []redfish.Link{{Pointer: "/@odata.id", Raw: "/a"}, {Pointer: "/B/@odata.id", Raw: "/b"},
		{Pointer: "/C/@odata.id", Raw: "/c"}}
	kept := func(n int) redfish.Doc {
		want := redfish.Doc{Links: all[:n], Type: "#T.T", Count: intp(1), EmptyMembers: true}
		if n == 0 {
			want.Links = nil
		}
		return want
	}
	for most := range 5 {
		if got, err := redfish.Parse([]byte(three), most, math.MaxInt64); err != nil ||
			!reflect.DeepEqual(got, kept(min(most, 3))) {
			t.Errorf("Parse(three links, at most %d) = %+v, %v; want %+v", most, got, err, kept(min(most, 3)))
		}
	}
	// Each link is its pointer's bytes and its own: 12, then 14, then 14. A link is kept while the bytes
	// already kept are within room, so the one that passes it is kept and none after.
	for room, n := range map[int64]int{0: 1, 11: 1, 12: 2, 25: 2, 26: 3, 40: 3} {
		if got, err := redfish.Parse([]byte(three), math.MaxInt, room); err != nil || !reflect.DeepEqual(got, kept(n)) {
			t.Errorf("Parse(three links, room %d) = %+v, %v; want %+v", room, got, err, kept(n))
		}
	}
	long := `{"@odata.id":"/a","` + strings.Repeat("k", 1024) + `":{"@odata.id":"/b"}}`
	if got, err := redfish.Parse([]byte(long), 1, math.MaxInt64); err == nil {
		t.Errorf("Parse(a link past the most kept, at a pointer over 1 KiB) = %+v, want an error", got)
	}
	many := func(key string) []byte {
		var b strings.Builder
		for i := range 200 {
			fmt.Fprintf(&b, `,"L%03d":{"%s":"/redfish/v1/x"}`, i, key)
		}
		return []byte("{" + b.String()[1:] + "}")
	}
	allocs := func(body []byte) float64 {
		return testing.AllocsPerRun(10, func() { _, _ = redfish.Parse(body, 0, 0) })
	}
	if links, none := allocs(many("@odata.id")), allocs(many("@odata.ix")); links > none+5 {
		t.Errorf("Parse keeping no link allocated %v times for 200 links, %v for none; want nothing built for a link "+
			"it does not keep", links, none)
	}
}

func TestSkip(t *testing.T) {
	const coll = "/redfish/v1/SessionService/Sessions"
	for _, c := range []struct {
		raw, keyRule, action, rule string
	}{
		{"https://pdu.example/redfish/v1/x", "", "external", ""},
		{"//pdu.example/redfish/v1/x", "", "external", ""},
		{"https://images.example/x.iso", "image", "external", ""},
		{"https://pdu.example/redfish/v1/Actions/x", "", "external", ""},
		{"/redfish/v1/Chassis/1", "", "", ""},
		{"/redfish", "", "", ""},
		{"/redfish/", "", "", ""},
		{"/redfish/v1/Chassis/1#/Fans/0", "", "", ""},
		{"/redfish/v1/Chassis?$skip=2", "", "", ""},
		{"/FWUpdate", "upload", "skipped", "upload"},
		{"/redfish/v1/Chassis/1/Actions/x", "uri", "skipped", "uri"},
		{coll + "/1", "sse", "skipped", "sse"},
		{coll + "/1", "", "skipped", "session"},
		{coll + "/7?$select=Id", "", "skipped", "session"},
		{coll + "/7?$filter=Path eq '/a/b'", "", "skipped", "session"},
		{coll + "/%37", "", "skipped", "session"},
		{coll + "/%37/x", "", "", ""},
		{coll + "/Actions", "", "skipped", "session"},
		{coll + "/%41ctions", "", "skipped", "session"},
		{coll + "/..", "", "skipped", "outside"},
		{coll + "/.", "", "skipped", "outside"},
		{coll + "/%2E%2e", "", "skipped", "outside"},
		{coll + "/...", "", "skipped", "session"},
		{coll + "/7/x?$select=Id", "", "", ""},
		{coll + "?$top=1", "", "", ""},
		{"/redfish/v1/Systems/1/%41ctions/Reset", "", "skipped", "action"},
		{"/redfish/v1/Systems/1/%61ctions/Reset", "", "", ""},
		{"/notredfish/Actions/x", "", "skipped", "action"},
		{"/redfish/v1/x?next=/Actions/x", "", "", ""},
		{"/redfish/v1/x?p=/../x", "", "", ""},
		{"/redfish/v1/a~b", "", "", ""},
		{"/redfish/v1/a!b", "", "", ""},
		{coll + "/1/", "", "skipped", "session"},
		{coll + "/1#/Oem", "", "skipped", "session"},
		{coll, "", "", ""},
		{coll + "/", "", "", ""},
		{coll + "/1/Oem", "", "", ""},
		{"/redfish/v1/SessionService/SessionsX/1", "", "", ""},
		{"/redfish/v1/SessionService/Session/1", "", "", ""},
		{"/redfish/v1/Systems/1/Actions/ComputerSystem.Reset", "", "skipped", "action"},
		{"/redfish/v1/Systems/1/Actions", "", "skipped", "action"},
		{"/redfish/v1/Systems/1/Actions/x#/y", "", "skipped", "action"},
		{"/redfish/v1/Systems/1/ActionsLog", "", "", ""},
		{"/redfish/v1/Systems/1/actions", "", "", ""},
		{"/notredfish/x", "", "skipped", "outside"},
		{"/notredfish/x#/y", "", "skipped", "outside"},
		{"/redfishx/y", "", "skipped", "outside"},
		{"redfish/v1/Chassis", "", "skipped", "outside"},
		{"", "", "skipped", "outside"},
		{"/redfish/v1/./x", "", "skipped", "outside"},
		{"/redfish/v1/../x", "", "skipped", "outside"},
		{"/redfish/v1/x/..", "", "skipped", "outside"},
		{"/redfish/v1/%2e/x", "", "skipped", "outside"},
		{"/redfish/v1/.%2E/x", "", "skipped", "outside"},
		{"/redfish/v1/...", "", "", ""},
		{"/redfish/v1/.hidden", "", "", ""},
		{"/redfish/v1/%2e%2e%2e", "", "", ""},
		{"/redfish/v1/a b", "", "skipped", "outside"},
		{"/redfish/v1/caf\u00e9", "", "skipped", "outside"},
		{"/redfish/v1/del\x7f", "", "skipped", "outside"},
		{"/redfish/v1/A%20B", "", "", ""},
		{"/redfish/v1/a\\b", "", "skipped", "outside"},
		{"/redfish/v1/a%5Cb", "", "skipped", "outside"},
		{"/redfish/v1/a%2fb", "", "skipped", "outside"},
		{"/redfish/v1/a%2Eb", "", "", ""},
		{"/redfish/v1/a%252Fb", "", "", ""},
		{"/redfish/v1/Logs?$filter=a%2Fb%5Cc", "", "", ""},
		{"/redfish/v1/Chassis/1#/a%2Fb", "", "", ""},
		{"/redfish/v1//x", "", "skipped", "outside"},
		{"/redfish//v1", "", "skipped", "outside"},
		{"/redfish/v1/x//", "", "", ""},
		{"/redfish/v1/x?a//b", "", "", ""},
		{"/redfish/v1/" + strings.Repeat("x", 2048-len("/redfish/v1/")), "", "", ""},
		{"/redfish/v1/" + strings.Repeat("x", 2049-len("/redfish/v1/")), "", "skipped", "outside"},
		{"/redfish/v1/x#" + strings.Repeat("x", 2049-len("/redfish/v1/x#")), "", "skipped", "outside"},
		{"/redfish/v1/x?" + strings.Repeat("x", 2049-len("/redfish/v1/x?")), "", "skipped", "outside"},
		{"https://pdu.example/" + strings.Repeat("x", 2049), "", "external", ""},
		{"/redfish/v1/Actions/" + strings.Repeat("x", 2049), "", "skipped", "action"},
		{coll + "/" + strings.Repeat("x", 2049), "", "skipped", "session"},
		{"/redfish/v1/sessionservice/sessions/abc", "", "skipped", "session"},
		{"/redfish/v1/SessionService/%73ESSIONS/abc", "", "skipped", "session"},
		{"/Redfish/V1/SessionService/Sessions/abc?x=1", "", "skipped", "session"},
		{coll + "/abc%2Fsub", "", "skipped", "session"},
		{coll + "//abc", "", "skipped", "outside"},
		{"/redfish/v1/SessionService//Sessions/abc", "", "skipped", "outside"},
		{"/redfish/v1/sessionservice/sessions/abc/x", "", "", ""},
		{"/redfish/v1/sessionservice/sessionsx/abc", "", "", ""},
		{"/redfish/v1/SessionService/%53essions", "", "", ""},
		{"/redfish/v1/Logs?$filter=a b", "", "skipped", "outside"},
		{"/redfish/v1/Logs?$filter=a%20b", "", "", ""},
		{"/redfish/v1/Chassis/1#/a b", "", "", ""},
	} {
		l := redfish.Link{Pointer: "/x", Raw: c.raw, Rule: c.keyRule}
		if action, rule := redfish.Skip(l, coll); action != c.action || rule != c.rule {
			t.Errorf("Skip(%q with key rule %q) = %q, %q; want %q, %q", c.raw, c.keyRule, action, rule, c.action, c.rule)
		}
	}
	if action, rule := redfish.Skip(redfish.Link{Raw: "/"}, "/"); action != "skipped" || rule != "outside" {
		t.Errorf("Skip(/) beside the session collection / = %q, %q; want it outside, no child of it", action, rule)
	}
	l := redfish.Link{Pointer: "/x", Raw: coll + "/1"}
	if action, rule := redfish.Skip(l, "/redfish/v1/AccountService/Logins"); action != "" || rule != "" {
		t.Errorf("Skip(%s) beside another session collection = %q, %q; want it followed", l.Raw, action, rule)
	}
	for _, sessions := range []string{"/redfish/v1/AccountService/Logins", "/redfish/v1/AccountService/Logins/"} {
		for raw, want := range map[string]string{"/redfish/v1/AccountService/Logins/1": "session",
			"/redfish/v1/AccountService/Logins/1/": "session", "/redfish/v1/AccountService/Logins": "",
			"/redfish/v1/AccountService/Logins/1/x": "", "/redfish/v1/ACCOUNTSERVICE/%4Cogins/1": "session"} {
			l.Raw = raw
			if _, rule := redfish.Skip(l, sessions); rule != want {
				t.Errorf("Skip(%s) with the session collection %s gives rule %q, want %q", raw, sessions, rule, want)
			}
		}
	}
}

func TestParseRef(t *testing.T) {
	for raw, want := range map[string]redfish.Ref{
		"/redfish/v1/Chassis/1":          {Key: "/redfish/v1/Chassis/1"},
		"/redfish/v1/Chassis/1/":         {Key: "/redfish/v1/Chassis/1", Slash: true},
		"/redfish/v1/Power#/Voltages/0":  {Key: "/redfish/v1/Power", Fragment: true},
		"/redfish/v1/Power/#/Voltages/0": {Key: "/redfish/v1/Power", Fragment: true, Slash: true},
		"/redfish/v1/Power#/Fans/":       {Key: "/redfish/v1/Power", Fragment: true},
		"/":                              {Key: "/"},
		"/redfish/v1//":                  {Key: "/redfish/v1", Slash: true},
		"0//":                            {Key: "0", Slash: true},
		"/redfish/v1/Logs///?$skip=50#/": {Key: "/redfish/v1/Logs?$skip=50", Slash: true, Fragment: true},
		"/redfish/v1/Logs?$skip=50":      {Key: "/redfish/v1/Logs?$skip=50"},
		"/redfish/v1/Logs/?$skip=50":     {Key: "/redfish/v1/Logs?$skip=50", Slash: true},
		"/redfish/v1/A%20B":              {Key: "/redfish/v1/A%20B"},
		"/redfish/v1/Logs/a:b":           {Key: "/redfish/v1/Logs/a:b"},
		"/x?u=http://h/":                 {Key: "/x?u=http://h/"},
		"/x?":                            {Key: "/x?"},
		":x":                             {Key: ":x"},
		"1a:b":                           {Key: "1a:b"},
		"https://pdu.example/redfish/v1": {Key: "https://pdu.example/redfish/v1", External: true},
		"HTTP://pdu.example/x/":          {Key: "HTTP://pdu.example/x/", External: true},
		"redfish+x://h/p":                {Key: "redfish+x://h/p", External: true},
		"x-y.z://h/p":                    {Key: "x-y.z://h/p", External: true},
		"urn:dmtf:x":                     {Key: "urn:dmtf:x", External: true},
		"//pdu.example/x":                {Key: "//pdu.example/x", External: true},
	} {
		if got := redfish.ParseRef(raw); got != want {
			t.Errorf("ParseRef(%q) = %+v, want %+v", raw, got, want)
		}
		if n := testing.AllocsPerRun(10, func() { redfish.ParseRef(raw) }); n != 0 && !want.Slash {
			t.Errorf("ParseRef(%q) allocated %v times; a key not trimmed is a part of the link, not a copy", raw, n)
		}
		if again := redfish.ParseRef(want.Key); again.Key != want.Key || again.Slash {
			t.Errorf("ParseRef(%q) = %+v, but a key must parse to itself", want.Key, again)
		}
	}
}
