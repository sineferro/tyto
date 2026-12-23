// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/roost"
)

// machine is the head of a machine of one controller, c, and one error form, e.
const machine = "apiVersion: tyto/v1\nkind: Machine\nfamily: plain\nstyles: {c: {}}\nerrors: {e: {}}\n"

// root is a machine of its service root alone.
const root = machine + "resources:\n  - {path: /redfish/v1, style: c, body: {Id: r}}\n"

// pad is body grown by a comment to n bytes.
func pad(body string, n int) string { return body + "#" + strings.Repeat("x", n-len(body)-2) + "\n" }

// count is the nodes of a tree, as the reader counts them.
func count(n *yaml.Node) int {
	c := 1
	for _, k := range n.Content {
		c += count(k)
	}
	return c
}

// nodes is a machine of n nodes, as the reader counts them: lists of ones in its root's body make up all but its own.
// It is written in block style, where each node follows a byte that introduces it, so that its structure counts as
// many nodes as it holds.
func nodes(t *testing.T, n int) string {
	t.Helper()
	const head = "apiVersion: tyto/v1\nkind: Machine\nfamily: plain\nstyles:\n  c:\n    encoding: compact\nresources:\n" +
		"  - path: /redfish/v1\n    style: c\n    body:\n"
	const last, longer = "      z: 1\n", "      z:\n        - 1\n" // two nodes, and three
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(head+last), &doc); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	rest, end := n-count(&doc), last
	if rest == 1 {
		rest, end = 0, longer
	}
	for i := 0; rest > 0; i++ {
		k := min(4000, rest-2)
		if rest-2-k == 1 {
			k--
		}
		fmt.Fprintf(&b, "      l%d:\n%s", i, strings.Repeat("        - 1\n", k))
		rest -= k + 2
	}
	text := head + b.String() + end
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil || count(&doc) != n {
		t.Fatalf("a machine of %d nodes made of %d, %v", n, count(&doc), err)
	}
	return text
}

