// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/roost"
)

// scHead is the head of a scenario, and scSteps, scReqs and scWait a scenario of steps, of one session's requests, and
// of one wait's request, each a block of the lines the scenario holds under its key.
const scHead = "apiVersion: tyto/v1\nkind: Scenario\n"

func scSteps(steps string) string { return scHead + "steps:\n" + steps }

func scReqs(reqs string) string {
	return scSteps("  - session:\n      login: admin\n      requests:\n" + reqs)
}

func scReq(r string) string { return scReqs("        - " + r + "\n") }

func scExpect(e string) string { return scReq("{method: GET, path: /redfish/v1, expect: " + e + "}") }

func scWait(w string) string { return scSteps("  - wait: " + w + "\n") }

// scClient is a step of the client redfishtool, given the rest of its members in braces.
func scClient(c string) string { return scNamed("redfishtool", c) }

// scNamed is a client step of the name given, and the rest of its members in braces.
func scNamed(name, c string) string {
	return scSteps("  - client: {name: " + name + ", " + strings.TrimPrefix(c, "{") + "\n")
}

// scTool is a client step of the tool given, and the rest of its members in braces.
func scTool(tool, c string) string {
	return scSteps("  - client: {tool: " + tool + ", " + strings.TrimPrefix(c, "{") + "\n")
}

// scTokened is the steps of a scenario after a session request that saves its token as tok.
func scTokened(steps string) string {
	return scReq("{method: GET, path: /redfish/v1, save: [{name: tok, header: X-Auth-Token}]}") +
		strings.TrimPrefix(steps, scHead+"steps:\n")
}

func scOp(o string) string { return scSteps("  - operator: " + o + "\n") }

const scRead = "{method: GET, path: /redfish/v1}"

// A full scenario: every form of every union, and a use of each placeholder.
const scFull = scHead + `needs: [reset, virtual-media, relay]
roles: [manager]
with: {image: "http://media.example.net/os/disk1.iso", order: [a, b], on: true, level: 3, nothing: null}
start: {bundle: b1}
machines:
  media: {start: {bundle: b2}, with: {image: other, order: [c]}}
schedule:
  - {after: 0s, act: machine-ac-restore, body: {feed: "{image}"}}
  - {after: 1h30m, act: machine-ac-loss, body: {feed: a}}
require:
  - {wait: {polls: 1, request: {method: GET, path: "{manager}"}, expect: {at: {/Id: m}}}}
steps:
  - session:
      login: admin
      requests:
        - {method: GET, path: "{manager}/VirtualMedia", save: [{name: slot, at: /Members/0/@odata.id}]}
        - {method: GET, path: "{$slot}", save: [{name: tag, header: ETag}, {name: whole, answer: true}]}
        - {method: GET, path: "{root}/Systems", save: [{name: list, at: /Members}]}
        - {method: POST, path: "{$slot}/Actions/VirtualMedia.InsertMedia", match: "{$slot}",
           body: {Image: "{image}", Order: "{order}", Mixed: "a {level}", N: 1.50, T: [true, null]},
           expect: {outcome: ok, at: {/a: {not: 1}, /b: {oneOf: [x, {source: "post codes"}]}, /c: {same: tag},
           /d: {equal: {not: [1, {a: null}]}}, /e: {equal: [x, 2]}}}}
        - {method: PATCH, path: "{$slot}", match: true, body: {Id: 1}, expect: {status: 204, excludes: ["{$tag}"]}}
        - {method: GET, path: "{item}", each: {in: list, pick: /@odata.id}, expect: {captured: {json: true, except: [/x]}}}
        - {method: GET, path: "{$slot}?$select=Id&$top=1",
           expect: {headers: {ETag: "{$tag}", Location: null}, captured: {head: true}}}
  - session:
      login: {user: root, password: "{image}"}
      requests: [{method: GET, path: /redfish/v1/Systems, expect: {at: {/Members: {has: {"@odata.id": "{$slot}"}}}}}]
  - name: client
    client:
      name: redfishtool
      auth: token
      token: "{$tag}"
      args: [Systems, -I, "1"]
      expect: {exit: nonzero, status: 401, captured: {bytes: "{root}"}}
      save: [{name: second, at: /X-Auth-Token}]
  - client: {name: other, auth: session, login: admin, args: [root], expect: {exit: 0}}
  - operator: {act: machine-firmware, body: {component: bmc, firmware: image, slot: pending, version: "{image}"},
    expect: {status: 409}}
  - operator: {act: machine-os, body: {computer: c, response: delays, delay: 3s}}
  - operator: {act: clock-advance, body: {by: 24h}}
  - wait: {operatorStatus: true, polls: 2, every: 12h, expect: {at: {/x: {same: whole}}}}
  - wait: {polls: 1024, every: 1s, request: {method: GET, path: "{manager}"}, expect: {outcome: ok}}
  - bundle: {bundle: b2}
  - bundle: {bundle: "{level}"}
  - wait: {polls: 2, every: 1s, retry: 16, request: {method: GET, path: "{manager}"}, expect: {outcome: ok}}
`

// isObject says whether v is an object of exactly these members, in this order.
func isObject(v any, names ...string) bool {
	o, ok := v.(roost.Object)
	return ok && slices.EqualFunc(o, names, func(m roost.Member, n string) bool { return m.Name == n })
}

func TestScenarioReads(t *testing.T) {
	s, err := roost.ReadScenario([]byte(scFull))
	if err != nil {
		t.Fatalf("ReadScenario = %v", err)
	}
	if !slices.Equal(s.Needs, []string{"reset", "virtual-media", "relay"}) || !slices.Equal(s.Roles, []string{"manager"}) ||
		len(s.Steps) != 12 || len(s.Require) != 1 || s.Start == nil || s.Start.Bundle != "b1" {
		t.Errorf("the header read as %+v", s)
	}
	if p := s.With["order"]; !p.IsList || !slices.Equal(p.List, []string{"a", "b"}) {
		t.Errorf("a list parameter read as %+v", p)
	}
	if p := s.With["on"]; p.IsList || p.Scalar != true {
		t.Errorf("a boolean parameter read as %+v", p)
	}
	if p := s.With["level"]; p.Scalar != roost.Number("3") {
		t.Errorf("a number parameter read as %+v", p)
	}
	if p := s.With["nothing"]; p.IsList || p.Scalar != nil {
		t.Errorf("a null parameter read as %+v", p)
	}
	if o := s.Machines["media"]; o.Start.Bundle != "b2" || !o.With["order"].IsList {
		t.Errorf("a machine's own values read as %+v", o)
	}
	reqs := s.Steps[0].Session.Requests
	if l := s.Steps[0].Session.Login; !l.Admin || l.User != "" {
		t.Errorf("the administrator's login read as %+v", l)
	}
	if l := s.Steps[1].Session.Login; l.Admin || l.User != "root" || l.Password != "{image}" {
		t.Errorf("a user's login read as %+v", l)
	}
	if m := reqs[3].Match; m.Own || m.Path != "{$slot}" {
		t.Errorf("a match of a path read as %+v", m)
	}
	if m := reqs[4].Match; !m.Own || m.Path != "" {
		t.Errorf("a match of its own read as %+v", m)
	}
	if !reqs[3].Body.Set || reqs[5].Each.In != "list" || reqs[5].Each.Pick != "/@odata.id" {
		t.Errorf("a body or an each read wrong: %+v %+v", reqs[3].Body, reqs[5].Each)
	}
	at := reqs[3].Expect.At
	if at["/a"].Op != "not" || at["/b"].Op != "oneOf" || len(at["/b"].Values) != 2 || at["/c"].Op != "same" ||
		at["/c"].Name != "tag" {
		t.Errorf("the tests of an expect read as %+v", at)
	}
	if d := at["/d"]; d.Op != "equal" || !isObject(d.Value.V, "not") {
		t.Errorf("an equal of an object read as %+v", d)
	}
	if e, ok := at["/e"].Value.V.([]any); at["/e"].Op != "equal" || !ok || len(e) != 2 {
		t.Errorf("an equal of a list read as %+v", at["/e"])
	}
	if h := s.Steps[1].Session.Requests[0].Expect.At["/Members"]; h.Op != "has" || !isObject(h.Value.V, "@odata.id") {
		t.Errorf("a has read as %+v", h)
	}
	if b := reqs[3].Body; !isObject(b.V, "Image", "Order", "Mixed", "N", "T") || b.Bad {
		t.Errorf("a body read as %+v, want its members in the order written", b)
	}
	if o := at["/b"].Values[1]; o.Row != "post codes" || o.Err != "" {
		t.Errorf("a source read as %+v", o)
	}
	if c := reqs[5].Expect.Captured; !c.JSON.Own || c.Bytes.Own || !slices.Equal(c.Except, []string{"/x"}) {
		t.Errorf("a capture check read as %+v", c)
	}
	if h := reqs[6].Expect; reqs[6].Path != "{$slot}?$select=Id&$top=1" || len(h.Headers) != 2 ||
		h.Headers["ETag"] == nil || *h.Headers["ETag"] != "{$tag}" {
		t.Errorf("a query or a header check read as %q, %+v", reqs[6].Path, h.Headers)
	}
	if v, held := reqs[6].Expect.Headers["Location"]; !held || v != nil {
		t.Errorf("a header expected absent read as %v, held %v", v, held)
	}
	if c := reqs[6].Expect.Captured; !c.Head || c.Bytes != (roost.PathRef{}) || c.JSON != (roost.PathRef{}) {
		t.Errorf("a head check alone read as %+v", c)
	}
	c := s.Steps[2]
	if c.Name != "client" || c.Client.Name != "redfishtool" || c.Client.Auth != "token" || c.Client.Expect.Exit != "nonzero" ||
		c.Client.Expect.Captured.Bytes.Path != "{root}" || c.Client.Save[0].At != "/X-Auth-Token" {
		t.Errorf("a client step read as %+v", c)
	}
	if n := s.Steps[3].Client.Name; n != "other" {
		t.Errorf("a client step of another name read as %q", n)
	}
	if o := s.Steps[4].Operator; o.Act != "machine-firmware" || o.Expect == nil || o.Expect.Status != 409 ||
		!isObject(o.Body.V, "component", "firmware", "slot", "version") {
		t.Errorf("an act of an expected status read as %+v", o)
	}
	if o := s.Steps[5].Operator; o.Act != "machine-os" || o.Expect != nil ||
		!isObject(o.Body.V, "computer", "response", "delay") {
		t.Errorf("an act read as %+v", o)
	}
	if w := s.Steps[7].Wait; !w.OperatorStatus || w.Polls != 2 || w.Every != roost.Duration(12*time.Hour) || w.Retry != 0 {
		t.Errorf("a wait read as %+v", w)
	}
	if w := s.Steps[11].Wait; w.Retry != 16 {
		t.Errorf("a wait that makes the step before it again read as %+v", w)
	}
	if b := s.Steps[9].Bundle; b.Bundle != "b2" {
		t.Errorf("a bundle step read as %+v", b)
	}
}

// scRow is a scenario and what reading it is refused with.
type scRow struct{ name, body, why string }

const bad = "is not a valid scenario: "

const pathBad = bad + "a path outside /redfish, or with an empty segment but one trailing slash, a dot segment, " +
	"a backslash or a fragment, or a query that is empty or holds a space, a byte outside printable ASCII or a " +
	"second question mark"

const headBad = bad + "a header check of an answer with no head, or of a name that is no header name or is named twice"

const headValueBad = bad + "a header check of a value that is not printable ASCII, has a space at either end, or is over " +
	"256 bytes"

const requireHeadBad = bad + "a require that checks a head, which nothing was sent to give"

const requireBad = bad + "a require that is not one read of a path, judged once"

const (
	containsKind = "a contains check of an answer that is not a client's or a tool's"
	containsText = "a contains check of more than 64 texts, or of one outside 1 to 256 bytes"
)

const (
	goldenKind = "a golden check of an answer that is not a client's or a tool's"
	goldenName = "a golden of a name that is no name of the layout"
)

const argBad = bad + "an argument over 256 bytes or holding a control byte, an option outside the closed list, or a URL"

