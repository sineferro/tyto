// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"math"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
)

func FuzzLinks(f *testing.F) {
	for _, body := range []string{
		`{"@odata.id": "\/redfish\/v1\/Chassis\/1", "Huge": 1e400, "Odd": {"@odata.id": 7}}`,
		`{"a/b~c": {"@odata.id": "/redfish/v1/Odd"}, ` +
			`"Members@odata.nextLink": "/x?$skip=2", "Nested": {"@odata.nextLink": "/n"}}`,
		`{"Actions": {"#Chassis.Reset": {"target": "/t", "@Redfish.ActionInfo": "/i"}}, "Other": {"target": "/no", "Uri": "/u"}}`,
		`{"Links": {"Oem": {"Actions": {"#X.Y": {"target": "/t"}}}}, "Arr": [{"Actions": [{"target": "/t"}]}]}`,
		`{"HttpPushUri": "/p", "MultipartHttpPushUri": "/m", "AdditionalDataURI": "/a", "Image": "/i", "SupportUrl": "/s"}`,
		`{"ServerSentEventUri": "/e", "DocURL": "/d", "SupportsOneTimeURL": true, "Image": 1, "url": "/no", "ImageName": "/no"}`,
		`{"Location": {"0": {"Uri": "/u"}}, "Nested": {"Location": [{"Uri": "/u", "PublicationUri": "https://x"}]}}`,
		`{"Location": [{"Uri": "/r", "Deeper": {"Uri": "/u"}}, [{"Uri": "/u"}]], "Nested": {"Location": [{"Uri": "/u"}]}}`,
		`{"@odata.id": "/a", "@odata.id": "/b"}`,
		`{"@odata.id": "/a"} x`,
		`{"@odata.id": "/a"`,
		`<html>404</html>`,
		"[{\"@odata.id\": \"\xff\"}]",
	} {
		f.Add([]byte(body))
	}
	f.Add([]byte(strings.Repeat("[", 64) + strings.Repeat("]", 64)))
	f.Add([]byte(strings.Repeat(`{"a":`, 64) + "1" + strings.Repeat("}", 64)))
	f.Add([]byte(`{"` + strings.Repeat("k", 1013) + `":{"@odata.id":"/x"}}`))
	f.Add([]byte(`{"@odata.type":"#A.A","Members@odata.count":3,"Members":[],"Oem":{"Members":[]}}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		doc, err := redfish.Parse(body, math.MaxInt, math.MaxInt64)
		again, errAgain := redfish.Parse(body, math.MaxInt, math.MaxInt64)
		if (err == nil) != (errAgain == nil) || !reflect.DeepEqual(doc, again) {
			t.Fatalf("two calls differ: %+v, %v and %+v, %v", doc, err, again, errAgain)
		}
		if links, lerr := redfish.Links(body); (lerr == nil) != (err == nil) || !reflect.DeepEqual(links, doc.Links) {
			t.Fatalf("Links(%q) = %v, %v; Parse gave %v, %v", body, links, lerr, doc.Links, err)
		}
		most, cut := len(doc.Links)/2, doc
		if cut.Links = doc.Links[:most]; most == 0 {
			cut.Links = nil
		}
		if fewer, ferr := redfish.Parse(body, most, math.MaxInt64); (ferr == nil) != (err == nil) ||
			!reflect.DeepEqual(fewer, cut) {
			t.Fatalf("Parse(%q, %d) = %+v, %v; want the first %d links of %+v", body, most, fewer, ferr, most, doc)
		}
		var room, held int64
		if len(doc.Links) > 0 {
			room = int64(len(doc.Links[0].Pointer)+len(doc.Links[0].Raw)) / 2 * 3
		}
		byRoom := doc
		byRoom.Links = nil
		for _, l := range doc.Links {
			if held > room {
				break
			}
			byRoom.Links = append(byRoom.Links, l)
			held += int64(len(l.Pointer) + len(l.Raw))
		}
		if fewer, ferr := redfish.Parse(body, math.MaxInt, room); (ferr == nil) != (err == nil) ||
			!reflect.DeepEqual(fewer, byRoom) {
			t.Fatalf("Parse(%q, room %d) = %+v, %v; want the links kept while %d bytes are not passed", body, room, fewer,
				ferr, room)
		}
		if err != nil && !reflect.DeepEqual(doc, redfish.Doc{}) {
			t.Fatalf("Parse(%q) = %+v with the error %v; want nothing", body, doc, err)
		}
		if !json.Valid(body) {
			if err == nil {
				t.Fatalf("Parse(%q) = %+v; want an error for a body that is not JSON", body, doc)
			}
			return
		}
		deep := depth(body) > 64
		if deep && err == nil {
			t.Fatalf("Parse(%q) = %+v; want an error for a body nested %d levels", body, doc, depth(body))
		}
		if !jsontext.Value(body).IsValid() { // a key given twice leaves a pointer ambiguous
			return
		}
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		var value any
		if err := dec.Decode(&value); err != nil {
			t.Fatal(err)
		}
		pointers := linkPointers(value, "", false)
		long := slices.ContainsFunc(pointers, func(p string) bool { return len(p) > 1024 })
		if (err != nil) != (deep || long) {
			t.Fatalf("Parse(%q) = %v; nested %d levels, a link's pointer over 1 KiB: %v", body, err, depth(body), long)
		}
		if err != nil {
			return
		}
		if want := topLevel(value); want.Type != doc.Type || !reflect.DeepEqual(want.Count, doc.Count) ||
			want.Members != doc.Members || want.EmptyMembers != doc.EmptyMembers {
			t.Fatalf("Parse(%q) = %+v; want the top-level facts %+v", body, doc, want)
		}
		always := 0
		for _, l := range doc.Links {
			path := segments(l.Pointer)
			if v, ok := at(value, path); !ok || v != l.Raw {
				t.Fatalf("link %+v: the body holds %#v there", l, v)
			}
			key := path[len(path)-1]
			rule, linked := keyRule(key)
			switch {
			case key == "target":
				if !slices.Contains(path[:len(path)-1], "Actions") || l.Rule != "action" {
					t.Fatalf("link %+v: a target outside Actions, or not skipped as an action", l)
				}
				always++
				continue
			case !linked:
				t.Fatalf("link %+v: %q is not a link property", l, key)
			case key == "Uri" && len(path) == 3 && path[0] == "Location":
				if top, _ := value.(map[string]any); top != nil {
					if _, isList := top["Location"].([]any); isList {
						rule = ""
					}
				}
			}
			if l.Rule != rule {
				t.Fatalf("link %+v: want the rule %q", l, rule)
			}
			always++
		}
		if always != len(pointers) {
			t.Fatalf("Parse found %d strings under link keys, the body holds %d", always, len(pointers))
		}
	})
}

// depth is how many objects and arrays body nests, read as tokens.
func depth(body []byte) int {
	dec := json.NewDecoder(bytes.NewReader(body))
	most, now := 0, 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return most
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			now++
			most = max(most, now)
		case json.Delim('}'), json.Delim(']'):
			now--
		}
	}
}

// topLevel is what a decoded body's top level tells the crawl.
func topLevel(value any) redfish.Doc {
	var want redfish.Doc
	top, _ := value.(map[string]any)
	want.Type, _ = top["@odata.type"].(string)
	if n, ok := top["Members@odata.count"].(json.Number); ok {
		if c, err := strconv.ParseInt(string(n), 10, 0); err == nil {
			count := int(c)
			want.Count = &count
		}
	}
	members, isList := top["Members"].([]any)
	want.Members, want.EmptyMembers = len(members), isList && len(members) == 0
	return want
}

// keyRule is the rule a string under key is skipped by, and whether key holds a link wherever it is.
func keyRule(key string) (string, bool) {
	switch key {
	case "@odata.id", "Members@odata.nextLink", "@odata.nextLink", "@Redfish.ActionInfo":
		return "", true
	case "ServerSentEventUri":
		return "sse", true
	case "HttpPushUri", "MultipartHttpPushUri":
		return "upload", true
	case "AdditionalDataURI":
		return "attachment", true
	case "Image":
		return "image", true
	}
	for _, suffix := range []string{"Uri", "URI", "Url", "URL"} {
		if strings.HasSuffix(key, suffix) {
			return "uri", true
		}
	}
	return "", false
}

func segments(pointer string) []string {
	parts := strings.Split(pointer, "/")[1:]
	for i, p := range parts {
		parts[i] = strings.NewReplacer("~1", "/", "~0", "~").Replace(p)
	}
	return parts
}

func at(doc any, path []string) (any, bool) {
	for _, p := range path {
		switch v := doc.(type) {
		case map[string]any:
			var ok bool
			if doc, ok = v[p]; !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(v) {
				return nil, false
			}
			doc = v[i]
		default:
			return nil, false
		}
	}
	return doc, true
}

// linkPointers are the escaped pointers of the strings under link keys in value, a target counting
// only below an Actions.
func linkPointers(value any, at string, inActions bool) []string {
	var found []string
	switch v := value.(type) {
	case map[string]any:
		for k, e := range v {
			p := at + "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(k)
			_, linked := keyRule(k)
			if _, ok := e.(string); ok && (linked || k == "target" && inActions) {
				found = append(found, p)
			}
			found = append(found, linkPointers(e, p, inActions || k == "Actions")...)
		}
	case []any:
		for i, e := range v {
			found = append(found, linkPointers(e, at+"/"+strconv.Itoa(i), inActions)...)
		}
	}
	return found
}

var scheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

func FuzzParseRef(f *testing.F) {
	for _, raw := range []string{
		"/redfish/v1/Chassis/1/", "/redfish/v1/Power/#/Voltages/0", "/", "/redfish/v1/Logs/?$skip=50", "/redfish/v1/A%20B",
		"/redfish/v1/Logs/a:b", "/x?u=http://h/", "/x?", ":x", "1a:b", "HTTP://pdu.example/x/", "x-y.z://h/p", "urn:dmtf:x",
		"//pdu.example/x", "", "#", "?#/", "a\xff:b", "0//", "/redfish/v1//",
	} {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		ref := redfish.ParseRef(raw)
		if external := scheme.MatchString(raw) || strings.HasPrefix(raw, "//"); ref.External != external {
			t.Fatalf("ParseRef(%q) = %+v; external should be %v", raw, ref, external)
		}
		if ref.External && ref != (redfish.Ref{Key: raw, External: true}) {
			t.Fatalf("ParseRef(%q) = %+v; an external link is kept whole", raw, ref)
		}
		if ref.External {
			return
		}
		before, _, fragment := strings.Cut(raw, "#")
		path, query, hasQuery := strings.Cut(before, "?")
		key := path
		if ref.Slash {
			key = strings.TrimRight(path, "/")
		}
		if hasQuery {
			key += "?" + query
		}
		slash := strings.HasSuffix(path, "/") && strings.Trim(path, "/") != ""
		if ref.Fragment != fragment || ref.Slash != slash || ref.Key != key {
			t.Fatalf("ParseRef(%q) = %+v; want the key %q: the path less its trailing slashes, the query kept", raw, ref, key)
		}
		if again := redfish.ParseRef(ref.Key); again != (redfish.Ref{Key: ref.Key}) {
			t.Fatalf("ParseRef(%q) = %+v, but its key %q parses to %+v", raw, ref, ref.Key, again)
		}
	})
}

// skipRules are the rules Skip can give.
var skipRules = []string{"action", "sse", "upload", "attachment", "image", "uri", "session", "outside"}

// decoded is a path segment with its percent-encoding decoded, or as written when it does not decode.
func decoded(segment string) string {
	if d, err := url.PathUnescape(segment); err == nil {
		return d
	}
	return segment
}

// childOf says whether path is a direct child of the collection coll, a segment that is not a dot one,
// both compared segment by segment, decoded and without case.
func childOf(path, coll string) bool {
	parent, child, ok := cutLast(path)
	if !ok || child == "" || decoded(child) == "." || decoded(child) == ".." {
		return false
	}
	want := strings.Split(strings.TrimSuffix(coll, "/"), "/")
	got := strings.Split(parent, "/")
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if !strings.EqualFold(decoded(got[i]), decoded(want[i])) {
			return false
		}
	}
	return true
}

func cutLast(path string) (string, string, bool) {
	i := strings.LastIndex(path, "/")
	if i < 0 {
		return "", "", false
	}
	return path[:i], path[i+1:], true
}

func FuzzSkip(f *testing.F) {
	const coll = "/redfish/v1/SessionService/Sessions"
	for _, raw := range []string{
		"https://pdu.example/redfish/v1/Actions/x", "//pdu.example/x", "/redfish/v1/Chassis/1", "/redfish", "/redfish/",
		"/redfish/v1/Systems/1/Actions/Reset", "/redfish/v1/Systems/1/%41ctions/Reset", "/redfish/v1/Systems/1/%61ctions/x",
		"/notredfish/Actions/x", "/redfish/v1/x?next=/Actions/x", "/redfish/v1/x?p=/../x", "/redfish/v1/../x",
		"/redfish/v1/%2E%2e/x", "/redfish/v1/x/..", "/redfish/v1/...", "/redfish/v1/a b", "/redfish/v1/a\\b",
		"/redfish/v1/x?q=a b", "/redfish/v1/x#/a b", "/redfish/v1/caf\u00e9", coll, coll + "/", coll + "/1", coll + "/1/",
		coll + "/7?$select=Id", coll + "/%37", coll + "/1/Oem", coll + "/Actions", coll + "/..", coll + "/%2e", coll + "/...",
		"/redfish/v1/SessionService/SessionsX/1", coll + "/1#/Oem", "", "#", "?", "%", "/redfish/v1/%zz",
		"/redfish/v1//x", "/redfish/v1/a%2fb", "/redfish/v1/a%5Cb", "/redfish/v1/x?a=%2F", coll + "/a%2Fb", coll + "//a",
		"/redfish/v1/sessionservice/%53essions/1", "/redfish/v1/" + strings.Repeat("x", 2037),
	} {
		f.Add(raw, uint8(0), uint8(0))
	}
	f.Add("/FWUpdate", uint8(3), uint8(0))
	f.Add(coll+"/1", uint8(2), uint8(1))
	f.Add("/redfish/v1/AccountService/Logins/1", uint8(0), uint8(2))
	f.Add("/redfish/v1/AccountService/Logins/1", uint8(0), uint8(3))
	keyRules := append([]string{""}, skipRules[:6]...)
	collections := []string{coll, coll + "/", "/redfish/v1/AccountService/Logins", "/redfish/v1/AccountService/Logins/"}
	f.Fuzz(func(t *testing.T, raw string, keyRule, collection uint8) {
		l := redfish.Link{Pointer: "/x", Raw: raw, Rule: keyRules[int(keyRule)%len(keyRules)]}
		sessions := collections[int(collection)%len(collections)]
		action, rule := redfish.Skip(l, sessions)
		if again, againRule := redfish.Skip(l, sessions); again != action || againRule != rule {
			t.Fatalf("Skip(%q) = %q, %q, then %q, %q", raw, action, rule, again, againRule)
		}
		ref := redfish.ParseRef(raw)
		switch {
		case ref.External:
			if action != "external" || rule != "" {
				t.Fatalf("Skip(%q) = %q, %q; an external link is external, never skipped by a rule", raw, action, rule)
			}
			return
		case action == "external" || action == "skipped" != slices.Contains(skipRules, rule) ||
			action != "" && action != "skipped":
			t.Fatalf("Skip(%q) = %q, %q; want skipped with one of the rules, or neither", raw, action, rule)
		case l.Rule != "" && (action != "skipped" || rule != l.Rule):
			t.Fatalf("Skip(%q) with key rule %s = %q, %q; a key rule comes first", raw, l.Rule, action, rule)
		}
		beforeFragment, _, _ := strings.Cut(raw, "#")
		path, _, _ := strings.Cut(beforeFragment, "?")
		for _, segment := range strings.Split(path, "/") {
			switch d := decoded(segment); {
			case d == "Actions" && action == "":
				t.Fatalf("Skip(%q) leaves a path with an Actions segment to the crawl", raw)
			case (d == "." || d == "..") && action == "":
				t.Fatalf("Skip(%q) leaves a path with a dot segment to the crawl", raw)
			}
		}
		keyPath, _, _ := strings.Cut(ref.Key, "?")
		upper := strings.ToUpper(keyPath)
		switch {
		case action == "" && strings.Contains(keyPath[min(1, len(keyPath)):], "//"):
			t.Fatalf("Skip(%q) leaves a path with an empty segment to the crawl", raw)
		case action == "" && (strings.Contains(upper, "%2F") || strings.Contains(upper, "%5C")):
			t.Fatalf("Skip(%q) leaves a path with an encoded separator to the crawl", raw)
		case action == "" && len(raw) > 2048:
			t.Fatalf("Skip(%q) leaves a link of %d bytes to the crawl", raw, len(raw))
		}
		if l.Rule == "" && (rule == "session") != childOf(keyPath, sessions) {
			t.Fatalf("Skip(%q) gives rule %q, but whether %q is a direct child of %s is %v", raw, rule, keyPath, sessions,
				childOf(keyPath, sessions))
		}
	})
}