// jsonOf is v written as JSON, objects in member order.
func jsonOf(v any) string {
	switch v := v.(type) {
	case roost.Object:
		var parts []string
		for _, m := range v {
			parts = append(parts, fmt.Sprintf("%q:%s", m.Name, jsonOf(m.Value)))
		}
		return "{" + strings.Join(parts, ",") + "}"
	case []any:
		var parts []string
		for _, e := range v {
			parts = append(parts, jsonOf(e))
		}
		return "[" + strings.Join(parts, ",") + "]"
	case roost.Number:
		return string(v)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func TestExpand(t *testing.T) {
	const body = machine + `switches: [big, small]
hostOff:
  dark: [c]
  status: 503
  form: e
  edits:
    - {path: /redfish/v1, pointer: /On, value: false}
    - {path: /redfish/v1, pointer: /Big, value: 1.5e+3, when: [big]}
failures:
  - {path: /redfish/v1/Gone, status: 404, form: e, when: ["!big"]}
resources:
  - path: /redfish/v1
    style: c
    body: {Id: r, Name: null, On: true, Real: 1.50, Big: 9007199254740993, List: [a, {b: [1]}]}
  - {path: /redfish/v1/Small, when: [small, "!big"], style: c, text: x}
  - {path: /redfish/v1/Big, when: [big], style: c, collection: {type: Things, name: Big, members: [/redfish/v1/Small]}}
`
	m, err := roost.ReadMachine([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		on              []string
		paths           []string
		failures, edits int
	}{
		{nil, []string{"/redfish/v1"}, 1, 1},
		{[]string{"small"}, []string{"/redfish/v1", "/redfish/v1/Small"}, 1, 1},
		{[]string{"big", "small"}, []string{"/redfish/v1", "/redfish/v1/Big"}, 0, 2},
	} {
		x, err := m.Expand(c.on)
		if err != nil {
			t.Fatal(err)
		}
		var paths []string
		for _, r := range x.Resources {
			paths = append(paths, r.Path)
		}
		if !slices.Equal(paths, c.paths) || len(x.Failures) != c.failures || len(x.Edits) != c.edits {
			t.Errorf("switches %v: %v, %d failures, %d edits; want %v, %d and %d", c.on, paths, len(x.Failures),
				len(x.Edits), c.paths, c.failures, c.edits)
		}
		if want := `{"Id":"r","Name":null,"On":true,"Real":1.50,"Big":9007199254740993,"List":["a",{"b":[1]}]}`; jsonOf(
			x.Resources[0].Body) != want {
			t.Errorf("the root's body %s, want %s", jsonOf(x.Resources[0].Body), want)
		}
	}
	if _, err := m.Expand([]string{"HUNTER2"}); fmt.Sprint(err) != "is not a valid machine: a switch the machine does not have" {
		t.Errorf("an unknown switch: %v", err)
	}
}

// The vocabulary of a machine refused: the reader's kinds and the machine's own, quoting nothing.
var machineSaid = []string{
	"is over the byte limit", "is not YAML", "holds more than one document", "takes the nodes over their limit",
	"has a mapping or sequence too wide", "is nested too deep", "has an anchor", "has an alias", "has a merge key",
	"has a tag outside the core schema", "has an unknown field", "has a value of the wrong type", "has an unknown version",
	"is of another kind", "has a key twice", "holds no document", "takes the wide mappings over their limit",
	"is not a valid machine: ",
}

func said(err error) bool {
	return slices.ContainsFunc(machineSaid, func(s string) bool { return strings.HasPrefix(err.Error(), s) })
}

const badPath = "a path outside /redfish, or with an empty segment, a dot segment, a space, a backslash, " +
	"a non-ASCII byte, an escaped separator or dot, a query or a fragment"

// skewed is root with the skew written in the style c.
func skewed(skew string) string { return strings.Replace(root, "c: {}", "c: {skew: "+skew+"}", 1) }

func TestErrorCodes(t *testing.T) {
	m, err := roost.ReadMachine([]byte(root + "errorCodes: {code: A., messageId: B., message: m}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.ErrorCodes; got != (roost.ErrorCodes{Code: "A.", MessageID: "B.", Message: "m"}) {
		t.Errorf("the error codes read as %+v", got)
	}
}

func TestSkewInDurations(t *testing.T) {
	m, err := roost.ReadMachine([]byte(skewed("{behind: 2s, spread: 1m}")))
	if err != nil {
		t.Fatal(err)
	}
	if s := m.Styles["c"].Skew; s == nil || time.Duration(s.Behind) != 2*time.Second || time.Duration(s.Spread) != time.Minute {
		t.Errorf("the skew read as %+v, want 2s behind, 1m spread", s)
	}
	if m, err = roost.ReadMachine([]byte(root)); err != nil || m.Styles["c"].Skew != nil {
		t.Errorf("a style with no skew reads as %+v (%v), want none", m.Styles["c"].Skew, err)
	}
}

func TestClone(t *testing.T) {
	m, err := roost.ReadMachine([]byte(skewed("{behind: 2s, spread: 1m}")))
	if err != nil {
		t.Fatal(err)
	}
	c := m.Clone()
	if !reflect.DeepEqual(c, m) {
		t.Fatalf("the copy is %+v, want %+v", c, m)
	}
	c.Styles["c"].Skew.Behind, c.Styles["other"] = 0, roost.AnswerStyle{}
	if s := m.Styles["c"].Skew; time.Duration(s.Behind) != 2*time.Second || len(m.Styles) != 1 {
		t.Errorf("an edit of the copy reached the machine: %+v", m.Styles)
	}
}

func TestIndent(t *testing.T) {
	write := func(style string) string {
		m, err := roost.ReadMachine([]byte(strings.Replace(root, "c: {}", "c: "+style, 1)))
		if err != nil {
			t.Fatalf("ReadMachine = %v", err)
		}
		return string(roost.Encode(roost.Object{{Name: "a", Value: roost.Number("1")}}, m.Styles["c"]))
	}
	for _, c := range []struct{ name, style, want string }{
		{"two spaces where none is given", "{encoding: indented}", "{\n  \"a\": 1\n}"},
		{"as many as given", "{encoding: indented, indent: 4}", "{\n    \"a\": 1\n}"},
		{"one", "{encoding: indented, indent: 1}", "{\n \"a\": 1\n}"},
		{"eight", "{encoding: indented, indent: 8}", "{\n        \"a\": 1\n}"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := write(c.style); got != c.want {
				t.Errorf("written %q, want %q", got, c.want)
			}
		})
	}
}

func TestMachineRefusals(t *testing.T) {
	res := func(r string) string { return machine + "switches: [s]\nresources:\n  - " + r + "\n" }
	ctl := func(c string) string { return strings.Replace(root, "{c: {}}", "{c: "+c+"}", 1) }
	const invalid = "is not a valid machine: "
	const noStatus = invalid + "an answer of no status, or a failure or host off of one that is no error"
	const unknownFill = "a header value or an error argument written as a fill that tyto does not know"
	for _, c := range []struct{ name, body, said string }{
		{"another kind", strings.Replace(root, "Machine", "Family", 1), "is of another kind"},
		{"an unknown field", root + "colour: red\n", "has an unknown field"},
		{"an anchor", root + "identity: &v []\n", "has an anchor"},
		{"no family", strings.Replace(root, "family: plain\n", "", 1), invalid + "no family named"},
		{"a platform tree that is no id", root + "platform: a b\n", invalid + "a platform tree that is no id"},
		{"the old controllers key", strings.Replace(root, "styles:", "controllers:", 1), "has an unknown field"},
		{"the old ctl key", strings.Replace(root, "style: c", "ctl: c", 1), "has an unknown field"},
		{"the old platformID key", root + "platformID: x\n", "has an unknown field"},
		{"the old refused answer", root + "answers: {refused: {status: 401}}\n", "has an unknown field"},
		{"the old kind of an answer", root + "answers: {unauthorized: {status: 401, kind: e}}\n", "has an unknown field"},
		{"the old kind of a failure", root + "failures: [{path: /redfish/v1/x, status: 404, kind: e}]\n",
			"has an unknown field"},
		{"the old kind of host off", root + "hostOff: {dark: [c], kind: e}\n", "has an unknown field"},
		{"the old kind of a missing answer", root + "answers: {missing: [{under: \"\", kind: e}]}\n", "has an unknown field"},
		{"the old kind of a not modified answer", root + "answers: {notModified: {kind: e, paths: []}}\n",
			"has an unknown field"},
		{"the old skew in seconds", skewed("{seconds: 2}"), "has an unknown field"},
		{"the old skew of the answers", root + "answers: {skew: {behind: 2s, of: [c]}}\n", "has an unknown field"},
		{"a skew naming the styles it covers", skewed("{behind: 2s, of: [c]}"), "has an unknown field"},
		{"a skew in bare numbers", skewed("{behind: 2}"), "has a value of the wrong type"},
		{"a skew behind by a negative", skewed("{behind: -2s}"),
			invalid + "a skew that is negative or not in whole seconds"},
		{"a skew spread by a negative", skewed("{spread: -2s}"),
			invalid + "a skew that is negative or not in whole seconds"},
		{"a skew spread over a fraction of a second", skewed("{spread: 1500ms}"),
			invalid + "a skew that is negative or not in whole seconds"},
		{"a skew behind by a fraction of a second", skewed("{behind: 1500ms}"),
			invalid + "a skew that is negative or not in whole seconds"},
		{"a failure's status in octal", root + "failures: [{path: /redfish/v1/x, status: 0620, form: e}]\n",
			invalid + "/failures/0/status: " + yamlread.ErrNumber.Error()},
		{"an ETag's digits with an underscore", ctl("{etag: {digits: 1_6}}"), invalid + "/styles/etag/digits: " +
			yamlread.ErrNumber.Error()},
		{"an unauthorized answer's status in octal", root + "answers: {unauthorized: {status: 0401, form: e}}\n",
			invalid + "/answers/unauthorized/status: " + yamlread.ErrNumber.Error()},
		{"host off's status in octal", root + "hostOff: {dark: [c], status: 0503, form: e}\n",
			invalid + "/hostOff/status: " + yamlread.ErrNumber.Error()},
		{"a failure of no status", root + "failures: [{path: /redfish/v1/x, form: e}]\n", noStatus},
		{"a failure of a success", root + "failures: [{path: /redfish/v1/x, status: 200, form: e}]\n", noStatus},
		{"a failure past 599", root + "failures: [{path: /redfish/v1/x, status: 600, form: e}]\n", noStatus},
		{"host off of no status", root + "hostOff: {dark: [c], form: e}\n", noStatus},
		{"host off of a status below an error", root + "hostOff: {dark: [c], status: 399, form: e}\n", noStatus},
		{"an unauthorized answer of no status", root + "answers: {unauthorized: {form: e}}\n", noStatus},
		{"an unauthorized answer below 100", root + "answers: {unauthorized: {status: 99, form: e}}\n", noStatus},
		{"a top answer past 599", root + "answers: {top: {status: 600, form: e}}\n", noStatus},
		{"the old envelope key", root + "envelope: {code: A., messageId: B., message: m}\n", "has an unknown field"},
		{"the old verbatim key", root + "verbatim: true\n", "has an unknown field"},
		{"a feature declared", root + "has: [relay]\n", "has an unknown field"},
		{"a switch that is no word", root + "switches: [HUNTER2]\n",
			invalid + "more switches than allowed, or one that is not a word"},
		{"a switch named twice", root + "switches: [s, s]\n", invalid + "a switch named twice"},
		{"an identity not of its class", root + "identity: [{class: mac, value: HUNTER2}]\n",
			invalid + "an identity value that is not of its class"},
		{"an identity of a class there is none of", root + "identity: [{class: bogus, value: x}]\n",
			invalid + "an identity value that is not of its class"},
		{"an encoding tyto does not know", ctl("{encoding: zip}"),
			invalid + "an encoding tyto does not know, an indent outside one to eight, or a long content type"},
		{"an indent past eight", ctl("{encoding: indented, indent: 9}"),
			invalid + "an encoding tyto does not know, an indent outside one to eight, or a long content type"},
		{"an indent of none", ctl("{encoding: indented, indent: 0}"),
			invalid + "an encoding tyto does not know, an indent outside one to eight, or a long content type"},
		{"an indent below none", ctl("{encoding: indented, indent: -1}"),
			invalid + "/styles/indent: " + yamlread.ErrNumber.Error()},
		{"an ETag of no digits", ctl("{etag: {digits: 0}}"),
			invalid + "an ETag of no digits or more than a hash has, or weak and not quoted"},
		{"an ETag longer than a hash", ctl("{etag: {digits: 65}}"),
			invalid + "an ETag of no digits or more than a hash has, or weak and not quoted"},
		{"a weak ETag unquoted", ctl("{etag: {digits: 8, weak: true}}"),
			invalid + "an ETag of no digits or more than a hash has, or weak and not quoted"},
		{"a header with no value", ctl("{headers: [[HUNTER2]]}"),
			invalid + "a header that is not a name, a value and at most a mark, each short"},
		{"a fill that no header knows", ctl("{headers: [[X-A, \"${bogus}\"]]}"), invalid + unknownFill},
		{"a fill among other text in a header", ctl("{headers: [[X-A, \"W/${type}\"]]}"), invalid + unknownFill},
		{"a known fill among other text in a header", ctl("{headers: [[X-A, \"a ${length} b\"]]}"),
			invalid + unknownFill},
		{"a fill of the etag in a style that has none", ctl("{headers: [[ETag, \"${etag}\"]]}"), invalid + unknownFill},
		{"a fill an error form is not given: etag", strings.Replace(root, "errors: {e: {}}",
			"errors: {e: {headers: [[X-A, \"${etag}\"]]}}", 1), invalid + unknownFill},
		{"a fill an error form is not given: allow", strings.Replace(root, "errors: {e: {}}",
			"errors: {e: {headers: [[X-A, \"${allow}\"]]}}", 1), invalid + unknownFill},
		{"a fill an error form is not given: link", strings.Replace(root, "errors: {e: {}}",
			"errors: {e: {headers: [[X-A, \"${link}\"]]}}", 1), invalid + unknownFill},
		{"a fill an error form is not given: skewed", strings.Replace(root, "errors: {e: {}}",
			"errors: {e: {headers: [[X-A, \"${skewed}\"]]}}", 1), invalid + unknownFill},
		{"a fill in a header put first", root + "answers: {unauthorized: {status: 401, form: e, first: [[X-A, \"${type}\"]]}}\n",
			invalid + unknownFill},
		{"an empty fill", ctl("{headers: [[X-A, \"${}\"]]}"), invalid + unknownFill},
		{"a fill of the wrong case", ctl("{headers: [[X-A, \"${Type}\"]]}"), invalid + unknownFill},
		{"a fill in the header of an error form", strings.Replace(root, "errors: {e: {}}",
			"errors: {e: {headers: [[X-A, \"${bogus}\", m]]}}", 1), invalid + unknownFill},
		{"a fill in an error argument that is none", root +
			"failures: [{path: /redfish/v1/x, status: 404, form: e, error: {code: A, messageId: B, args: [\"${bogus}\"]}}]\n",
			invalid + unknownFill},
		{"a fill among the text of an error argument that is none", root +
			"failures: [{path: /redfish/v1/x, status: 404, form: e, error: {code: A, messageId: B, args: [\"a ${bogus} b\"]}}]\n",
			invalid + unknownFill},
		{"a fill in the error argument of an answer that is none", root +
			"answers: {unauthorized: {status: 401, form: e, error: {code: A, messageId: B, args: [x, \"${bogus}\"]}}}\n",
			invalid + unknownFill},
		{"a header put first with no value", root + "answers: {unauthorized: {status: 401, form: e, first: [[HUNTER2]]}}\n",
			invalid + "a header put first that is not a name and a value, or an answer longer than allowed"},
		{"an error object written as a list", root + "failures: [{path: /redfish/v1/x, status: 404, form: e, error: [A, B]}]\n",
			"has a value of the wrong type"},
		{"an error object with an unknown field", root +
			"failures: [{path: /redfish/v1/x, status: 404, form: e, error: {code: A, messageId: B, id: C}}]\n",
			"has an unknown field"},
		{"an error of no message", root + "failures: [{path: /redfish/v1/x, status: 404, form: e, error: {code: HUNTER2}}]\n",
			invalid + "an error of no code or message"},
		{"an error of no code", root + "failures: [{path: /redfish/v1/x, status: 404, form: e, error: {messageId: HUNTER2}}]\n",
			invalid + "an error of no code or message"},
		{"a failure in a form not given", root + "failures: [{path: /redfish/v1/x, status: 404, form: page}]\n",
			invalid + "an answer in an error form the machine does not have"},
		{"host off darkening a controller not had", root + "hostOff: {dark: [relay], status: 503, form: e}\n",
			invalid + "host off darkens a controller the machine does not have"},
		{"a controller not had", res("{path: /redfish/v1, style: relay, body: {}}"),
			invalid + "a resource of a style the machine does not have"},
		{"no body", res("{path: /redfish/v1, style: c}"), invalid + "a resource with no body, or more than one"},
		{"two bodies", res("{path: /redfish/v1, style: c, body: {}, text: x}"),
			invalid + "a resource with no body, or more than one"},
		{"a schema with no body", res("{path: /redfish/v1, style: c, build: Thing, version: v1_0_0, text: x}"),
			invalid + "a resource with no body, or more than one"},
		{"a schema that is no name", res("{path: /redfish/v1, style: c, build: thing, version: v1_0_0, body: {}}"),
			invalid + "a resource of no DMTF schema name or version"},
		{"a version that is no version", res("{path: /redfish/v1, style: c, build: Thing, version: \"1.0\", body: {}}"),
			invalid + "a resource of no DMTF schema name or version"},
		{"a collection of no schema", res("{path: /redfish/v1, style: c, collection: {type: a b}}"),
			invalid + "a resource of no DMTF schema name or version"},
		{"a switch not had", res("{path: /redfish/v1, style: c, when: [HUNTER2], body: {}}"),
			invalid + "a condition on a switch the machine does not have"},
		{"a resource whose content type is written empty", res("{path: /redfish/v1, style: c, text: x, contentType: ''}"),
			invalid + "a resource whose content type is written empty"},
		{"a resource outside the service", res("{path: /HUNTER2, style: c, text: x}"),
			invalid + badPath},
		{"a resource with a query", res(`{path: "/redfish/v1?x", style: c, text: x}`),
			invalid + badPath},
		{"a member outside the service", res("{path: /redfish/v1, style: c, collection: {type: X, members: [/HUNTER2]}}"),
			invalid + badPath},
		{"a failure outside the service", root + "failures: [{path: /HUNTER2, status: 404, form: e}]\n",
			invalid + badPath},
		{"an edit outside the service", root +
			"hostOff: {dark: [c], status: 503, form: e, edits: [{path: //x, pointer: /a, value: 1}]}\n",
			invalid + badPath},
		{"a path twice", res("{path: /redfish/v1, style: c, text: x}\n  - {path: /redfish/v1, style: c, when: [s], text: y}"),
			invalid + "a path written twice"},
		{"a failure at a resource's path", res("{path: /redfish/v1, style: c, text: x}") +
			"failures: [{path: /redfish/v1, status: 404, form: e}]\n", invalid + "a path written twice"},
		{"a boolean in capitals", res("{path: /redfish/v1, style: c, body: {n: True}}"),
			invalid + "a boolean not written as JSON writes it"},
		{"a hex number", res("{path: /redfish/v1, style: c, body: {n: 0x10}}"),
			invalid + "a number not written as JSON writes it"},
		{"a signed number", res("{path: /redfish/v1, style: c, body: {n: +1}}"),
			invalid + "a number not written as JSON writes it"},
		{"a bare fraction", res("{path: /redfish/v1, style: c, body: {n: .5}}"),
			invalid + "a number not written as JSON writes it"},
		{"an edit's number not JSON's", root + "hostOff: {dark: [c], status: 503, form: e, edits: [{path: /redfish/v1, " +
			"pointer: /a, value: 0x1}]}\n", invalid + "a number not written as JSON writes it"},
		{"a body that is no object", res("{path: /redfish/v1, style: c, body: [HUNTER2]}"),
			invalid + "a body that is not an object"},
		{"a member named by a list", res("{path: /redfish/v1, style: c, body: {[HUNTER2]: 1}}"),
			invalid + "a member name that is not text"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := roost.ReadMachine([]byte(c.body))
			if err == nil || err.Error() != c.said || !said(err) {
				t.Errorf("ReadMachine = %v, want %q", err, c.said)
			}
		})
	}
	t.Run("the fills each place knows read, in a header and in an error argument", func(t *testing.T) {
		var heads, forms []string
		for _, f := range []string{"type", "length", "etag", "allow", "link", "date", "skewed"} {
			heads = append(heads, "[X-"+f+", \"${"+f+"}\"]")
		}
		for _, f := range []string{"type", "length", "date"} {
			forms = append(forms, "[X-"+f+", \"${"+f+"}\", m]")
		}
		body := strings.Replace(root, "c: {}", "c: {etag: {digits: 8}, headers: ["+strings.Join(heads, ", ")+
			", [X-Text, \"$ {bogus} {type}\"]]}", 1)
		body = strings.Replace(body, "errors: {e: {}}", "errors: {e: {headers: ["+strings.Join(forms, ", ")+"]}}", 1) +
			"failures: [{path: /redfish/v1/x, status: 404, form: e, error: {code: A, messageId: B, " +
			"args: [\"${path}\", \"at ${path} and ${path}\", \"$ {bogus}\", \"${\", \"{path}\"]}}]\n"
		if _, err := roost.ReadMachine([]byte(body)); err != nil {
			t.Errorf("ReadMachine = %v", err)
		}
	})
	t.Run("an answer, a failure and host off at the bounds of their statuses read", func(t *testing.T) {
		body := root + "answers: {unauthorized: {status: 100, form: e}, top: {status: 599, form: e}}\n" +
			"failures: [{path: /redfish/v1/x, status: 400, form: e}, {path: /redfish/v1/y, status: 599, form: e}]\n" +
			"hostOff: {dark: [c], status: 400, form: e}\n"
		if _, err := roost.ReadMachine([]byte(body)); err != nil {
			t.Error(err)
		}
		if _, err := roost.ReadMachine([]byte(strings.Replace(body, "hostOff: {dark: [c], status: 400",
			"hostOff: {dark: [c], status: 599", 1))); err != nil {
			t.Error(err)
		}
	})
	t.Run("one path under conditions no variant meets together reads", func(t *testing.T) {
		body := res("{path: /redfish/v1, style: c, when: [s], text: x}\n"+
			"  - {path: /redfish/v1, style: c, when: [\"!s\"], text: y}") +
			"failures: [{path: /redfish/v1/x, status: 404, form: e, when: [s]}]\n" +
			"hostOff: {dark: [c], status: 503, form: e}\n"
		if _, err := roost.ReadMachine([]byte(strings.Replace(body, "  - {path: /redfish/v1, style: c, when: [\"!s\"], text: y}",
			"  - {path: /redfish/v1/x, style: c, when: [\"!s\"], text: y}", 1))); err != nil {
			t.Errorf("a resource and a failure in no variant together: %v", err)
		}
		if _, err := roost.ReadMachine([]byte(body)); err != nil {
			t.Errorf("one path in two variants: %v", err)
		}
	})
}

// many is a machine of n resources, n failures, n switches and n marks, each its own.
func many(n int) (resources, failures, switches, marks string) {
	var rs, fs, ss, ms []string
	for i := range n {
		rs = append(rs, fmt.Sprintf("  - {path: /redfish/v1/R%d, style: c, text: x}\n", i))
		fs = append(fs, fmt.Sprintf("  - {path: /redfish/v1/F%d, status: 404, form: e}\n", i))
		ss = append(ss, fmt.Sprintf("s%d", i))
		ms = append(ms, fmt.Sprintf("m%d", i))
	}
	return machine + "resources:\n" + strings.Join(rs, ""), root + "failures:\n" + strings.Join(fs, ""),
		root + "switches: [" + strings.Join(ss, ", ") + "]\n",
		machine + "resources:\n  - {path: /redfish/v1, style: c, text: x, marks: [" + strings.Join(ms, ", ") + "]}\n"
}

// Each count is met by a machine at it, and refused one past it, at the real bounds but for a file's nodes.
func TestMachineBounds(t *testing.T) {
	const invalid = "is not a valid machine: "
	reads := func(t *testing.T, at, past, said string) {
		t.Helper()
		if _, err := roost.ReadMachine([]byte(at)); err != nil {
			t.Errorf("at the bound: %v", err)
		}
		if _, err := roost.ReadMachine([]byte(past)); fmt.Sprint(err) != said {
			t.Errorf("one past: %v, want %q", err, said)
		}
	}
	t.Run("a file at the byte bound reads; one a byte longer is refused", func(t *testing.T) {
		// Lowered, as the nodes are below; TestMachineDefaults pins the bound itself.
		defer roost.SetMachineLimits(roost.MachineLimits{File: 1 << 20})()
		reads(t, pad(root, 1<<20), pad(root, 1<<20+1), "is over the byte limit")
	})
	t.Run("a file's nodes at the bound read; one more is refused", func(t *testing.T) {
		// Lowered, as reading millions of nodes takes seconds; TestMachineDefaults pins the bound itself.
		defer roost.SetMachineLimits(roost.MachineLimits{Nodes: 64 << 10})()
		reads(t, nodes(t, 64<<10), nodes(t, 64<<10+1), "takes the nodes over their limit")
	})
	t.Run("a mapping of 16384 entries reads; one of 16385 is refused", func(t *testing.T) {
		wide := func(n int) string {
			var b strings.Builder
			for i := range n {
				fmt.Fprintf(&b, "k%d: 1, ", i)
			}
			return machine + "resources:\n  - {path: /redfish/v1, style: c, body: {" + b.String() + "}}\n"
		}
		reads(t, wide(16<<10), wide(16<<10+1), "has a mapping or sequence too wide")
	})
	t.Run("a body 64 deep reads; one 65 deep is refused", func(t *testing.T) {
		nested := func(depth int) string {
			// The document, its mapping, the resources, the resource and its body are levels 0 to 4.
			body := "{}"
			for range depth - 4 {
				body = "{a: " + body + "}"
			}
			return machine + "resources:\n  - {path: /redfish/v1, style: c, body: " + body + "}\n"
		}
		reads(t, nested(64), nested(65), "is nested too deep")
	})
	at, _, _, _ := many(16 << 10)
	past, _, _, _ := many(16<<10 + 1)
	t.Run("16384 resources read; 16385 are refused", func(t *testing.T) {
		reads(t, at, past, "has a mapping or sequence too wide")
	})
	_, at, _, _ = many(16 << 10)
	_, past, _, _ = many(16<<10 + 1)
	t.Run("16384 failures read; 16385 are refused", func(t *testing.T) {
		reads(t, at, past, "has a mapping or sequence too wide")
	})
	_, _, at, _ = many(16)
	_, _, past, _ = many(17)
	t.Run("16 switches read; 17 are refused", func(t *testing.T) {
		reads(t, at, past, invalid+"more switches than allowed, or one that is not a word")
	})
	_, _, _, at = many(8)
	_, _, _, past = many(9)
	t.Run("8 marks read; 9 are refused", func(t *testing.T) {
		reads(t, at, past, invalid+"more marks than allowed, or a short field that is long")
	})
	t.Run("an error form's body of 4 KiB reads; one a byte longer is refused", func(t *testing.T) {
		form := func(n int) string {
			return strings.Replace(root, "errors: {e: {}}", "errors: {e: {body: "+strings.Repeat("b", n)+"}}", 1)
		}
		reads(t, form(4<<10), form(4<<10+1), invalid+"an answer's body or error object longer than allowed")
	})
	t.Run("an error argument of 256 bytes reads; one of 257 is refused", func(t *testing.T) {
		failure := func(n int) string {
			return root + "failures: [{path: /redfish/v1/x, status: 404, form: e, error: {code: C, messageId: M, args: [" +
				strings.Repeat("a", n) + "]}}]\n"
		}
		reads(t, failure(256), failure(257), invalid+"an answer's body or error object longer than allowed")
		answer := func(n int) string {
			return root + "answers: {top: {status: 501, form: e, error: {code: C, messageId: M, args: [" +
				strings.Repeat("a", n) + "]}}}\n"
		}
		reads(t, answer(256), answer(257),
			invalid+"a header put first that is not a name and a value, or an answer longer than allowed")
	})
	t.Run("a header value of 256 bytes reads; one of 257 is refused", func(t *testing.T) {
		head := func(n int) string {
			return strings.Replace(root, "{c: {}}", "{c: {headers: [[X, "+strings.Repeat("v", n)+"]]}}", 1)
		}
		reads(t, head(256), head(257), invalid+"a header that is not a name, a value and at most a mark, each short")
	})
	t.Run("a short field of 256 bytes reads; one of 257 is refused", func(t *testing.T) {
		allow := func(n int) string {
			return machine + "resources:\n  - {path: /redfish/v1, style: c, text: x, allow: " + strings.Repeat("G", n) + "}\n"
		}
		reads(t, allow(256), allow(257), invalid+"more marks than allowed, or a short field that is long")
	})
}

// read is the names of a roost's machines, read one at a time, or the error reading them.
func read(t *testing.T, dir string) ([]string, error) {
	t.Helper()
	r, err := roost.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var names []string
	return names, r.EachMachine(func(name string, _ *roost.Oracle) error {
		names = append(names, name)
		return nil
	})
}

func TestMachineByName(t *testing.T) {
	open := func(t *testing.T, files map[string]string) *roost.Roost {
		t.Helper()
		r, err := roost.Open(made(t, files))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close() })
		return r
	}
	t.Run("a machine of the roost is read by its name, as it is read among the rest", func(t *testing.T) {
		r := open(t, map[string]string{"machines/m1.yaml": root, "machines/m2.yaml": root + "# two\n"})
		m, err := r.Machine("m2")
		if err != nil || m.Family != "plain" {
			t.Fatalf("Machine(m2) = %v, %v", m, err)
		}
	})
	t.Run("a machine the roost lacks, or a name outside the layout, is refused as missing, quoting nothing", func(t *testing.T) {
		r := open(t, map[string]string{"machines/m1.yaml": root})
		for _, name := range []string{"m9", "../m1", ""} {
			_, err := r.Machine(name)
			if !errors.Is(err, yamlread.ErrMissing) || strings.Contains(fmt.Sprint(err), "..") {
				t.Errorf("Machine(%q) = %v, want it missing", name, err)
			}
		}
	})
	t.Run("a machine that does not read is refused by its file", func(t *testing.T) {
		r := open(t, map[string]string{"machines/m1.yaml": root + "colour: HUNTER2\n"})
		if _, err := r.Machine("m1"); fmt.Sprint(err) != "roost: machines/m1.yaml has an unknown field" {
			t.Errorf("Machine(m1) = %v", err)
		}
	})
}

