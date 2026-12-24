// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

const bom = "\xef\xbb\xbf"

// typedAs answers GET path with body under the Content-Type media, or none.
func typedAs(path, media, body string) stubbmc.Rule {
	headers := []wire.Header{{Name: "Content-Length", Value: strconv.Itoa(len(body))}}
	if media != "" {
		headers = append(headers, wire.Header{Name: "Content-Type", Value: media})
	}
	return answer("GET", path, 0, http.StatusOK, headers, body)
}

// TestLinksOfJSONHoweverSent pins that JSON sent with a byte order mark, as plain text or as no type is read for the plan
// and the links as other JSON is, and kept byte for byte.
func TestLinksOfJSONHoweverSent(t *testing.T) {
	const systems, one, chassis = "/redfish/v1/Computers", "/redfish/v1/Computers/1", "/redfish/v1/Chassis"
	for name, c := range map[string]struct{ media, before string }{
		"with a byte order mark":               {"application/json", bom},
		"as no type":                           {"", ""},
		"as plain text":                        {"text/plain; charset=utf-8", ""},
		"as no type, after a mark and a space": {"", bom + " \r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			bodies := map[string]string{
				"/redfish/v1/": `{"@odata.id":"/redfish/v1/","Systems":` + odata(systems) + `,"Chassis":` + odata(chassis) + `}`,
				systems:        listing(systems, one),
				one:            `{"@odata.id":"` + one + `","PowerState":"On"}`,
				chassis:        listing(chassis),
			}
			var rules []stubbmc.Rule
			for path, body := range bodies {
				rules = append(rules, typedAs(path, c.media, c.before+body))
			}
			b := serveTree(t, rules...)
			r, _ := newRun(t, b)
			var log bytes.Buffer
			r.Log = slog.New(slog.NewJSONHandler(&log, nil))
			clean(t, complete(t, r))
			d := readOut(t, r.Out)
			for path, body := range bodies {
				kept, err := os.ReadFile(filepath.Join(r.Out.Path, lineFor(t, d, "GET", path).Body.File))
				if err != nil || string(kept) != c.before+body {
					t.Errorf("%s is kept as %q (%v), want as sent", path, kept, err)
				}
			}
			if got := d.Capture.HostState.Start; got[one] != "On" {
				t.Errorf("hostState.start %v, want %s On", got, one)
			}
			if count(b.Log(), "GET", one) < 3 { // twice for its state, once crawled
				t.Errorf("the crawl never read %s", one)
			}
			if strings.Contains(log.String(), "gave no links") {
				t.Errorf("the log tells of an answer with no links: %s", log.String())
			}
		})
	}
}

// TestSilentAnswerTold pins that the log names the root or a collection that gives no links, and no answer that says it
// is empty or is no place for links.
func TestSilentAnswerTold(t *testing.T) {
	const a = "/redfish/v1/A"
	const deep = "/redfish/v1/A/B"
	for _, c := range []struct {
		name, path, media, body string
		told                    bool
	}{
		{"a root that links nothing", "/redfish/v1/", "application/json", `{"@odata.id":"/redfish/v1/"}`, true},
		{"a root that is no JSON", "/redfish/v1/", "text/html", "<html/>", true},
		{"a root of a type not read", "/redfish/v1/", "application/octet-stream", rootLinking(a), true},
		{"a resource under the root that is no JSON", a, "text/html", "<html/>", true},
		{"one sent as no type that is no JSON", a, "", "busy", true},
		{"JSON that breaks off", deep, "application/json", `{"Members":[{"@odata.id":"/redfish/v1/C"}`, true},
		{"a collection whose members have no ids", deep, "application/json", `{"Members":[{},{}]}`, true},
		{"a collection that counts members and lists none", deep, "application/json",
			`{"Members@odata.count":2,"Members":[]}`, true},
		{"a collection by its type alone", deep, "application/json",
			`{"@odata.type":"#SensorCollection.SensorCollection"}`, true},
		{"an empty collection", deep, "application/json", `{"Members@odata.count":0,"Members":[]}`, false},
		{"an empty collection with no count", deep, "application/json", `{"Members":[]}`, false},
		{"a resource that links nothing", deep, "application/json", `{"Id":"B"}`, false},
		{"a page of text below", deep, "text/plain", "a log", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := serveTree(t, typedAs(c.path, c.media, c.body), at("/redfish/v1/", rootLinking(a)),
				at(a, `{"B":`+odata(deep)+`}`),
				at(deep, "{}"), typedAs("/redfish/v1/$metadata", "application/xml", "<xml/>"))
			r, _ := newRun(t, b)
			var log bytes.Buffer
			r.Log = slog.New(slog.NewJSONHandler(&log, nil))
			clean(t, complete(t, r))
			n := 0
			for line := range strings.Lines(log.String()) {
				if strings.Contains(line, "gave no links") {
					n++
					if !strings.Contains(line, `"url":"`+c.path+`"`) {
						t.Errorf("the log tells of another answer: %s", line)
					}
				}
			}
			if want := map[bool]int{true: 1}[c.told]; n != want {
				t.Errorf("the log tells of it %d times, want %v: %s", n, c.told, log.String())
			}
		})
	}
}