// The refusals of a scenario's own, one row for each way of each, each planting HUNTER2 where free text is read.
var scRefusals = []scRow{
	{"no steps", scHead + "needs: [HUNTER2]\nsteps: []\n", bad + "a need this build does not know"},
	{"a feature of a capability's name misspelt", scHead + "needs: [Reset]\nsteps: []\n",
		bad + "a need this build does not know"},
	{"a need twice", scHead + "needs: [reset, reset]\nsteps: []\n", bad + "a need named twice"},
	{"no step at all", scHead, bad + "no steps, or more steps than allowed"},
	{"an arm of desync with no need of it", scHead + "steps:\n  - operator: {act: desync-arm, body: {controller: HUNTER2}}\n",
		bad + "an act that needs a capability the scenario does not need"},
	{"a role that is no name", scHead + "roles: [HUNTER2 x]\nsteps: []\n",
		bad + "more roles than allowed, or one that is not a name, or named twice"},
	{"a role twice", scHead + "roles: [a, a]\nsteps: []\n",
		bad + "more roles than allowed, or one that is not a name, or named twice"},
	{"a role named as root", scHead + "roles: [root]\nsteps: []\n",
		bad + "more roles than allowed, or one that is not a name, or named twice"},
	{"a parameter that is no name", scHead + "with: {HUNTER2 x: 1}\nsteps: []\n",
		bad + "a parameter that is not a name, or is named as a role"},
	{"a parameter named as a role", scHead + "roles: [a]\nwith: {a: HUNTER2}\nsteps: []\n",
		bad + "a parameter that is not a name, or is named as a role"},
	{"a parameter named item", scHead + "with: {item: HUNTER2}\nsteps: []\n",
		bad + "a parameter that is not a name, or is named as a role"},
	{"a parameter of a mapping", scHead + "with: {a: {b: HUNTER2}}\nsteps: []\n", "has a value of the wrong type"},
	{"a list parameter of numbers", scHead + "with: {a: [1]}\nsteps: []\n", "has a value of the wrong type"},
	{"a list parameter of a list", scHead + "with: {a: [[HUNTER2]]}\nsteps: []\n", "has a value of the wrong type"},
	{"a number parameter not as JSON writes it", scHead + "with: {a: 0x10}\nsteps: []\n", "has a value of the wrong type"},
	{"a start bundle that is no id", scHead + "start: {bundle: HUNTER2 x}\nsteps: []\n",
		bad + "a start bundle that is not named by an id"},
	{"a start with switches", scSteps("  - bundle: {bundle: b}\n") + "start: {bundle: b1, on: [s1]}\n", "has an unknown field"},
	{"a machine that is no id", scHead + "machines: {HUNTER2 x: {}}\nsteps: []\n", bad + "a machine that is not named by an id"},
	{"a machine's parameter not declared", scHead + "machines: {m: {with: {HUNTER2: a}}}\nsteps: []\n",
		bad + "a parameter the scenario does not declare, of another kind, or over its limits"},
	{"a machine's parameter of another kind", scHead + "with: {a: x}\nmachines: {m: {with: {a: [HUNTER2]}}}\nsteps: []\n",
		bad + "a parameter the scenario does not declare, of another kind, or over its limits"},
	{"a step name that is no name", scSteps("  - {name: HUNTER2!, bundle: {bundle: b}}\n"), bad +
		"a step name that is not a name"},
	{"a step of no kind", scSteps("  - {name: HUNTER2}\n"), bad + "a step of no kind, or of more than one"},
	{"a step of two kinds", scSteps("  - {operator: {act: clock-advance, body: {by: 1s}}, bundle: {bundle: HUNTER2}}\n"),
		bad + "a step of no kind, or of more than one"},
	{"a step of a kind tyto does not have", scSteps("  - {HUNTER2: {}}\n"), "has an unknown field"},
	{"an operator before the steps",
		scHead + "require:\n  - operator: {act: clock-advance, body: {by: 1s}}\nsteps:\n  - bundle: {bundle: b}\n",
		bad + "a check before the steps that is not a read"},
	{"a write before the steps", scHead +
		"require:\n  - session: {login: admin, requests: [{method: POST, path: /redfish/v1}]}\n" +
		"steps:\n  - bundle: {bundle: b}\n", bad + "a check before the steps that is not a read"},
	{"a session of no login", scSteps("  - session: {requests: [" + scRead + "]}\n"), bad + "a session of no login"},
	{"a login of a user and no password", scSteps("  - session: {login: {user: HUNTER2, password: \"\"}, requests: [" + scRead +
		"]}\n"),
		bad + "a session of no login"},
	{"a login that is neither", scSteps("  - session: {login: HUNTER2, requests: [" + scRead + "]}\n"),
		"has a value of the wrong type"},
	{"a login with a member more", scSteps("  - session: {login: {user: a, password: b, HUNTER2: c}, requests: [" + scRead +
		"]}\n"),
		"has a value of the wrong type"},
	{"a login over its limit", scSteps("  - session: {login: {user: " + strings.Repeat("u", 257) + ", password: b}, requests: [" +
		scRead +
		"]}\n"), bad + "a login over its limits"},
	{"a session of no requests", scSteps("  - session: {login: admin, requests: []}\n"),
		bad + "a session of no requests, or more than allowed"},
	{"a method tyto does not use", scReq("{method: HUNTER2, path: /redfish/v1}"), bad + "a method tyto does not use"},
	{"an each over a name not saved", scReq("{method: GET, path: \"{item}\", each: {in: HUNTER2}}"),
		bad + "an each over a list not saved earlier, or by a pointer that is no pointer"},
	{"an each by a pointer that is none", scReqs("        - {method: GET, path: /redfish/v1, save: [{name: l, at: /a}]}\n" +
		"        - {method: GET, path: \"{item}\", each: {in: l, pick: HUNTER2}}\n"),
		bad + "an each over a list not saved earlier, or by a pointer that is no pointer"},
	{"an each in an each", scReqs("        - {method: GET, path: /redfish/v1, save: [{name: l, at: /a}]}\n" +
		"        - {method: GET, path: \"{item}\", each: {in: l, each: {in: HUNTER2}}}\n"), "has an unknown field"},
	{"an each in a wait's request", scWait("{polls: 1, request: {method: GET, path: /redfish/v1, each: {in: HUNTER2}}, " +
		"expect: {outcome: ok}}"), bad + "a wait's request that is not a plain read"},
	{"a save in a request that repeats", scReqs("        - {method: GET, path: /redfish/v1, save: [{name: l, at: /a}]}\n" +
		"        - {method: GET, path: \"{item}\", each: {in: l}, save: [{name: HUNTER2, at: /b}]}\n"),
		bad + "a save in a request that repeats"},
	{"an item outside an each", scReq("{method: GET, path: \"{item}\"}"), bad + "a placeholder outside the closed set"},
	{"a body on a read", scReq("{method: GET, path: /redfish/v1, body: {a: HUNTER2}}"), bad +
		"a body on a request that takes none"},
	{"a body on a delete", scReq("{method: DELETE, path: /redfish/v1, body: {a: HUNTER2}}"),
		bad + "a body on a request that takes none"},
	{"a body with a number not as JSON writes it", scReq("{method: POST, path: /redfish/v1, body: {a: 0x10}}"),
		bad + "a body that is not JSON as JSON writes it"},
	{"a body with a member name that is no text", scReq("{method: POST, path: /redfish/v1, body: {[HUNTER2]: 1}}"),
		bad + "a body that is not JSON as JSON writes it"},
	{"a brace in a member name", scReq("{method: POST, path: /redfish/v1, body: {\"{root}\": HUNTER2}}"),
		bad + "a brace in a member name"},
	{"a brace that is no placeholder", scReq("{method: POST, path: /redfish/v1, body: {a: \"HUNTER2 {\"}}"),
		bad + "more placeholders than allowed in one text, or a brace that is no placeholder"},
	{"a closing brace alone", scReq("{method: POST, path: /redfish/v1, body: {a: \"HUNTER2}\"}}"),
		bad + "more placeholders than allowed in one text, or a brace that is no placeholder"},
	{"a placeholder in a placeholder", scReq("{method: POST, path: /redfish/v1, body: {a: \"{{root}}HUNTER2\"}}"),
		bad + "more placeholders than allowed in one text, or a brace that is no placeholder"},
	{"a placeholder outside the closed set", scReq("{method: POST, path: /redfish/v1, body: {a: \"{HUNTER2}\"}}"),
		bad + "a placeholder outside the closed set"},
	{"a placeholder of an expression", scReq("{method: POST, path: /redfish/v1, body: {a: \"{root+HUNTER2}\"}}"),
		bad + "more placeholders than allowed in one text, or a brace that is no placeholder"},
	{"a saved name used before it is saved", scReq("{method: POST, path: /redfish/v1, body: {a: \"{$HUNTER2}\"}}"),
		bad + "a placeholder outside the closed set"},
	{"a request's own save used by itself", scReq("{method: GET, path: \"{$HUNTER2}\", save: [{name: HUNTER2, at: /a}]}"),
		bad + "a placeholder outside the closed set"},
	{"a role not named in roles", scReq("{method: GET, path: \"{manager}\"}"), bad + "a placeholder outside the closed set"},
	{"a list parameter in the middle of a text", scHead + "with: {l: [a]}\nsteps:\n  - session:\n      login: admin\n" +
		"      requests: [{method: POST, path: /redfish/v1, body: {a: \"HUNTER2 {l}\"}}]\n",
		bad + "a list parameter in the middle of a text"},
	{"a list parameter in a path", scHead + "with: {l: [HUNTER2]}\nsteps:\n  - session:\n      login: admin\n" +
		"      requests: [{method: GET, path: \"{l}\"}]\n", bad + "a list parameter in the middle of a text"},
	{"a path outside the service", scReq("{method: GET, path: /HUNTER2}"),
		pathBad},
	{"a path of no bytes", scReq("{method: GET, path: \"\"}"), bad + "a path of no bytes, or over 2 KiB"},
	{"a path with an empty query", scReq("{method: GET, path: \"/redfish/v1?\"}"), pathBad},
	{"a query with a space", scReq("{method: GET, path: \"/redfish/v1?a=HUNTER2 b\"}"), pathBad},
	{"a query with a second question mark", scReq("{method: GET, path: \"/redfish/v1?a=HUNTER2?b\"}"), pathBad},
	{"a query with a fragment", scReq("{method: GET, path: \"/redfish/v1?a=HUNTER2#b\"}"), pathBad},
	{"a query with a byte outside ASCII", scReq("{method: GET, path: \"/redfish/v1?a=HUNTER2\\u00e9\"}"), pathBad},
	{"a query with a control byte", scReq("{method: GET, path: \"/redfish/v1?a=HUNTER2\\x7f\"}"), pathBad},
	{"a query after a path that is bad", scReq("{method: GET, path: \"/redfish/v1/../HUNTER2?a=1\"}"), pathBad},
	{"a query in a wait's path",
		scWait("{request: {method: GET, path: \"/redfish/v1?HUNTER2 x\"}, polls: 1, expect: {status: 200}}"), pathBad},
	{"a query over the length of a path", scReq("{method: GET, path: \"/redfish/v1?" + strings.Repeat("a", 2048) + "\"}"),
		bad + "a path of no bytes, or over 2 KiB"},
	{"a match path with a bad query", scReq("{method: PATCH, path: /redfish/v1, match: \"/redfish/v1?HUNTER2 x\", body: {a: 1}}"),
		pathBad},
	{"a header check of a client", scClient("{auth: basic, args: [root], expect: {headers: {ETag: HUNTER2}}}"), headBad},
	{"a header check of the status", scWait("{operatorStatus: true, polls: 1, expect: {headers: {ETag: HUNTER2}}}"), headBad},
	{"a header name with a space", scExpect("{headers: {\"HUNTER2 x\": a}}"), headBad},
	{"a header name with a colon", scExpect("{headers: {\"HUNTER2:\": a}}"), headBad},
	{"a header name of no letters first", scExpect("{headers: {\"-HUNTER2\": a}}"), headBad},
	{"a header name over 64 bytes", scExpect("{headers: {" + strings.Repeat("H", 65) + ": a}}"), headBad},
	{"a header named twice in two cases", scExpect("{headers: {ETag: HUNTER2, etag: HUNTER2}}"), headBad},
	{"a header value that is a number", scExpect("{headers: {Retry-After: 5}}"), "has a value of the wrong type"},
	{"a header value that is a list", scExpect("{headers: {Retry-After: [HUNTER2]}}"), "has a value of the wrong type"},
	{"a header value with a control byte", scExpect("{headers: {ETag: \"HUNTER2\\n\"}}"), headValueBad},
	{"a header value outside ASCII", scExpect("{headers: {ETag: \"HUNTER2\\u00e9\"}}"), headValueBad},
	{"a header value with a space before it", scExpect("{headers: {ETag: \" HUNTER2\"}}"), headValueBad},
	{"a header value with a space after it", scExpect("{headers: {ETag: \"HUNTER2 \"}}"), headValueBad},
	{"a header value over 256 bytes", scExpect("{headers: {ETag: " + strings.Repeat("x", 257) + "}}"), headValueBad},
	{"a header value that names a saved name not yet saved", scExpect("{headers: {ETag: \"{$HUNTER2}\"}}"),
		bad + "a placeholder outside the closed set"},
	{"a head capture check of a client",
		scClient("{auth: basic, args: [root], expect: {captured: {bytes: /redfish/v1, head: true}}}"), bad + capture},
	{"a head capture check of the status", scWait("{operatorStatus: true, polls: 1, expect: {captured: {head: true}}}"),
		bad + capture},
	{"a head capture check with an except of no JSON", scExpect("{captured: {head: true, except: [/a]}}"), bad + capture},
	{"a head capture check of a path outside the service", scExpect("{captured: {json: HUNTER2, head: true}}"), pathBad},
	{"a require that checks a header", scHead + "require:\n  - wait: {request: {method: GET, path: /redfish/v1}, polls: 1, " +
		"expect: {headers: {ETag: HUNTER2}}}\nsteps:\n  - bundle: {bundle: HUNTER2}\n", requireHeadBad},
	{"a require that checks the capture's head", scHead + "require:\n  - wait: {request: {method: GET, path: /redfish/v1}, " +
		"polls: 1, expect: {captured: {head: true}}}\nsteps:\n  - bundle: {bundle: HUNTER2}\n", requireHeadBad},
	{"a path with a fragment", scReq("{method: GET, path: \"/redfish/v1#HUNTER2\"}"),
		pathBad},
	{"a path with a dot segment", scReq("{method: GET, path: /redfish/./HUNTER2}"),
		pathBad},
	{"a path with a dot-dot segment after a placeholder", scReq("{method: GET, path: \"{root}/../HUNTER2\"}"),
		pathBad},
	{"a path with an encoded dot segment", scReq("{method: GET, path: /redfish/%2e%2E/HUNTER2}"),
		pathBad},
	{"a path with a bad escape", scReq("{method: GET, path: /redfish/%zz}"),
		pathBad},
	{"a path with an empty segment", scReq("{method: GET, path: \"/redfish//HUNTER2\"}"),
		pathBad},
	{"a path with a space", scReq("{method: GET, path: \"/redfish/HUNTER2 x\"}"),
		pathBad},
	{"a path past ASCII", scReq("{method: GET, path: \"/redfish/\\u00e9HUNTER2\"}"),
		pathBad},
	{"a match of a path outside the service", scReq("{method: POST, path: /redfish/v1, match: HUNTER2}"),
		pathBad},
	{"a match of false", scReq("{method: POST, path: /redfish/v1, match: false}"), "has a value of the wrong type"},
	{"an expect of no checks", scExpect("{}"), bad + "an expect of no checks, or more than allowed"},
	{"an outcome tyto does not know", scExpect("{outcome: HUNTER2}"),
		bad + "an outcome, status or exit that is not one of its answer's"},
	{"the old outcome read", scExpect("{outcome: read}"), bad + "an outcome, status or exit that is not one of its answer's"},
	{"the old outcome effect", scExpect("{outcome: effect}"), bad + "an outcome, status or exit that is not one of its answer's"},
	{"the old outcome notFound", scExpect("{outcome: notFound}"),
		bad + "an outcome, status or exit that is not one of its answer's"},
	{"an outcome and a status", scExpect("{outcome: ok, status: 200}"),
		bad + "an outcome, status or exit that is not one of its answer's"},
	{"a status below 100", scExpect("{status: 99}"), bad + "an outcome, status or exit that is not one of its answer's"},
	{"a status above 599", scExpect("{status: 600}"), bad + "an outcome, status or exit that is not one of its answer's"},
	{"a status of zero written out", scExpect("{status: 0}"), bad + "an outcome, status or exit that is not one of its answer's"},
	{"a status of zero beside an exit", scClient("{auth: basic, args: [root], expect: {exit: 0, status: 0}}"),
		bad + "an outcome, status or exit that is not one of its answer's"},
	{"a status of text", scExpect("{status: HUNTER2}"), "has a value of the wrong type"},
	{"an exit of a Redfish answer", scExpect("{exit: 0}"), bad + "an outcome, status or exit that is not one of its answer's"},
	{"a client of no name", scSteps("  - client: {auth: basic, args: [root]}\n"),
		bad + "a client of no name, or of a name that is not one"},
	{"a client of a name that is no name", scNamed("\"a b\"", "{auth: basic, args: [root]}"),
		bad + "a client of no name, or of a name that is not one"},
	{"a client of a name over its length", scNamed(strings.Repeat("c", 65), "{auth: basic, args: [root]}"),
		bad + "a client of no name, or of a name that is not one"},
	{"a client of both a name and a tool", scSteps("  - client: {name: redfishtool, tool: t, auth: basic, args: [root]}\n"),
		bad + "a client of both a name and a tool"},
	{"a tool of a name that is no name", scTool("\"a b\"", "{auth: basic, args: [root]}"),
		bad + "a client of no name, or of a name that is not one"},
	{"a tool of a name over its length", scTool(strings.Repeat("c", 65), "{auth: basic, args: [root]}"),
		bad + "a client of no name, or of a name that is not one"},
	{"a tool argument that holds a URL", scTool("t", "{auth: basic, args: [--url=http://HUNTER2]}"), argBad},
	{"a tool argument over 256 bytes", scTool("t", "{auth: basic, args: [-"+strings.Repeat("a", 256)+"]}"), argBad},
	{"a tool token that leads with a dash", scTool("t", "{auth: token, token: -HUNTER2, args: [x]}"), argBad},
	{"a tool of no arguments", scTool("t", "{auth: basic, args: []}"),
		bad + "a client run of no arguments, or more than allowed"},
	{"a tool of an authentication this build does not know", scTool("t", "{auth: HUNTER2, args: [x]}"),
		bad + "an authentication this build does not know"},
	{"a tool of a placeholder outside the set", scTool("t", "{auth: basic, args: [\"{HUNTER2}\"]}"),
		bad + "a placeholder outside the closed set"},
	{"a contains check of a Redfish answer", scExpect("{contains: [a]}"), bad + containsKind},
	{"a golden check of a Redfish answer", scExpect("{golden: g}"), bad + goldenKind},
	{"a golden check of a wait's Redfish answer", scWait("{request: " + scRead + ", polls: 1, expect: {golden: g}}"),
		bad + goldenKind},
	{"a golden check of an operator status", scWait("{operatorStatus: true, polls: 1, expect: {golden: g}}"),
		bad + goldenKind},
	{"a golden of a path", scTool("t", "{auth: basic, args: [x], expect: {golden: ../g}}"), bad + goldenName},
	{"a golden of a name over 128 bytes",
		scTool("t", "{auth: basic, args: [x], expect: {golden: "+strings.Repeat("g", 129)+"}}"), bad + goldenName},
	{"a golden of a placeholder", scTool("t", "{auth: basic, args: [x], expect: {golden: \"{root}\"}}"), bad + goldenName},
	{"a contains check of an operator status", scWait("{operatorStatus: true, polls: 1, expect: {contains: [a]}}"),
		bad + containsKind},
	{"a contains check of a wait's Redfish answer",
		scWait("{request: " + scRead + ", polls: 1, expect: {contains: [a]}}"), bad + containsKind},
	{"a contains text of no bytes", scClient("{auth: basic, args: [root], expect: {contains: [\"\"]}}"), bad + containsText},
	{"a contains text over 256 bytes",
		scTool("t", "{auth: basic, args: [x], expect: {contains: ["+strings.Repeat("c", 257)+"]}}"), bad + containsText},
	{"65 contains texts", scTool("t", "{auth: basic, args: [x], expect: {contains: ["+strings.Join(each(65, "c"), ", ")+"]}}"),
		bad + containsText},
	{"a contains text of a placeholder outside the set",
		scTool("t", "{auth: basic, args: [x], expect: {contains: [\"{HUNTER2}\"]}}"),
		bad + "a placeholder outside the closed set"},
	{"a contains of no text, alone", scTool("t", "{auth: basic, args: [x], expect: {contains: []}}"),
		bad + "an expect of no checks, or more than allowed"},
	{"a contains of text, not a list", scTool("t", "{auth: basic, args: [x], expect: {contains: HUNTER2}}"),
		"has a value of the wrong type"},
	{"the old client step", scSteps("  - redfishtool: {auth: basic, args: [root]}\n"), "has an unknown field"},
	{"the files check that once was", scTool("t", "{auth: basic, args: [x], expect: {files: [{path: a, is: file}]}}"),
		"has an unknown field"},
	{"an exit that is neither", scClient("{auth: basic, args: [root], expect: {exit: HUNTER2}}"),
		bad + "an outcome, status or exit that is not one of its answer's"},
	{"an outcome of a client's answer", scClient("{auth: basic, args: [root], expect: {outcome: ok}}"),
		bad + "an outcome, status or exit that is not one of its answer's"},
	{"an outcome of the status", scWait("{operatorStatus: true, polls: 1, expect: {outcome: HUNTER2}}"),
		bad + "an outcome, status or exit that is not one of its answer's"},
	{"a pointer that is none", scExpect("{at: {HUNTER2: 1}}"), bad + "a pointer that is no pointer"},
	{"a pointer with a bad escape", scExpect("{at: {/a~2HUNTER2: 1}}"), bad + "a pointer that is no pointer"},
	{"a pointer with a brace", scExpect("{at: {\"/{root}\": 1}}"), bad + "a pointer that is no pointer"},
	{"a test with two operators", scExpect("{at: {/a: {not: 1, has: HUNTER2}}}"), "has a value of the wrong type"},
	{"a test with an operator and a member", scExpect("{at: {/a: {not: 1, b: HUNTER2}}}"), "has a value of the wrong type"},
	{"a test of a literal object", scExpect("{at: {/a: {HUNTER2: 1}}}"), "has a value of the wrong type"},
	{"a test of a literal object that mentions a test word as a value", scExpect("{at: {/a: {note: not}}}"),
		"has a value of the wrong type"},
	{"a test of a bare list", scExpect("{at: {/a: [1, 2]}}"), "has a value of the wrong type"},
	{"a test of a bare list of words", scExpect("{at: {/a: [not, 1]}}"), "has a value of the wrong type"},
	{"a test of an empty mapping", scExpect("{at: {/a: {}}}"), "has a value of the wrong type"},
	{"an equal with a member more", scExpect("{at: {/a: {equal: 1, b: HUNTER2}}}"), "has a value of the wrong type"},
	{"an equal of a value not as JSON writes it", scExpect("{at: {/a: {equal: 0x10}}}"),
		bad + "a value that is not JSON as JSON writes it"},
	{"a oneOf of a scalar", scExpect("{at: {/a: {oneOf: HUNTER2}}}"), "has a value of the wrong type"},
	{"a oneOf of none", scExpect("{at: {/a: {oneOf: []}}}"), bad + "a oneOf of no values, or of more than allowed"},
	{"a same of a name not saved", scExpect("{at: {/a: {same: HUNTER2}}}"), bad + "a same of a name saved by no earlier step"},
	{"a same of a list", scExpect("{at: {/a: {same: [HUNTER2]}}}"), "has a value of the wrong type"},
	{"a oneOf of a mapping that is no source", scExpect("{at: {/a: {oneOf: {a: 1}}}}"), "has a value of the wrong type"},
	{"a oneOf of a source of a name with a brace", scExpect("{at: {/a: {oneOf: {source: \"HUNTER2 {\"}}}}"),
		bad + "a source that is not the name of a row"},
	{"a oneOf of a source with a member more", scExpect("{at: {/a: {oneOf: {source: row, HUNTER2: 1}}}}"),
		bad + "a source that is not the name of a row"},
	{"a source of a name with a brace", scExpect("{at: {/a: {source: \"HUNTER2 {\"}}}"),
		bad + "a source that is not the name of a row"},
	{"a source with a member more", scExpect("{at: {/a: {source: row, HUNTER2: 1}}}"),
		bad + "a source that is not the name of a row"},
	{"a source of a number", scExpect("{at: {/a: {source: 1}}}"), bad + "a source that is not the name of a row"},
	{"a value not as JSON writes it", scExpect("{at: {/a: 0x10}}"), bad + "a value that is not JSON as JSON writes it"},
	{"a value with a placeholder outside the set", scExpect("{at: {/a: {has: \"{HUNTER2}\"}}}"),
		bad + "a placeholder outside the closed set"},
	{"an excluded text of no bytes", scExpect("{excludes: [\"\"]}"), bad + "an excluded text of no bytes, or over 256"},
	{"an excluded text over 256 bytes", scExpect("{excludes: [" + strings.Repeat("x", 257) + "]}"),
		bad + "an excluded text of no bytes, or over 256"},
	{"a capture check of neither", scExpect("{captured: {}}"), bad + capture},
	{"a capture check of both", scExpect("{captured: {bytes: true, json: true}}"), bad + capture},
	{"a capture check of bytes with an except", scExpect("{captured: {bytes: true, except: [/a]}}"), bad + capture},
	{"a capture check of the status", scWait("{operatorStatus: true, polls: 1, expect: {captured: {json: HUNTER2}}}"),
		bad + capture},
	{"a capture check of a client with no path", scClient("{auth: basic, args: [root], expect: {captured: {json: true}}}"),
		bad + "a capture check of a client's answer with no path"},
	{"a capture check of a path outside the service", scExpect("{captured: {json: HUNTER2}}"),
		pathBad},
	{"a capture check except that is no pointer", scExpect("{captured: {json: true, except: [HUNTER2]}}"),
		bad + "an except that is no pointer, or more than allowed"},
	{"a capture check of a number", scExpect("{captured: {json: 1}}"), "has a value of the wrong type"},
	{"a save of a name that is none", scReq("{method: GET, path: /redfish/v1, save: [{name: HUNTER2 x, at: /a}]}"),
		bad + "a saved name that is no name, or taken, or more names than allowed"},
	{"a save of a name twice",
		scReqs("        - {method: GET, path: /redfish/v1, save: [{name: a, at: /a}, {name: HUNTER2, at: /b}]}\n" +
			"        - {method: GET, path: /redfish/v1, save: [{name: HUNTER2, at: /c}]}\n"),
		bad + "a saved name that is no name, or taken, or more names than allowed"},
	{"a save of no form", scReq("{method: GET, path: /redfish/v1, save: [{name: HUNTER2}]}"),
		bad + "a save of no form or more than one, of a pointer that is no pointer, or of a header not kept"},
	{"a save of two forms", scReq("{method: GET, path: /redfish/v1, save: [{name: HUNTER2, at: /a, answer: true}]}"),
		bad + "a save of no form or more than one, of a pointer that is no pointer, or of a header not kept"},
	{"a save at a pointer that is none", scReq("{method: GET, path: /redfish/v1, save: [{name: a, at: HUNTER2}]}"),
		bad + "a save of no form or more than one, of a pointer that is no pointer, or of a header not kept"},
	{"a save of a header not kept", scReq("{method: GET, path: /redfish/v1, save: [{name: a, header: HUNTER2}]}"),
		bad + "a save of no form or more than one, of a pointer that is no pointer, or of a header not kept"},
	{"a save of a header of a client", scClient("{auth: basic, args: [root], save: [{name: a, header: ETag}]}"),
		bad + "a save of no form or more than one, of a pointer that is no pointer, or of a header not kept"},
	{"an authentication this build does not know", scClient("{auth: HUNTER2, args: [root]}"),
		bad + "an authentication this build does not know"},
	{"a token with basic", scClient("{auth: basic, token: HUNTER2, args: [root]}"),
		bad + "a token with a login or another authentication, or a token authentication with none"},
	{"a token authentication with no token", scClient("{auth: token, args: [root]}"),
		bad + "a token with a login or another authentication, or a token authentication with none"},
	{"a token authentication with a login", scClient("{auth: token, token: HUNTER2, login: admin, args: [root]}"),
		bad + "a token with a login or another authentication, or a token authentication with none"},
	{"a client run of no arguments", scClient("{auth: basic, args: []}"), bad +
		"a client run of no arguments, or more than allowed"},
	{"an empty argument", scClient("{auth: basic, args: [root, \"\"]}"), bad + "an empty argument"},
	{"an argument over 256 bytes", scClient("{auth: basic, args: [" + strings.Repeat("a", 257) + "]}"),
		argBad},
	{"an argument that sets the address", scClient("{auth: basic, args: [-r, HUNTER2]}"),
		argBad},
	{"an argument that sets the address, attached", scClient("{auth: basic, args: [-rHUNTER2]}"),
		argBad},
	{"an argument that sets the login", scClient("{auth: basic, args: [-u, HUNTER2]}"),
		argBad},
	{"an argument that sets the password", scClient("{auth: basic, args: [-p, HUNTER2]}"),
		argBad},
	{"an argument that sets the authentication", scClient("{auth: basic, args: [-A, HUNTER2]}"),
		argBad},
	{"an argument that sets the token", scClient("{auth: basic, args: [-t, HUNTER2]}"),
		argBad},
	{"an argument that sets the certificate check", scClient("{auth: basic, args: [-S, HUNTER2]}"),
		argBad},
	{"an argument that sets the timeout", scClient("{auth: basic, args: [-T, HUNTER2]}"),
		argBad},
	{"an argument that sets the configuration", scClient("{auth: basic, args: [-c, HUNTER2]}"),
		argBad},
	{"a long option", scClient("{auth: basic, args: [--rhost=HUNTER2]}"),
		argBad},
	{"a token that sets an option", scClient("{auth: token, token: -rHUNTER2, args: [root]}"),
		argBad},
	{"a login of a client over its limit", scClient("{auth: basic, login: {user: " + strings.Repeat("u", 257) +
		", password: b}, args: [root]}"), bad + "a login over its limits"},
	{"a clustered option that sets the address", scClient("{auth: basic, args: [-vrHUNTER2]}"), argBad},
	{"a clustered option that sets the configuration", scClient("{auth: basic, args: [-vc/HUNTER2]}"), argBad},
	{"an option that takes a value, attached", scClient("{auth: basic, args: [-IHUNTER2]}"), argBad},
	{"an option outside the closed list", scClient("{auth: basic, args: [-W, HUNTER2]}"), argBad},
	{"a control byte in an argument", scClient("{auth: basic, args: [\"HUNTER2\\x01\"]}"), argBad},
	{"a delete byte in a tool's argument", scTool("t", "{auth: basic, args: [\"HUNTER2\\x7f\"]}"), argBad},
	{"a saved session token in a client's arguments", scTokened(scClient("{auth: basic, args: [\"{$tok}\"]}")),
		bad + "a saved session token in a client's arguments"},
	{"a saved session token inside a tool's argument", scTokened(scTool("t", "{auth: basic, args: [\"--t={$tok}\"]}")),
		bad + "a saved session token in a client's arguments"},
	{"an option of one dash", scClient("{auth: basic, args: [-]}"), argBad},
	{"a positional that is a URL", scClient("{auth: basic, args: [raw, GET, \"http://HUNTER2/x\"]}"), argBad},
	{"a positional that is a URL of another scheme", scClient("{auth: basic, args: [raw, GET, \"ftp://HUNTER2\"]}"),
		argBad},
	{"a path with an encoded slash", scReq("{method: GET, path: /redfish/v1/a%2Fb}"), pathBad},
	{"a path with an encoded backslash", scReq("{method: GET, path: /redfish/v1/a%5cb}"), pathBad},
	{"a path with an encoded dot", scReq("{method: GET, path: /redfish/v1/%2e%2E/x}"), pathBad},
	{"a path ending in a backslash", scReq("{method: GET, path: /redfish/\\}"), pathBad},
	{"a path with a backslash inside a segment", scReq("{method: GET, path: /redfish/a\\b}"), pathBad},
	{"a placeholder followed by a backslash", scHead + "roles: [m]\nsteps:\n  - session: {login: admin, requests: [" +
		"{method: GET, path: \"{m}\\\\\"}]}\n", pathBad},
	{"a path of two trailing slashes", scReq("{method: GET, path: /redfish/v1/Systems/1//}"), pathBad},
	{"a path of nothing but slashes after the root", scReq("{method: GET, path: /redfish//}"), pathBad},
	{"a path with an empty segment in the middle", scReq("{method: GET, path: /redfish//x}"), pathBad},
	{"a path of a dot segment and a trailing slash", scReq("{method: GET, path: /redfish/v1/./}"), pathBad},
	{"a path of an encoded dot segment and a trailing slash", scReq("{method: GET, path: /redfish/v1/%2e/}"), pathBad},
	{"a placeholder that could add a second slash", scHead + "roles: [m]\nsteps:\n  - session: {login: admin, requests: [" +
		"{method: GET, path: \"{m}//\"}]}\n", pathBad},
	{"a require that is a session", scHead + "require:\n  - session: {login: admin, requests: [" + scRead + "]}\nsteps:\n" +
		"  - bundle: {bundle: HUNTER2}\n", requireBad},
	{"a require that waits on the status", scHead +
		"require:\n  - wait: {operatorStatus: true, polls: 1, expect: {at: {/a: 1}}}\nsteps:\n" +
		"  - bundle: {bundle: HUNTER2}\n", requireBad},
	{"a require that polls twice", scHead + "require:\n  - wait: {polls: 2, every: 1s, request: " + scRead +
		", expect: {outcome: ok}}\n" +
		"steps:\n  - bundle: {bundle: HUNTER2}\n", requireBad},
	{"data that is not JSON as JSON writes it", scClient("{auth: basic, args: [raw, POST, /redfish/v1], data: {a: 0x1F}}"),
		bad + "a body that is not JSON as JSON writes it"},
	{"data with a saved name used before it is saved",
		scClient("{auth: basic, args: [raw, PATCH, /redfish/v1/Plain], data: {Id: \"{$HUNTER2}\"}}"),
		bad + "a placeholder outside the closed set"},
	{"data with a placeholder outside the closed set",
		scClient("{auth: basic, args: [raw, POST, /redfish/v1], data: {a: \"{HUNTER2}\"}}"),
		bad + "a placeholder outside the closed set"},
	{"an act that is no operation id", scOp("{act: HUNTER2, body: {}}"), bad + "an act that is not an operation id"},
	{"an act of another case", scOp("{act: Clock-Advance, body: {}}"), bad + "an act that is not an operation id"},
	{"an act of no body", scOp("{act: clock-advance}"), bad + "an act of no body, or of one that is not an object"},
	{"an act of a body that is a string", scOp("{act: clock-advance, body: HUNTER2}"),
		bad + "an act of no body, or of one that is not an object"},
	{"an act of a body that is a list", scOp("{act: clock-advance, body: [HUNTER2]}"),
		bad + "an act of no body, or of one that is not an object"},
	{"an act of a body that is null", scOp("{act: clock-advance, body: null}"),
		bad + "an act of no body, or of one that is not an object"},
	{"an act of a body that is not JSON", scOp("{act: clock-advance, body: {a: 0x1F}}"),
		bad + "an act of no body, or of one that is not an object"},
	{"an act of a placeholder outside the set", scOp("{act: machine-button, body: {computer: \"{HUNTER2}\"}}"),
		bad + "a placeholder outside the closed set"},
	{"an act of a list parameter in the middle of a text", scHead + "with: {l: [a]}\nsteps:\n" +
		"  - operator: {act: machine-button, body: {computer: \"x{l}\"}}\n", bad + "a list parameter in the middle of a text"},
	{"an act of a brace in a member name", scOp("{act: machine-button, body: {\"{HUNTER2\": a}}"),
		bad + "a brace in a member name"},
	{"an act of a body over 64 KiB", scOp("{act: machine-button, body: {computer: " + strings.Repeat("a", 64<<10) + "}}"),
		bad + "a body over 64 KiB as encoded"},
	{"an act of the old fields", scOp("{act: machine-button, computer: HUNTER2}"), "has an unknown field"},
	{"an act of an outcome", scOp("{act: machine-button, body: {}, expect: {outcome: refused}}"), "has an unknown field"},
	{"an act expected to answer under 100", scOp("{act: machine-button, body: {}, expect: {status: 99}}"),
		bad + "an act expected to answer a status that is none"},
	{"an act expected to answer over 599", scOp("{act: machine-button, body: {}, expect: {status: 600}}"),
		bad + "an act expected to answer a status that is none"},
	{"the old wait on the status", scWait("{polls: 1, status: true, expect: {at: {/a: 1}}}"), "has an unknown field"},
	{"a wait of a request and a status",
		scWait("{polls: 1, operatorStatus: true, request: " + scRead + ", expect: {outcome: ok}}"),
		bad + "a wait of a request and a status, or of neither, or of no expect"},
	{"a wait of neither", scWait("{polls: 1, expect: {at: {/a: HUNTER2}}}"),
		bad + "a wait of a request and a status, or of neither, or of no expect"},
	{"a wait with no expect", scWait("{polls: 1, request: " + scRead + "}"),
		bad + "a wait of a request and a status, or of neither, or of no expect"},
	{"a wait of no polls", scWait("{request: " + scRead + ", expect: {outcome: ok}}"), bad + wait},
	{"a wait of 1025 polls", scWait("{polls: 1025, every: 1s, request: " + scRead + ", expect: {outcome: ok}}"), bad + wait},
	{"a wait of two polls and no interval", scWait("{polls: 2, request: " + scRead + ", expect: {outcome: ok}}"), bad + wait},
	{"a wait of an interval over 24 hours", scWait("{polls: 1, every: 24h0m0.000000001s, request: " + scRead +
		", expect: {outcome: ok}}"),
		bad + wait},
	{"a wait of a negative interval", scWait("{polls: 1, every: -1s, request: " + scRead + ", expect: {outcome: ok}}"), bad +
		wait},
	{"a wait over 24 hours in all", scWait("{polls: 3, every: 8h0m0.000000001s, request: " + scRead +
		", expect: {outcome: ok}}"),
		bad + wait},
	{"a wait on a write", scWait("{polls: 1, request: {method: POST, path: /redfish/v1}, expect: {outcome: ok}}"),
		bad + "a wait's request that is not a plain read"},
	{"a wait on a request with an expect of its own", scWait("{polls: 1, request: {method: GET, path: /redfish/v1, expect: " +
		"{outcome: ok}}, expect: {outcome: ok}}"), bad + "a wait's request that is not a plain read"},
	{"a wait on a request that saves",
		scWait("{polls: 1, request: {method: GET, path: /redfish/v1, save: [{name: a, at: /a}]}, " +
			"expect: {outcome: ok}}"), bad + "a wait's request that is not a plain read"},
	{"a wait that retries 17 times", scSteps("  - bundle: {bundle: b}\n  - wait: {polls: 1, retry: 17, request: " + scRead +
		", expect: {outcome: ok}}\n"), bad + retried},
	{"a wait that retries a negative number of times", scSteps("  - bundle: {bundle: b}\n  - wait: {polls: 1, retry: -1, " +
		"request: " + scRead + ", expect: {outcome: ok}}\n"), bad + "/steps/1/wait/retry: " + yamlread.ErrNumber.Error()},
	{"a wait expecting a status in octal", scWait("{request: " + scRead + ", polls: 1, expect: {status: 0310}}"),
		bad + "/steps/0/wait/expect/status: " + yamlread.ErrNumber.Error()},
	{"an operator act expecting a status in octal", scSteps("  - operator: {act: clock-advance, body: {by: 1h}, " +
		"expect: {status: 0620}}\n"), bad + "/steps/0/operator/expect/status: " + yamlread.ErrNumber.Error()},
	{"a wait that polls in octal", scSteps("  - bundle: {bundle: b}\n  - wait: {polls: 010, request: " + scRead +
		", expect: {outcome: ok}}\n"), bad + "/steps/1/wait/polls: " + yamlread.ErrNumber.Error()},
	{"a wait that retries over 24 hours in all", scSteps("  - bundle: {bundle: b}\n  - wait: {polls: 2, every: 6h, retry: 2, " +
		"request: " + scRead + ", expect: {outcome: ok}}\n"), bad + retried},
	{"a wait that retries as the first step", scWait("{polls: 1, retry: 1, request: " + scRead + ", expect: {outcome: ok}}"),
		bad + retriedAfter},
	{"a wait that retries a wait", scSteps("  - wait: {polls: 1, request: " + scRead + ", expect: {outcome: ok}}\n" +
		"  - wait: {polls: 1, retry: 1, request: " + scRead + ", expect: {outcome: ok}}\n"), bad + retriedAfter},
	{"a wait that retries a clock advance", scSteps("  - operator: {act: clock-advance, body: {by: 1s}}\n" +
		"  - wait: {polls: 1, retry: 1, request: " + scRead + ", expect: {outcome: ok}}\n"), bad + retriedAfter},
	{"a require that retries", scHead + "require:\n  - wait: {polls: 1, retry: 1, request: " + scRead +
		", expect: {outcome: ok}}\nsteps:\n  - bundle: {bundle: HUNTER2}\n", requireBad},
	{"a wait on a request that matches", scWait("{polls: 1, request: {method: GET, path: /redfish/v1, match: true}, " +
		"expect: {outcome: ok}}"), bad + "a wait's request that is not a plain read"},
	{"a bundle that is no id", scSteps("  - bundle: {bundle: HUNTER2 x}\n"), bad + "a bundle that is no id"},
	{"a bundle of no name", scSteps("  - bundle: {bundle: \"\"}\n"), bad + "a bundle that is no id"},
	{"a bundle of a placeholder outside the set", scSteps("  - bundle: {bundle: \"{HUNTER2}\"}\n"),
		bad + "a placeholder outside the closed set"},
	{"a bundle step with switches", scSteps("  - bundle: {bundle: b, on: [s1]}\n"), "has an unknown field"},
	{"more parameters than allowed", scHead + "with: {" + strings.Join(each(65, "p%d: HUNTER2"), ", ") +
		"}\nsteps:\n  - bundle: {bundle: b}\n",
		bad + "more parameters than allowed"},
	{"a parameter over its limits", scHead + "with: {p: " + strings.Repeat("HUNTER2", 150) +
		"}\nsteps:\n  - bundle: {bundle: b}\n",
		bad + "a parameter over its limits"},
	{"more machines than allowed", scHead + "machines: {" + strings.Join(each(257, "m%d: {}"), ", ") +
		"}\nsteps:\n  - bundle: {bundle: b}\n",
		bad + "more machines than allowed"},
	{"a body over 64 KiB as encoded", scReq("{method: POST, path: /redfish/v1, body: {a: " + strings.Repeat("HUNTER2", 10000) +
		"}}"),
		bad + "a body over 64 KiB as encoded"},
	{"a document of another kind", strings.Replace(scReq(scRead), "Scenario", "Machine", 1), "is of another kind"},
	{"a field tyto does not know", scReq(scRead) + "HUNTER2: 1\n", "has an unknown field"},
	{"an anchor", scReq(scRead) + "with: &HUNTER2 {}\n", "has an anchor"},
	{"an alias", scHead + "with: {a: &x HUNTER2}\nsteps: *x\n", "has an alias"},
	{"a merge key", scReq("{<<: {method: GET}, path: /redfish/v1}"), "has a merge key"},
	{"a tag", scReq("{method: !HUNTER2 GET, path: /redfish/v1}"), "has a tag outside the core schema"},
	{"two documents", scReq(scRead) + "---\n" + scReq(scRead), "holds more than one document"},
	{"a key twice", scReq(scRead) + "steps: []\n", "has a key twice"},
	{"a key twice in a step", scReq("{method: GET, method: HUNTER2, path: /redfish/v1}"), "has a key twice"},
	{"no YAML", "{HUNTER2", "is not YAML"},
	{"no document", "", "holds no document"},
	{"version v1alpha1", strings.Replace(scReq(scRead), "tyto/v1", "tyto/v1alpha1", 1), "has an unknown version"},
	{"a wrong version", strings.Replace(scReq(scRead), "tyto/v1", "HUNTER2", 1), "has an unknown version"},
}