func TestEachMachine(t *testing.T) {
	t.Run("a roost's machines read one at a time by name, its dotfiles not read; with no directory, none", func(t *testing.T) {
		got, err := read(t, made(t, map[string]string{"machines/m2.yaml": root, "machines/m1.yaml": root,
			"machines/.HUNTER2.yaml": "x"}))
		if err != nil || !slices.Equal(got, []string{"m1", "m2"}) {
			t.Errorf("read %v, %v; want m1 then m2", got, err)
		}
		if got, err := read(t, made(t, nil)); err != nil || len(got) != 0 {
			t.Errorf("no machines directory: %v, %v; want none", got, err)
		}
	})
	t.Run("a machine refused is refused by its file's name, quoting nothing", func(t *testing.T) {
		_, err := read(t, made(t, map[string]string{"machines/m1.yaml": root + "colour: HUNTER2\n"}))
		if want := "roost: machines/m1.yaml has an unknown field"; fmt.Sprint(err) != want {
			t.Errorf("read = %v, want %q", err, want)
		}
	})
	t.Run("a file not of the layout is refused", func(t *testing.T) {
		_, err := read(t, made(t, map[string]string{"machines/HUNTER2.yml": root}))
		if want := "roost: machines is not laid out as a roost: an entry outside the layout"; fmt.Sprint(err) != want {
			t.Errorf("read = %v, want %q", err, want)
		}
	})
	t.Run("256 machines read; 257 are refused", func(t *testing.T) {
		files := map[string]string{}
		for i := range 257 {
			files[fmt.Sprintf("machines/m%03d.yaml", i)] = root
		}
		if _, err := read(t, made(t, files)); fmt.Sprint(err) != "roost: machines holds more entries than allowed" {
			t.Errorf("257 machines: %v", err)
		}
		delete(files, "machines/m256.yaml")
		if got, err := read(t, made(t, files)); err != nil || len(got) != 256 {
			t.Errorf("256 machines: %d, %v", len(got), err)
		}
	})
	// The bounds are lowered to a sixty-fourth of their own, in the same proportions, so that the roost a case writes
	// stays small; TestMachineDefaults pins the bounds themselves.
	t.Run("machines of eight files' bytes in all read; a byte more is refused", func(t *testing.T) {
		defer roost.SetMachineLimits(roost.MachineLimits{File: 512 << 10, Total: 4 << 20, Nodes: 32 << 10,
			RoostNodes: 256 << 10})()
		files := map[string]string{}
		for i := range 7 {
			files[fmt.Sprintf("machines/m%02d.yaml", i)] = pad(root, 512<<10)
		}
		files["machines/y.yaml"] = pad(root, 512<<10-len(root))
		files["machines/z.yaml"] = root
		if _, err := read(t, made(t, files)); err != nil {
			t.Errorf("4 MiB: %v", err)
		}
		files["machines/y.yaml"] = pad(root, 512<<10-len(root)+1)
		if _, err := read(t, made(t, files)); fmt.Sprint(err) != "roost: machines/z.yaml takes the files over their byte limit" {
			t.Errorf("a byte more: %v", err)
		}
	})
	t.Run("machines of eight files' nodes in all read; a node more is refused", func(t *testing.T) {
		defer roost.SetMachineLimits(roost.MachineLimits{File: 512 << 10, Total: 4 << 20, Nodes: 32 << 10,
			RoostNodes: 256 << 10})()
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(root), &doc); err != nil {
			t.Fatal(err)
		}
		small := count(&doc)
		files := map[string]string{}
		for i := range 7 {
			files[fmt.Sprintf("machines/m%02d.yaml", i)] = nodes(t, 32<<10)
		}
		files["machines/y.yaml"] = nodes(t, 32<<10-small)
		files["machines/z.yaml"] = root
		if _, err := read(t, made(t, files)); err != nil {
			t.Errorf("256 Ki nodes: %v", err)
		}
		files["machines/y.yaml"] = nodes(t, 32<<10-small+1)
		if _, err := read(t, made(t, files)); fmt.Sprint(err) != "roost: machines/z.yaml takes the nodes over their limit" {
			t.Errorf("a node more: %v", err)
		}
	})
	t.Run("a link where the machines belong, or to a machine outside, is refused, not followed", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "elsewhere")
		write(t, filepath.Join(out, "m1.yaml"), root)
		dir := made(t, nil)
		if err := os.Symlink(out, filepath.Join(dir, "machines")); err != nil {
			t.Fatal(err)
		}
		if _, err := read(t, dir); fmt.Sprint(err) != "roost: machines is not laid out as a roost: not a directory" {
			t.Errorf("a linked directory: %v", err)
		}
		other := made(t, map[string]string{"machines/.keep": ""})
		if err := os.Symlink(filepath.Join(out, "m1.yaml"), filepath.Join(other, "machines", "m1.yaml")); err != nil {
			t.Fatal(err)
		}
		if err := checks(other); fmt.Sprint(err) != "roost: machines/m1.yaml cannot be read" {
			t.Errorf("a linked file: %v", err)
		}
	})
	t.Run("a FIFO where a machine belongs is refused, not waited on", func(t *testing.T) {
		dir := made(t, map[string]string{"machines/.keep": ""})
		if err := syscall.Mkfifo(filepath.Join(dir, "machines", "m1.yaml"), 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- checks(dir) }()
		select {
		case err := <-done:
			if want := "roost: machines/m1.yaml is not a regular file"; fmt.Sprint(err) != want {
				t.Errorf("Check = %v, want %q", err, want)
			}
		case <-time.After(failsafe):
			t.Fatal("Check waited on the FIFO")
		}
	})
	t.Run("what f refuses stops the read", func(t *testing.T) {
		r, err := roost.Open(made(t, map[string]string{"machines/m1.yaml": root, "machines/m2.yaml": root}))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		stop, seen := errors.New("stop"), 0
		if err := r.EachMachine(func(string, *roost.Oracle) error { seen++; return stop }); !errors.Is(err, stop) || seen != 1 {
			t.Errorf("EachMachine = %v after %d machines, want stop after one", err, seen)
		}
	})
}

func TestCheckMachines(t *testing.T) {
	withTree := platformAt("p1", nil)
	withTree["machines/m1.yaml"] = root + "platform: p1\n"
	withTree["families/plain.yaml"] = "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n"
	if err := checks(made(t, withTree)); err != nil {
		t.Errorf("a machine whose family and platform tree the roost has: %v", err)
	}
	if err := checks(made(t, map[string]string{"machines/m1.yaml": strings.Replace(root, "plain", "dmtf", 1)})); err != nil {
		t.Errorf("a machine of tyto's own baseline: %v", err)
	}
	for _, c := range []struct {
		name  string
		files map[string]string
		said  string
	}{
		{"a family neither has", map[string]string{"machines/m1.yaml": root},
			"roost: machines/m1.yaml names a family the roost and tyto do not have"},
		{"a platform tree the roost lacks", map[string]string{"machines/m1.yaml": strings.Replace(root, "plain", "dmtf", 1) +
			"platform: p1\n"}, "roost: machines/m1.yaml names a platform tree the roost does not have"},
		{"a machine refused", map[string]string{"machines/m1.yaml": "HUNTER2"},
			"roost: machines/m1.yaml has a value of the wrong type"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := checks(made(t, c.files)); fmt.Sprint(err) != c.said {
				t.Errorf("Check = %v, want %q", err, c.said)
			}
		})
	}
}