const (
	capture = "a capture check of neither bytes, JSON nor head, or of both bytes and JSON, or an except of bytes, " +
		"or of an operator status, or a head of an answer that has none"
	wait         = "a wait of polls outside 1 to 1024, an interval outside 24 hours, or no interval, or over 24 hours in all"
	retried      = "a wait that retries outside 0 to 16 times, or over 24 hours in all"
	retriedAfter = "a wait that retries with no step before it, or a wait or a clock advance before it"
)

func TestScenarioRefusals(t *testing.T) {
	hit := map[string]bool{}
	for _, c := range slices.Concat(scRefusals, scScheduleRefusals) {
		t.Run(c.name, func(t *testing.T) {
			s, err := roost.ReadScenario([]byte(c.body))
			if err == nil || err.Error() != c.why {
				t.Errorf("ReadScenario = %v, %v; want %q", s != nil, err, c.why)
			}
			if err != nil && strings.Contains(err.Error(), "HUNTER2") {
				t.Errorf("the error quotes what it read: %v", err)
			}
			hit[unplaced(c.why)] = true
		})
	}
	// Every refusal the checks have, and each of its words, is one a row above makes.
	for _, f := range []string{"scenario_valid.go", "scenario_checks.go", "scenario_ipmi.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`bad\("([^"]+)"\)`).FindAllStringSubmatch(string(src), -1) {
			if !hit[bad+m[1]] {
				t.Errorf("no row of %s refuses a scenario with %q", f, m[1])
			}
		}
	}
}

// what a scenario that reads is: each form of what the refusals above are the near misses of.
var scAccepted = []scRow{
	{"a need of a feature and of a capability", scHead + "needs: [relay, reset]\nsteps:\n  - bundle: {bundle: b}\n", ""},
	{"a role", scHead + "roles: [manager]\nsteps:\n  - session: {login: admin, requests: [{method: GET, path: \"{manager}\"}]}\n",
		""},
	{"a client of another name", scNamed("other-1.x", "{auth: basic, args: [root]}"), ""},
	{"a dash argument that is not the harness's", scClient("{auth: basic, args: [Systems, -I, \"1\", -l, x]}"), ""},
	{"a tool, with and without a name step beside it", scSteps("  - client: {tool: t, auth: basic, args: [x]}\n" +
		"  - client: {name: redfishtool, auth: basic, args: [x]}\n"), ""},
	{"a saved session token as a tool's token, and a saved ETag in its arguments",
		scReq("{method: GET, path: /redfish/v1, save: [{name: tok, header: X-Auth-Token}, {name: tag, header: ETag}]}") +
			strings.TrimPrefix(scTool("t", "{auth: token, token: \"{$tok}\", args: [\"{$tag}\"]}"), scHead+"steps:\n"), ""},
	{"a tool of a dash argument outside the closed list", scTool("t", "{auth: basic, args: [--verbose, -x, -vrHUNTER2]}"), ""},
	{"a tool of a data body", scTool("t", "{auth: basic, args: [x], data: {a: 1}}"), ""},
	{"a contains check of a client and of a tool", scClient("{auth: basic, args: [root], expect: {contains: [a, b]}}") +
		strings.TrimPrefix(scTool("t", "{auth: basic, args: [x], expect: {contains: [\"{root}\"], exit: 0}}"), scHead+"steps:\n"),
		""},
	{"a golden check of a client and of a tool, of a name of 128 bytes",
		scClient("{auth: basic, args: [root], expect: {golden: g.1}}") + strings.TrimPrefix(
			scTool("t", "{auth: basic, args: [x], expect: {golden: "+strings.Repeat("g", 128)+"}}"), scHead+"steps:\n"), ""},
	{"64 contains texts of 256 bytes", scTool("t", "{auth: basic, args: [x], expect: {contains: ["+
		strings.Join(each(64, strings.Repeat("c", 256)), ", ")+"]}}"), ""},
	{"a body for the client",
		scClient("{auth: basic, args: [raw, PATCH, /redfish/v1/Systems/1], data: {Boot: {Target: Pxe}}}"), ""},
	{"each option of the closed list",
		scClient("{auth: basic, args: [-I, \"1\", -l, x, -L, -M, -m, -i, -P, -F, -1, -a, -E]}"), ""},
	{"an argument that holds the harness's flag letters inside", scClient("{auth: basic, args: [a-r, b-u]}"), ""},
	{"an act of each kind", scSteps("  - operator: {act: machine-button, body: {computer: c}}\n" +
		"  - operator: {act: clock-advance, body: {by: 31s}}\n" +
		"  - operator: {act: machine-firmware, body: {component: c, firmware: f, slot: s, version: \"{root}\"}}\n" +
		"  - operator: {act: no-such-act, body: {}, expect: {status: 409}}\n"), ""},
	{"a placeholder at the start of a path", scHead + "roles: [m]\nsteps:\n  - session: {login: admin, requests: [" +
		"{method: GET, path: \"{m}/x\"}, {method: GET, path: \"{root}/y\"}]}\n", ""},
	{"a path with a percent that is no dot", scReq("{method: GET, path: /redfish/v1/a%20b}"), ""},
	{"a path of one trailing slash", scReq("{method: GET, path: /redfish/v1/Systems/1/}"), ""},
	{"a placeholder and one trailing slash", scHead + "roles: [m]\nsteps:\n  - session: {login: admin, requests: [" +
		"{method: GET, path: \"{m}/\"}]}\n", ""},
	{"a path with a query", scReq("{method: GET, path: \"/redfish/v1/Systems/1?$select=Id,Name&$top=2&only\"}"), ""},
	{"a query after a trailing slash", scReq("{method: GET, path: \"/redfish/v1/Systems/1/?x=1\"}"), ""},
	{"a query with placeholders", scHead + "roles: [m]\nwith: {n: 2}\nsteps:\n  - session: {login: admin, requests: [" +
		"{method: GET, path: \"{m}?$top={n}&$select={root}\"}]}\n", ""},
	{"a query in a wait and in a capture path", scHead + "steps:\n  - wait: " +
		"{request: {method: GET, path: \"/redfish/v1?a=1\"}, polls: 1, expect: {captured: {json: \"/redfish/v1?a=1\"}}}\n", ""},
	{"a header check, of a value, of a placeholder and of an absence", scHead + "steps:\n  - session:\n      login: admin\n" +
		"      requests:\n        - {method: GET, path: /redfish/v1, save: [{name: tag, header: ETag}]}\n" +
		"        - {method: GET, path: /redfish/v1, expect: {headers: {ETag: \"{$tag}\", Retry-After: \"5\", Location: null, " +
		"x-note: \"\", X-Multi: \"a, b\"}}}\n", ""},
	{"a head capture check alone, and beside bytes and JSON", scHead + "steps:\n  - session:\n      login: admin\n" +
		"      requests:\n        - {method: GET, path: /redfish/v1, expect: {captured: {head: true}}}\n" +
		"        - {method: GET, path: /redfish/v1, expect: {captured: {json: true, head: true}}}\n" +
		"        - {method: GET, path: /redfish/v1, expect: {captured: {bytes: \"/redfish/v1?a=1\", head: true}}}\n", ""},
	{"a read with a match", scReq("{method: GET, path: /redfish/v1, match: true}"), ""},
	{"a source as the whole test", scExpect("{at: {/a: {source: \"post codes\"}}}"), ""},
	{"a oneOf of a source", scExpect("{at: {/a: {oneOf: {source: \"post codes\"}}}}"), ""},
	{"an equal of an object that mentions a test word", scExpect("{at: {/a: {equal: {note: not, oneOf: 1}}}}"), ""},
	{"an equal of a list, of a source and of a null", scExpect("{at: {/a: {equal: [1, {b: 2}]}, /b: {equal: {source: row}}, " +
		"/c: {equal: null}, /d: null}}"), ""},
	{"a bundle of a placeholder", scHead + "with: {b: b1}\nsteps:\n  - bundle: {bundle: \"{b}\"}\n", ""},
}

func TestScenarioAccepts(t *testing.T) {
	for _, c := range scAccepted {
		t.Run(c.name, func(t *testing.T) {
			if _, err := roost.ReadScenario([]byte(c.body)); err != nil {
				t.Errorf("ReadScenario = %v", err)
			}
		})
	}
}

// scPad is body grown by a comment to n bytes.
func scPad(body string, n int) string { return body + "#" + strings.Repeat("x", n-len(body)-2) + "\n" }

// scCount is the nodes of a tree, as the reader counts them.
func scCount(n *yaml.Node) int {
	c := 1
	for _, k := range n.Content {
		c += scCount(k)
	}
	return c
}

// scNodes is a scenario of n nodes, as the reader counts them: requests with lists of ones for bodies make up all but
// its own, none of them past what a body may encode. It is written in block style, where each node follows a byte
// that introduces it, so that its structure counts as many nodes as it holds.
func scNodes(t *testing.T, n int) string {
	t.Helper()
	const head = scHead + "steps:\n  - session:\n      login: admin\n      requests:\n"
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(head), &doc); err != nil {
		t.Fatal(err)
	}
	// A request of a list of k ones is k + 7 nodes: the request, its three keys, its two values and the list.
	const request = "        - method: POST\n          path: /redfish/v1\n          body:\n%s"
	var b strings.Builder
	for rest := n - scCount(&doc); rest > 0; {
		k := min(4000, rest-7)
		if rest-7-k > 0 && rest-7-k < 7 {
			k -= 8
		}
		fmt.Fprintf(&b, request, strings.Repeat("            - 1\n", k))
		rest -= k + 7
	}
	if err := yaml.Unmarshal([]byte(head+b.String()), &doc); err != nil || scCount(&doc) != n {
		t.Fatalf("a scenario of %d nodes made of %d, %v", n, scCount(&doc), err)
	}
	return head + b.String()
}

func scAt(t *testing.T, at, past, said string) {
	t.Helper()
	if _, err := roost.ReadScenario([]byte(at)); err != nil {
		t.Errorf("at the bound: %v", err)
	}
	if _, err := roost.ReadScenario([]byte(past)); fmt.Sprint(err) != said {
		t.Errorf("one past: %v, want %q", err, said)
	}
}

// each is n of item, each with its number where it has a %d.
func each(n int, item string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = item
		if strings.Contains(item, "%d") {
			out[i] = fmt.Sprintf(item, i)
		}
	}
	return out
}

func TestScenarioBounds(t *testing.T) {
	read := scReq(scRead)
	t.Run("a file of 384 KiB reads; one a byte longer is refused", func(t *testing.T) {
		scAt(t, scPad(read, 384<<10), scPad(read, 384<<10+1), "is over the byte limit")
	})
	t.Run("64 Ki nodes read; one more is refused", func(t *testing.T) {
		// Room for the nodes written one to a line, where their structure counts as many as they are.
		defer roost.SetScenarioFile(2 << 20)()
		scAt(t, scNodes(t, 64<<10), scNodes(t, 64<<10+1), "takes the nodes over their limit")
	})
	t.Run("a mapping of 4096 entries reads; one of 4097 is refused", func(t *testing.T) {
		wide := func(n int) string {
			return scReq("{method: POST, path: /redfish/v1, body: {" + strings.Join(each(n, "k%d: 1"), ", ") + "}}")
		}
		scAt(t, wide(4096), wide(4097), "has a mapping or sequence too wide")
	})
	t.Run("a oneOf of 64 values reads; one of 65 is refused", func(t *testing.T) {
		oneOf := func(n int) string {
			return scExpect("{at: {/a: {oneOf: [" + strings.Join(each(n, "x%d"), ", ") + "]}}}")
		}
		scAt(t, oneOf(64), oneOf(65), bad+"a oneOf of no values, or of more than allowed")
	})
	t.Run("a body 32 deep reads; one 33 deep is refused", func(t *testing.T) {
		nested := func(depth int) string {
			// The document, its mapping, the steps, the step, the session, the requests and the request are levels 0 to 6.
			body := "{}"
			for range depth - 7 {
				body = "{a: " + body + "}"
			}
			return scReq("{method: POST, path: /redfish/v1, body: " + body + "}")
		}
		scAt(t, nested(32), nested(33), "is nested too deep")
	})
	t.Run("1024 steps read; 1025 are refused", func(t *testing.T) {
		steps := func(n int) string { return scSteps(strings.Join(each(n, "  - bundle: {bundle: b}\n"), "")) }
		scAt(t, steps(1024), steps(1025), bad+"no steps, or more steps than allowed")
	})
	t.Run("steps and checks before them, 1024 in all, read; 1025 are refused", func(t *testing.T) {
		both := func(n int) string {
			return scHead + "require:\n" + strings.Join(each(24,
				"  - wait: {polls: 1, request: "+scRead+", expect: {outcome: ok}}\n"), "") +
				"steps:\n" + strings.Join(each(n, "  - bundle: {bundle: b}\n"), "")
		}
		scAt(t, both(1000), both(1001), bad+"no steps, or more steps than allowed")
	})
	t.Run("256 requests of a session read; 257 are refused", func(t *testing.T) {
		reqs := func(n int) string { return scReqs(strings.Join(each(n, "        - "+scRead+"\n"), "")) }
		scAt(t, reqs(256), reqs(257), bad+"a session of no requests, or more than allowed")
	})
	t.Run("64 checks of an expect read; 65 are refused", func(t *testing.T) {
		checks := func(n int) string { return scExpect("{at: {" + strings.Join(each(n, "/a%d: 1"), ", ") + "}}") }
		scAt(t, checks(64), checks(65), bad+"an expect of no checks, or more than allowed")
	})
	t.Run("an outcome, an exit's checks and the rest count together, 64 in all", func(t *testing.T) {
		checks := func(n int) string {
			return scExpect("{outcome: ok, captured: {json: true}, excludes: [x], at: {" + strings.Join(each(n, "/a%d: 1"),
				", ") + "}}")
		}
		scAt(t, checks(61), checks(62), bad+"an expect of no checks, or more than allowed")
	})
	t.Run("a body of 64 KiB as encoded reads; one a byte longer is refused", func(t *testing.T) {
		// {"a":"..."} is eight bytes and the text.
		body := func(n int) string {
			return scReq("{method: POST, path: /redfish/v1, body: {a: " + strings.Repeat("x", n) + "}}")
		}
		scAt(t, body(64<<10-8), body(64<<10-7), bad+"a body over 64 KiB as encoded")
	})
	t.Run("a path of 2 KiB reads; one a byte longer is refused", func(t *testing.T) {
		path := func(n int) string {
			return scReq("{method: GET, path: /redfish/" + strings.Repeat("x", n-len("/redfish/")) + "}")
		}
		scAt(t, path(2<<10), path(2<<10+1), bad+"a path of no bytes, or over 2 KiB")
	})
	t.Run("a pointer of 1 KiB reads; one a byte longer is refused", func(t *testing.T) {
		pointer := func(n int) string { return scExpect("{at: {? \"/" + strings.Repeat("a", n-1) + "\" : 1}}") }
		scAt(t, pointer(1<<10), pointer(1<<10+1), bad+"a pointer that is no pointer")
	})
	t.Run("a pointer of 32 segments reads; one of 33 is refused", func(t *testing.T) {
		pointer := func(n int) string { return scExpect("{at: {" + strings.Repeat("/a", n) + ": 1}}") }
		scAt(t, pointer(32), pointer(33), bad+"a pointer that is no pointer")
	})
	t.Run("16 placeholders in a text read; 17 are refused", func(t *testing.T) {
		path := func(n int) string {
			return scReq("{method: GET, path: \"{root}" + strings.Repeat("/{root}", n-1) + "\"}")
		}
		scAt(t, path(16), path(17), bad+"more placeholders than allowed in one text, or a brace that is no placeholder")
	})
	t.Run("64 parameters read; 65 are refused", func(t *testing.T) {
		with := func(n int) string {
			return scHead + "with: {" + strings.Join(each(n, "p%d: 1"), ", ") + "}\nsteps:\n  - bundle: {bundle: b}\n"
		}
		scAt(t, with(64), with(65), bad+"more parameters than allowed")
	})
	t.Run("a parameter of 1 KiB reads; one a byte longer is refused", func(t *testing.T) {
		with := func(n int) string {
			return scHead + "with: {p: " + strings.Repeat("x", n) + "}\nsteps:\n  - bundle: {bundle: b}\n"
		}
		scAt(t, with(1<<10), with(1<<10+1), bad+"a parameter over its limits")
	})
	t.Run("a list parameter of 64 strings reads; 65 are refused", func(t *testing.T) {
		with := func(n int) string {
			return scHead + "with: {p: [" + strings.Join(each(n, "s%d"), ", ") + "]}\nsteps:\n  - bundle: {bundle: b}\n"
		}
		scAt(t, with(64), with(65), bad+"a parameter over its limits")
	})
	t.Run("a machine's parameter of 1 KiB reads; one a byte longer is refused", func(t *testing.T) {
		with := func(n int) string {
			return scHead + "with: {p: a}\nmachines: {m: {with: {p: " + strings.Repeat("x", n) +
				"}}}\nsteps:\n  - bundle: {bundle: b}\n"
		}
		scAt(t, with(1<<10), with(1<<10+1), bad+"a parameter the scenario does not declare, of another kind, or over its limits")
	})
	t.Run("32 roles read; 33 are refused", func(t *testing.T) {
		roles := func(n int) string {
			return scHead + "roles: [" + strings.Join(each(n, "r%d"), ", ") + "]\nsteps:\n  - bundle: {bundle: b}\n"
		}
		scAt(t, roles(32), roles(33), bad+"more roles than allowed, or one that is not a name, or named twice")
	})
	t.Run("256 machines of their own read; 257 are refused", func(t *testing.T) {
		ms := func(n int) string {
			return scHead + "machines: {" + strings.Join(each(n, "m%d: {}"), ", ") + "}\nsteps:\n  - bundle: {bundle: b}\n"
		}
		scAt(t, ms(256), ms(257), bad+"more machines than allowed")
	})
	t.Run("64 saved names read; 65 are refused", func(t *testing.T) {
		saves := func(n int) string {
			return scReqs(strings.Join(each(n, "        - {method: GET, path: /redfish/v1, save: [{name: n%d, at: /a}]}\n"), ""))
		}
		scAt(t, saves(64), saves(65), bad+"a saved name that is no name, or taken, or more names than allowed")
	})
	t.Run("a step name of 64 bytes reads; one of 65 is refused", func(t *testing.T) {
		step := func(n int) string {
			return scSteps("  - {name: " + strings.Repeat("n", n) + ", bundle: {bundle: b}}\n")
		}
		scAt(t, step(64), step(65), bad+"a step name that is not a name")
	})
	t.Run("a status of 100 and of 599 read; 99 and 600 are refused", func(t *testing.T) {
		scAt(t, scExpect("{status: 100}"), scExpect("{status: 99}"),
			bad+"an outcome, status or exit that is not one of its answer's")
		scAt(t, scExpect("{status: 599}"), scExpect("{status: 600}"),
			bad+"an outcome, status or exit that is not one of its answer's")
	})
	t.Run("a wait of 1024 polls reads; one of 1025 is refused", func(t *testing.T) {
		polls := func(n int) string {
			return scWait(fmt.Sprintf("{polls: %d, every: 1s, request: %s, expect: {outcome: ok}}", n, scRead))
		}
		scAt(t, polls(1024), polls(1025), bad+wait)
	})
	t.Run("a wait of one poll reads; one of none is refused", func(t *testing.T) {
		scAt(t, scWait("{polls: 1, request: "+scRead+", expect: {outcome: ok}}"),
			scWait("{polls: 0, request: "+scRead+", expect: {outcome: ok}}"), bad+wait)
	})
	t.Run("a wait of an interval of 24 hours reads; one a nanosecond longer is refused", func(t *testing.T) {
		every := func(d string) string {
			return scWait("{polls: 1, every: " + d + ", request: " + scRead + ", expect: {outcome: ok}}")
		}
		scAt(t, every("24h"), every("24h0m0.000000001s"), bad+wait)
	})
	t.Run("a wait of 24 hours in all reads; a nanosecond more is refused", func(t *testing.T) {
		in := func(d string) string {
			return scWait("{polls: 3, every: " + d + ", request: " + scRead + ", expect: {outcome: ok}}")
		}
		scAt(t, in("8h"), in("8h0m0.000000001s"), bad+wait)
	})
	t.Run("32 arguments read; 33 are refused", func(t *testing.T) {
		args := func(n int) string {
			return scClient("{auth: basic, args: [" + strings.Join(each(n, "a%d"), ", ") + "]}")
		}
		scAt(t, args(32), args(33), bad+"a client run of no arguments, or more than allowed")
	})
	t.Run("an argument of 256 bytes reads; one of 257 is refused", func(t *testing.T) {
		arg := func(n int) string { return scClient("{auth: basic, args: [" + strings.Repeat("a", n) + "]}") }
		scAt(t, arg(256), arg(257), argBad)
	})
	t.Run("an excluded text of 256 bytes reads; one of 257 is refused", func(t *testing.T) {
		x := func(n int) string { return scExpect("{excludes: [" + strings.Repeat("x", n) + "]}") }
		scAt(t, x(256), x(257), bad+"an excluded text of no bytes, or over 256")
	})
	t.Run("a login of 256 bytes reads; one of 257 is refused", func(t *testing.T) {
		login := func(n int) string {
			return scSteps("  - session: {login: {user: " + strings.Repeat("u", n) + ", password: b}, requests: [" + scRead +
				"]}\n")
		}
		scAt(t, login(256), login(257), bad+"a login over its limits")
	})
	t.Run("a source row of 256 bytes reads; one of 257 is refused", func(t *testing.T) {
		row := func(n int) string { return scExpect("{at: {/a: {source: " + strings.Repeat("r", n) + "}}}") }
		scAt(t, row(256), row(257), bad+"a source that is not the name of a row")
	})
}

// scFiles is a roost of the scenario files by name.
func scFiles(files map[string]string) map[string]string {
	out := map[string]string{}
	for name, body := range files {
		out["scenarios/"+name] = body
	}
	return out
}

// scNames is the names of a roost's scenarios, read one at a time, or the error reading them.
func scNames(t *testing.T, dir string) ([]string, error) {
	t.Helper()
	r, err := roost.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var names []string
	return names, r.EachScenario(func(name string, _ *roost.Scenario) error {
		names = append(names, name)
		return nil
	})
}

func TestEachScenario(t *testing.T) {
	read := scReq(scRead)
	t.Run("a roost's scenarios read one at a time by name, its dotfiles not read; with no directory, none", func(t *testing.T) {
		got, err := scNames(t, made(t, scFiles(map[string]string{"s2.yaml": read, "s1.yaml": read, ".HUNTER2.yaml": "x"})))
		if err != nil || !slices.Equal(got, []string{"s1", "s2"}) {
			t.Errorf("read %v, %v; want s1 then s2", got, err)
		}
		if got, err := scNames(t, made(t, nil)); err != nil || len(got) != 0 {
			t.Errorf("no scenarios directory: %v, %v; want none", got, err)
		}
	})
	t.Run("a scenario refused is refused by its file's name, quoting nothing", func(t *testing.T) {
		_, err := scNames(t, made(t, scFiles(map[string]string{"s1.yaml": read + "HUNTER2: x\n"})))
		if want := "roost: scenarios/s1.yaml has an unknown field"; fmt.Sprint(err) != want {
			t.Errorf("read = %v, want %q", err, want)
		}
		_, err = scNames(t, made(t, scFiles(map[string]string{"s1.yaml": scReq("{method: HUNTER2, path: /redfish/v1}")})))
		if want := "roost: scenarios/s1.yaml is not a valid scenario: a method tyto does not use"; fmt.Sprint(err) != want {
			t.Errorf("read = %v, want %q", err, want)
		}
	})
	t.Run("a file not of the layout is refused", func(t *testing.T) {
		_, err := scNames(t, made(t, scFiles(map[string]string{"HUNTER2.yml": read})))
		if want := "roost: scenarios is not laid out as a roost: an entry outside the layout"; fmt.Sprint(err) != want {
			t.Errorf("read = %v, want %q", err, want)
		}
	})
	t.Run("256 scenarios read; 257 are refused", func(t *testing.T) {
		files := map[string]string{}
		for i := range 257 {
			files[fmt.Sprintf("s%03d.yaml", i)] = read
		}
		if _, err := scNames(t, made(t, scFiles(files))); fmt.Sprint(err) != "roost: scenarios holds more entries than allowed" {
			t.Errorf("257 scenarios: %v", err)
		}
		delete(files, "s256.yaml")
		if got, err := scNames(t, made(t, scFiles(files))); err != nil || len(got) != 256 {
			t.Errorf("256 scenarios: %d, %v", len(got), err)
		}
	})
	t.Run("scenarios of the bytes of them all read; a byte more is refused", func(t *testing.T) {
		was, restore := roost.SetScenarioTotal(1 << 20)
		defer restore()
		if was != 16<<20 {
			t.Errorf("the scenarios of a roost take %d bytes in all, want 16 MiB", was)
		}
		files := map[string]string{"s1.yaml": scPad(read, 384<<10), "s2.yaml": scPad(read, 384<<10)}
		files["z.yaml"] = scPad(read, 1<<20-2*384<<10)
		if _, err := scNames(t, made(t, scFiles(files))); err != nil {
			t.Errorf("1 MiB: %v", err)
		}
		files["z.yaml"] = scPad(read, 1<<20-2*384<<10+1)
		if _, err := scNames(t, made(t,
			scFiles(files))); fmt.Sprint(err) != "roost: scenarios/z.yaml takes the files over their byte limit" {
			t.Errorf("a byte more: %v", err)
		}
	})
	// The machines' test holds the budget at its value; these hold the scenarios to it, lowered.
	t.Run("scenarios of the roost's budget of nodes in all read; a node more is refused", func(t *testing.T) {
		defer roost.SetRoostNodes(16 << 10)()
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(read), &doc); err != nil {
			t.Fatal(err)
		}
		small := scCount(&doc)
		files := map[string]string{}
		for i := range 3 {
			files[fmt.Sprintf("s%02d.yaml", i)] = scNodes(t, 4<<10)
		}
		files["y.yaml"] = scNodes(t, 4<<10-small)
		files["z.yaml"] = read
		if _, err := scNames(t, made(t, scFiles(files))); err != nil {
			t.Errorf("16 Ki nodes: %v", err)
		}
		files["y.yaml"] = scNodes(t, 4<<10-small+1)
		if _, err := scNames(t, made(t,
			scFiles(files))); fmt.Sprint(err) != "roost: scenarios/z.yaml takes the nodes over their limit" {
			t.Errorf("a node more: %v", err)
		}
	})
	t.Run("the machines' nodes and the scenarios' are each their own budget", func(t *testing.T) {
		defer roost.SetRoostNodes(16 << 10)()
		files := map[string]string{}
		for i := range 4 {
			files[fmt.Sprintf("machines/m%02d.yaml", i)] = nodes(t, 4<<10)
			files[fmt.Sprintf("scenarios/s%02d.yaml", i)] = scNodes(t, 4<<10)
		}
		dir := made(t, files)
		if _, err := read2(t, dir); err != nil {
			t.Errorf("both at 16 Ki nodes: %v", err)
		}
	})
	t.Run("a link where the scenarios belong, or to a scenario outside, is refused, not followed", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "elsewhere")
		write(t, filepath.Join(out, "s1.yaml"), read)
		dir := made(t, nil)
		if err := os.Symlink(out, filepath.Join(dir, "scenarios")); err != nil {
			t.Fatal(err)
		}
		if _, err := scNames(t, dir); fmt.Sprint(err) != "roost: scenarios is not laid out as a roost: not a directory" {
			t.Errorf("a linked directory: %v", err)
		}
		other := made(t, map[string]string{"scenarios/.keep": ""})
		if err := os.Symlink(filepath.Join(out, "s1.yaml"), filepath.Join(other, "scenarios", "s1.yaml")); err != nil {
			t.Fatal(err)
		}
		if _, err := scNames(t, other); fmt.Sprint(err) != "roost: scenarios/s1.yaml cannot be read" {
			t.Errorf("a linked file: %v", err)
		}
	})
	t.Run("a FIFO where a scenario belongs is refused, not waited on", func(t *testing.T) {
		dir := made(t, map[string]string{"scenarios/.keep": ""})
		if err := syscall.Mkfifo(filepath.Join(dir, "scenarios", "s1.yaml"), 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := scNames(t, dir); done <- err }()
		select {
		case err := <-done:
			if want := "roost: scenarios/s1.yaml is not a regular file"; fmt.Sprint(err) != want {
				t.Errorf("read = %v, want %q", err, want)
			}
		case <-time.After(failsafe):
			t.Fatal("the read waited on the FIFO")
		}
	})
	t.Run("what f refuses stops the read", func(t *testing.T) {
		r, err := roost.Open(made(t, scFiles(map[string]string{"s1.yaml": read, "s2.yaml": read})))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		stop, seen := errors.New("stop"), 0
		if err := r.EachScenario(func(string, *roost.Scenario) error { seen++; return stop }); !errors.Is(err, stop) ||
			seen != 1 {
			t.Errorf("EachScenario = %v after %d scenarios, want stop after one", err, seen)
		}
	})
}

// read2 reads a roost's machines and then its scenarios, each to the end.
func read2(t *testing.T, dir string) (int, error) {
	t.Helper()
	r, err := roost.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	n := 0
	count := func() { n++ }
	if err := r.EachMachine(func(string, *roost.Oracle) error { count(); return nil }); err != nil {
		return n, err
	}
	return n, r.EachScenario(func(string, *roost.Scenario) error { count(); return nil })
}

// scRoost is a roost of a machine of a family with a role, on a tree of two bundles that names a capability, and the
// scenario files given.
func scRoost(t *testing.T, files map[string]string) string {
	t.Helper()
	all := platformAt("p1", map[string]string{"bundles/b2.yaml": tree["bundles/b1.yaml"],
		"controllers/ctl/L1.yaml": tree["controllers/ctl/L1.yaml"] + "capabilities:\n  reset: {}\n"})
	all["families/roled.yaml"] = "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n" +
		"roles: {manager: /redfish/v1/Managers/1}\ndefaults: {relays: {sat: {skew: {value: 3s, from: manual}}}}\n"
	all["families/plain.yaml"] = "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n"
	all["machines/m1.yaml"] = strings.Replace(root, "family: plain", "family: roled", 1) +
		"platform: p1\nswitches: [s1]\n"
	all["machines/m2.yaml"] = root
	for name, body := range files {
		all["scenarios/"+name] = body
	}
	return made(t, all)
}

func TestCheckScenarios(t *testing.T) {
	run := func(extra string) string {
		return scHead + extra + "steps:\n  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n"
	}
	for _, c := range []struct{ name, body string }{
		{"a scenario with nothing to check against", run("")},
		{"a role a family has", run("roles: [manager]\n")},
		{"a machine the roost has", run("machines: {m1: {start: {bundle: b2}}}\n")},
		{"a start bundle the tree has",
			run("start: {bundle: b2}\nneeds: [reset, relay]\n")},
		{"a bundle step the tree has", scHead + "needs: [relay]\nsteps:\n  - bundle: {bundle: b2}\n"},
		{"a bundle step named by a parameter",
			scHead + "needs: [relay]\nwith: {b: b2}\nsteps:\n  - bundle: {bundle: \"{b}\"}\n"},
		{"a bundle no machine that would run it lacks, for a need no machine but one has",
			scHead + "needs: [relay]\nstart: {bundle: b2}\nsteps:\n  - bundle: {bundle: b1}\n"},
		{"a bundle a machine that would not run it lacks, for a role its family lacks",
			scHead + "roles: [manager]\nstart: {bundle: HUNTER2}\nsteps:\n  - bundle: {bundle: b1}\n" +
				"machines: {m1: {start: {bundle: b2}}}\n"},
		{"a scenario of a need no machine has", run("needs: [post-code]\nstart: {bundle: HUNTER2}\n")},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := checks(scRoost(t, map[string]string{"s1.yaml": c.body})); err != nil {
				t.Errorf("Check = %v", err)
			}
		})
	}
	for _, c := range []struct {
		name, body, said string
	}{
		{"a role no family has", run("roles: [HUNTER2]\n"), "roost: scenarios/s1.yaml names a role no family has"},
		{"a machine the roost lacks", run("machines: {HUNTER2: {}}\n"),
			"roost: scenarios/s1.yaml names a machine the roost does not have"},
		{"a start bundle the tree lacks", run("needs: [relay]\nstart: {bundle: b3}\n"),
			"roost: scenarios/s1.yaml names a bundle a machine that would run it lacks"},
		{"a start bundle for a machine with no tree", run("start: {bundle: b1}\n"),
			"roost: scenarios/s1.yaml names a bundle a machine that would run it lacks"},
		{"a bundle step the tree lacks", scHead + "needs: [relay]\nsteps:\n  - bundle: {bundle: b3}\n",
			"roost: scenarios/s1.yaml names a bundle a machine that would run it lacks"},
		{"a machine's own start the tree lacks", run("needs: [relay]\nmachines: {m1: {start: {bundle: b3}}}\n"),
			"roost: scenarios/s1.yaml names a bundle a machine that would run it lacks"},
		{"a scenario refused", run("") + "HUNTER2: x\n", "roost: scenarios/s1.yaml has an unknown field"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := checks(scRoost(t, map[string]string{"s1.yaml": c.body})); fmt.Sprint(err) != c.said {
				t.Errorf("Check = %v, want %q", err, c.said)
			}
		})
	}
}

// TestCheckScenariosNeedingDivergences pins that a platform tree whose register lists a divergence meets the need
// divergences without the machine declaring it, so the check holds the scenarios that need it to the machine's tree.
func TestCheckScenariosNeedingDivergences(t *testing.T) {
	const register = "apiVersion: tyto/v1\nkind: Divergences\nentries:\n" +
		"  dv-1: {path: /redfish/v1/Systems/1, what: a stated difference, from: provisional}\n"
	roostOf := func(t *testing.T, listed bool, body string) string {
		t.Helper()
		dir := scRoost(t, map[string]string{"s1.yaml": body})
		if listed {
			file := filepath.Join(dir, "platforms", "p1", "divergences.yaml")
			if err := os.WriteFile(file, []byte(register), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	const missing = scHead + "needs: [divergences]\nstart: {bundle: HUNTER2}\n" +
		"steps:\n  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n"
	const named = scHead + "needs: [divergences]\nstart: {bundle: b2}\n" +
		"steps:\n  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n"
	t.Run("a scenario a divergent tree runs is held to the tree's bundles", func(t *testing.T) {
		if err := checks(roostOf(t, true, missing)); !errors.Is(err, roost.ErrNoBundle) {
			t.Errorf("Check = %v, want the bundle the divergent tree lacks refused", err)
		}
	})
	t.Run("and is checked in the bundle it names", func(t *testing.T) {
		ch, err := checked(t, roostOf(t, true, named))
		if err != nil {
			t.Fatal(err)
		}
		if got := variantsOf(t, ch, "m1"); !slices.Equal(got, []string{"b1[]", "b2[]"}) {
			t.Errorf("m1 is checked in %v, want the tree's starts", got)
		}
	})
	t.Run("a tree with no register is not run by the scenario, whatever it names", func(t *testing.T) {
		if err := checks(roostOf(t, false, missing)); err != nil {
			t.Errorf("Check = %v, want the scenario no machine runs left alone", err)
		}
		ch, err := checked(t, roostOf(t, false, named))
		if err != nil {
			t.Fatal(err)
		}
		if got := variantsOf(t, ch, "m1"); !slices.Equal(got, []string{"b1[]", "b2[]"}) {
			t.Errorf("m1 is checked in %v, want the scenario it does not run left out", got)
		}
	})
}

// TestCheckScenariosNeedingFirmwareSteps pins that a platform tree with a firmware step graph meets the need
// firmware-steps, and one without does not, so a scenario that moves by the graph runs only where there is one.
func TestCheckScenariosNeedingFirmwareSteps(t *testing.T) {
	const missing = scHead + "needs: [firmware-steps]\nstart: {bundle: HUNTER2}\n" +
		"steps:\n  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n"
	for _, graph := range []bool{true, false} {
		dir := scRoost(t, map[string]string{"s1.yaml": missing})
		if graph {
			file := filepath.Join(dir, "platforms", "p1", "firmware-steps.yaml")
			steps := "apiVersion: tyto/v1\nkind: FirmwareSteps\nnext: {b1: [b2], b2: []}\n"
			if err := os.WriteFile(file, []byte(steps), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := checks(dir); errors.Is(err, roost.ErrNoBundle) != graph || !graph && err != nil {
			t.Errorf("with a graph %v, Check = %v, want the scenario run, and its bundle refused, only with one", graph, err)
		}
	}
}

func TestScenarioReadsGolden(t *testing.T) {
	s, err := roost.ReadScenario([]byte(scTool("t", "{auth: basic, args: [x], expect: {exit: 0, golden: g.1}}")))
	if err != nil {
		t.Fatalf("ReadScenario = %v", err)
	}
	if e := s.Steps[0].Client.Expect; e == nil || e.Golden != "g.1" || e.Exit != "0" {
		t.Errorf("the expect read as %+v, want exit 0 and the golden g.1", e)
	}
}

func TestCheckScenarioLevel(t *testing.T) {
	t.Run("T-MODEL-445", func(t *testing.T) {
		const said = "roost: scenarios/s1.yaml names a level act a machine that would run it cannot take"
		step := "steps:\n  - operator: {act: level, body: {bundle: b2}}\n"
		entry := "schedule:\n  - {after: 1m, act: level, body: {bundle: b2}}\n"
		added := "steps:\n  - operator: {act: schedule-add, body: {after: 1m, act: level, body: {bundle: b2}}}\n"
		// m2 has no platform tree: a scenario with no needs runs on it, one that needs relay does not.
		for name, body := range map[string]string{"a step": step, "an entry": entry, "a step's schedule-add": added} {
			t.Run(name+" on a machine with no tree is refused", func(t *testing.T) {
				if err := checks(scRoost(t, map[string]string{"s1.yaml": scHead + body})); fmt.Sprint(err) != said {
					t.Errorf("Check = %v, want %q", err, said)
				}
			})
			t.Run(name+" where every machine that runs it has a tree is taken", func(t *testing.T) {
				if err := checks(scRoost(t, map[string]string{"s1.yaml": scHead + "needs: [relay]\n" + body})); err != nil {
					t.Errorf("Check = %v, want it taken", err)
				}
			})
		}
		t.Run("another act on a machine with no tree is taken", func(t *testing.T) {
			body := scHead + "schedule:\n  - {after: 1m, act: clock-scale, body: {scale: 2}}\n" +
				"steps:\n  - operator: {act: schedule-add, body: {after: 1m, act: clock-scale, body: {scale: 2}}}\n"
			if err := checks(scRoost(t, map[string]string{"s1.yaml": body})); err != nil {
				t.Errorf("Check = %v, want it taken", err)
			}
		})
	})
}