func TestCapabilities(t *testing.T) {
	files := platformAt("p1", map[string]string{"bundles/b2.yaml": tree["bundles/b1.yaml"],
		"controllers/ctl/L1.yaml": tree["controllers/ctl/L1.yaml"] +
			"capabilities:\n  reset: {}\n  boot-order: {}\n  virtual-media: {protocols: [HTTP]}\n"})
	r, err := roost.Open(made(t, files))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got, err := r.Capabilities("p1"); err != nil || !slices.Equal(got, []string{"boot-order", "reset", "virtual-media"}) {
		t.Errorf("Capabilities = %v, %v; want those the tree names, sorted, once each", got, err)
	}
	if got, err := r.Capabilities("none"); err == nil {
		t.Errorf("a tree the roost lacks: %v", got)
	}
}

func TestMachinePaths(t *testing.T) {
	const refused = "is not a valid machine: " + badPath
	// at is the one place each path is read: a resource, a member, a failure and an edit.
	at := map[string]func(p string) string{
		"resource": func(p string) string { return machine + "resources:\n  - {path: " + p + ", style: c, text: x}\n" },
		"member": func(p string) string {
			return root + "  - {path: /redfish/v1/m, style: c, collection: {type: X, members: [" + p + "]}}\n"
		},
		"failure": func(p string) string { return root + "failures: [{path: " + p + ", status: 404, form: e}]\n" },
		"edit": func(p string) string {
			return root + "hostOff: {dark: [c], status: 503, form: e, edits: [{path: " + p + ", pointer: /a, value: 1}]}\n"
		},
	}
	for _, c := range []struct {
		name, path string
		ok         bool
	}{
		{"a plain path", `/redfish/v1/Systems/1`, true},
		{"an escaped space", `/redfish/v1/a%20b`, true},
		{"an escaped colon", `/redfish/v1/a%3Ab`, true},
		{"a dot inside a name", `/redfish/v1/a.b`, true},
		{"a backslash", `"/redfish/v1/a\\b"`, false},
		{"a space", `"/redfish/v1/a b"`, false},
		{"a non-ASCII letter", `"/redfish/v1/\u00e9"`, false},
		{"an escaped slash", `/redfish/v1/a%2fb`, false},
		{"an escaped slash in capitals", `/redfish/v1/a%2Fb`, false},
		{"an escaped backslash", `/redfish/v1/a%5cb`, false},
		{"an escaped dot", `/redfish/v1/a%2eb`, false},
		{"a dot segment", `/redfish/v1/./x`, false},
		{"a dotdot segment", `/redfish/v1/../x`, false},
		{"a broken escape", `/redfish/v1/%zz`, false},
		{"a trailing slash", `/redfish/v1/x/`, false},
		{"an empty segment", `/redfish/v1//x`, false},
		{"a path over 2 KiB", "/redfish/" + strings.Repeat("a", 2048), false},
	} {
		for place, doc := range at {
			t.Run(place+" of "+c.name, func(t *testing.T) {
				_, err := roost.ReadMachine([]byte(doc(c.path)))
				switch {
				case c.ok && err != nil:
					t.Errorf("ReadMachine = %v, want it read", err)
				case !c.ok && (err == nil || err.Error() != refused || !said(err)):
					t.Errorf("ReadMachine = %v, want %q", err, refused)
				}
			})
		}
	}
}

// A machine read again is read as its file is now, and each reading is the caller's own.
func TestMachineReadAgain(t *testing.T) {
	t.Parallel()
	dir := made(t, map[string]string{"machines/m1.yaml": root + "# read first by " + t.Name() + "\n"})
	r, err := roost.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	first, err := r.Machine("m1")
	if err != nil {
		t.Fatal(err)
	}
	first.Resources[0].Path = "/redfish/v1/changed"
	if again, err := r.Machine("m1"); err != nil || again.Resources[0].Path != "/redfish/v1" {
		t.Errorf("a machine read again (%v) is not its file's after another reading of it was changed", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "machines", "m1.yaml"), []byte(machine+"resources: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Machine("m1"); err == nil {
		t.Error("a machine whose file broke since it was read is read as it was")
	}
}

// Machines read before are charged to a directory's node budget as their first reading was, node for node.
func TestMachinesReadAgainChargeTheBudget(t *testing.T) {
	const n = 300
	one := nodes(t, n) + "# read first by " + t.Name() + "\n"
	r, err := roost.Open(made(t, map[string]string{"machines/m1.yaml": one, "machines/m2.yaml": one}))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	each := func() error { return r.EachMachine(func(string, *roost.Oracle) error { return nil }) }
	restore := roost.SetMachineLimits(roost.MachineLimits{RoostNodes: 2 * n})
	defer restore()
	for _, read := range []string{"first", "again"} {
		if err := each(); err != nil {
			t.Fatalf("machines of %d nodes, read %s within a budget of as many = %v", 2*n, read, err)
		}
	}
	roost.SetMachineLimits(roost.MachineLimits{RoostNodes: 2*n - 1})
	if err := each(); !errors.Is(err, yamlread.ErrNodes) {
		t.Errorf("machines of %d nodes, read again within a budget of one fewer = %v, want %v", 2*n, err, yamlread.ErrNodes)
	}
}

// The bounds a machine is read within, as the roost reference states them.
func TestMachineDefaults(t *testing.T) {
	want := roost.MachineLimits{File: 32 << 20, Total: 256 << 20, Nodes: 2 << 20, RoostNodes: 16 << 20, Width: 16 << 10}
	if got := roost.DefaultMachineLimits(); got != want {
		t.Errorf("machine bounds = %+v, want %+v", got, want)
	}
}

// A machine costs tens of times its bytes to read, not the kilobyte a node that writing its tree out again costs, nor a
// copy of what the memo does not keep.
func TestMachineReadCost(t *testing.T) {
	if roost.RaceDetector {
		t.Skip("the race detector's bookkeeping is counted with what the read allocates")
	}
	var b strings.Builder
	b.WriteString(machine + "resources:\n")
	for i := range 4 << 10 {
		fmt.Fprintf(&b, "  - path: /redfish/v1/Things/%d\n    style: c\n    body:\n", i)
		fmt.Fprintf(&b, "      \"@odata.id\": /redfish/v1/Things/%d\n      \"@odata.type\": \"#Thing.v1_0_0.Thing\"\n", i)
		fmt.Fprintf(&b, "      Id: \"%d\"\n      Name: Synthetic thing %d\n", i, i)
		b.WriteString("      Description: A synthetic thing of the test\n")
		b.WriteString("      Status: {State: Enabled, Health: OK}\n      Parts:\n")
		for j := range 16 {
			fmt.Fprintf(&b, "        - \"@odata.id\": /redfish/v1/Things/%d/Parts/%d\n", i, j)
		}
	}
	data := []byte(b.String())
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := roost.ReadMachine(data)
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; err != nil || n > 48*uint64(len(data)) {
		t.Errorf("a machine of %d bytes: err %v after %d bytes, want nil within %d", len(data), err, n, 48*len(data))
	}
}

// A value left empty in a flow mapping is null, in a machine's body as in a scenario's: the two read one text alike.
func TestNullLeftEmptyAlike(t *testing.T) {
	const empty = "{Status: {Health: }}"
	m, err := roost.ReadMachine([]byte(machine + "resources:\n  - {path: /redfish/v1, style: c, body: " + empty + "}\n"))
	if err != nil {
		t.Fatal(err)
	}
	x, err := m.Expand(nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := roost.ReadScenario([]byte("apiVersion: tyto/v1\nkind: Scenario\nsteps:\n  - session:\n      login: admin\n" +
		"      requests:\n        - {method: PATCH, path: /redfish/v1, body: " + empty + "}\n"))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"Status":{"Health":null}}`
	if got := jsonOf(x.Resources[0].Body); got != want {
		t.Errorf("the machine's body reads %s, want %s", got, want)
	}
	if got := jsonOf(s.Steps[0].Session.Requests[0].Body.V); got != want {
		t.Errorf("the scenario's body reads %s, want %s", got, want)
	}
}

var readsOnce atomic.Int32

// A reading of a file another reading is parsing waits for that parse rather than parsing again, and is given a copy of
// its own.
func TestMachineReadOnce(t *testing.T) {
	// A file of its own each run, which no memo holds.
	data := fmt.Appendf(nil, "%s# read at once, run %d\n", root, readsOnce.Add(1))
	parses, waiting, release := roost.HoldParses(t)
	defer release()
	got := make(chan *roost.Oracle, 3)
	for range 3 {
		go func() {
			m, err := roost.ReadMachine(data)
			if err != nil {
				t.Error(err)
			}
			got <- m
		}()
	}
	for parses.Load() < 1 || waiting() < 2 {
		runtime.Gosched()
	}
	release()
	a, b, c := <-got, <-got, <-got
	if n := parses.Load(); n != 1 {
		t.Fatalf("three readings at once parsed %d times, want once", n)
	}
	if a == nil || b == nil || c == nil || !reflect.DeepEqual(a, b) || !reflect.DeepEqual(b, c) {
		t.Fatal("readings that waited got another machine than the parse's")
	}
	a.Resources[0].Path = "/redfish/v1/changed"
	if b.Resources[0].Path != "/redfish/v1" || c.Resources[0].Path != "/redfish/v1" {
		t.Error("readings of one parse share a machine")
	}
}

// A file dense with nodes, within the byte bound but past the node bound, is refused at the cost of a pass over its
// bytes, not of the hundreds of bytes a node its tree would take to build.
func TestMachineCountedFirst(t *testing.T) {
	if roost.RaceDetector {
		t.Skip("the race detector's bookkeeping is counted with what the read allocates")
	}
	for name, item := range map[string]string{"a list of numbers": "0,", "a mapping of keys left empty": "a,"} {
		open, end := "[", "0]"
		if item == "a," {
			open, end = "{", "a}"
		}
		head := machine + "resources:\n  - {path: /redfish/v1, style: c, body: {d: " + open
		data := []byte(head + strings.Repeat(item, (31<<20-len(head))/2) + end + "}}\n")
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := roost.ReadMachine(data)
		runtime.ReadMemStats(&after)
		if n := after.TotalAlloc - before.TotalAlloc; fmt.Sprint(err) != "takes the nodes over their limit" || n > 1<<20 {
			t.Errorf("%s of %d bytes: %v after %d bytes, want refused for nodes within %d", name, len(data), err, n, 1<<20)
		}
	}
}
