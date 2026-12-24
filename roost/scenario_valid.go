// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform"
)

// name is what a role, a parameter and a saved name are; stepName a step's name.
var (
	name     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	stepName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,63}$`)
)

// Placeholder is a whole name in braces, which a scenario puts a value for; a name saved earlier has a $ before it.
var Placeholder = regexp.MustCompile(`\{(\$?[A-Za-z0-9][A-Za-z0-9._-]{0,63})\}`)

// The kinds of answer an expect judges.
type answer int

const (
	ofRedfish answer = iota // a Redfish answer
	ofClient                // a run of the client
	ofStatus                // the operator's status
	ofIPMI                  // the answer of a command over IPMI
)

// checker holds what a scenario has named so far, as its steps are read in order.
type checker struct {
	s     *Scenario
	roles map[string]bool
	saved map[string]bool // what an earlier step of the scope saved
	used  map[string]bool // every name saved anywhere
	// tokens are the names a session token was saved under, which a client is given only as its token, in a file.
	tokens map[string]bool
}

var (
	methods  = []string{"GET", "POST", "PATCH", "PUT", "DELETE"}
	outcomes = []string{"ok", "refused", "not-found"}
	headers  = []string{"Location", "ETag", "X-Auth-Token"}
	auths    = []string{"basic", "session", "token"}
	// options are the whole options the client may be given: no other dash-led argument is read, so none can set what the
	// harness sets (the address, the login, the token, the authentication, the certificate check, the timeout and the
	// configuration) however it is clustered or attached.
	options = []string{"-I", "-l", "-L", "-M", "-m", "-i", "-P", "-F", "-1", "-a", "-E"}
)

// exitOK says whether s is an exit a client's run may be held to: nonzero, or a number from 0 to 255 written as decimal
// writes it.
func exitOK(s string) bool {
	n, err := strconv.Atoi(s)
	return s == "nonzero" || err == nil && n >= 0 && n <= maxExit && strconv.Itoa(n) == s
}

// maxExit is the greatest exit status a process has.
const maxExit = 255

// valid checks what decoding cannot: the names it uses are declared and the closed lists hold them, its paths and
// pointers are well formed, its placeholders resolve, and every bound the reader does not already keep holds.
func (s *Scenario) valid() error {
	c := &checker{s: s, roles: map[string]bool{}, saved: map[string]bool{}, used: map[string]bool{}, tokens: map[string]bool{}}
	if err := c.header(); err != nil {
		return err
	}
	if err := c.expand(); err != nil {
		return err
	}
	if err := c.schedule(); err != nil {
		return err
	}
	if len(s.Steps)+len(s.Schedule) == 0 || s.Steps != nil && len(s.Steps) == 0 || len(s.Require)+len(s.Steps) > maxSteps {
		return bad("no steps, or more steps than allowed")
	}
	for _, st := range s.Require {
		if err := c.step(st, true); err != nil {
			return err
		}
		// A require is judged against the capture, with nothing sent: one read of a path, once.
		if st.Wait == nil || st.Wait.Request == nil || st.Wait.Polls > 1 || st.Wait.Retry != 0 {
			return bad("a require that is not one read of a path, judged once")
		}
		if e := st.Wait.Expect; e != nil && (len(e.Headers) > 0 || e.Captured != nil && e.Captured.Head) {
			return bad("a require that checks a head, which nothing was sent to give")
		}
	}
	// What the checks before the steps saved is not carried to them: the node they ran on is thrown away.
	c.saved = map[string]bool{}
	for i, st := range s.Steps {
		if err := c.step(st, false); err != nil {
			if st.overIPMI() {
				return placed(i, err)
			}
			return err
		}
		// A clock advance made again would move the clock past the day a wait's rounds are held to.
		if st.Wait != nil && st.Wait.Retry > 0 && (i == 0 || s.Steps[i-1].Wait != nil ||
			s.Steps[i-1].Operator != nil && s.Steps[i-1].Operator.Act == "clock-advance") {
			return bad("a wait that retries with no step before it, or a wait or a clock advance before it")
		}
	}
	return nil
}

// reservedRoles are the names a scenario's roles may not take: the response's root and a list's item.
var reservedRoles = []string{"root", "item"}

func (c *checker) header() error {
	s := c.s
	for i, n := range s.Needs {
		switch {
		case !slices.Contains(Features, n) && !slices.Contains(platform.CapabilityNames(), n):
			return bad("a need tyto does not know")
		case slices.Contains(s.Needs[:i], n):
			return bad("a need named twice")
		}
	}
	for i, r := range s.Roles {
		if len(s.Roles) > maxScenRoles || !name.MatchString(r) || slices.Contains(reservedRoles, r) ||
			slices.Contains(s.Roles[:i], r) {
			return bad("more roles than allowed, or one that is not a name, or named twice")
		}
		c.roles[r] = true
	}
	if len(s.With) > maxWith {
		return bad("more parameters than allowed")
	}
	for n, p := range s.With {
		if !name.MatchString(n) || slices.Contains(reservedRoles, n) || c.roles[n] {
			return bad("a parameter that is not a name, or is named as a role")
		}
		if !p.fits() {
			return bad("a parameter over its limits")
		}
	}
	if err := c.start(s.Start); err != nil {
		return err
	}
	if len(s.Machines) > maxScenarios {
		return bad("more machines than allowed")
	}
	for n, o := range s.Machines {
		if !ValidID(n) {
			return bad("a machine that is not named by an id")
		}
		if err := c.start(o.Start); err != nil {
			return err
		}
		for k, p := range o.With {
			if base, ok := s.With[k]; !ok || base.IsList != p.IsList || !p.fits() {
				return bad("a parameter the scenario does not declare, of another kind, or over its limits")
			}
		}
	}
	return nil
}

// fits says whether the parameter is within the bytes and entries a parameter may hold.
func (p Param) fits() bool {
	if s, ok := p.Scalar.(string); ok && len(s) > maxWithText {
		return false
	}
	return len(p.List) <= maxWithList && !slices.ContainsFunc(p.List, func(s string) bool { return len(s) > maxWithText })
}

func (c *checker) start(st *Start) error {
	if st == nil {
		return nil
	}
	if !ValidID(st.Bundle) {
		return bad("a start bundle that is not named by an id")
	}
	return nil
}

func (c *checker) step(st Step, require bool) error {
	if st.Name != "" && !stepName.MatchString(st.Name) {
		return bad("a step name that is not a name")
	}
	kinds := 0
	for _, given := range []bool{st.Session != nil, st.Client != nil, st.Operator != nil, st.Wait != nil, st.Bundle != nil,
		st.IPMI != nil} {
		if given {
			kinds++
		}
	}
	switch {
	case kinds != 1:
		return bad("a step of no kind, or of more than one")
	case require && st.Session == nil && st.Wait == nil:
		return bad("a check before the steps that is not a read")
	case st.Session != nil:
		return c.session(st.Session, require)
	case st.Client != nil:
		return c.client(st.Client)
	case st.Operator != nil:
		return c.act(st.Operator)
	case st.Wait != nil:
		return c.wait(st.Wait)
	case st.IPMI != nil:
		return c.ipmi(st.IPMI)
	}
	return c.bundle(st.Bundle)
}

func (c *checker) session(se *Session, require bool) error {
	l := se.Login
	if !l.Admin {
		if l.User == "" || l.Password == "" {
			return bad("a session of no login")
		}
		if err := c.login(l); err != nil {
			return err
		}
	}
	if len(se.Requests) == 0 || len(se.Requests) > maxRequests {
		return bad("a session of no requests, or more than allowed")
	}
	for i := range se.Requests {
		r := &se.Requests[i]
		if require && r.Method != "GET" {
			return bad("a check before the steps that is not a read")
		}
		if err := c.request(r, ofRedfish); err != nil {
			return err
		}
		c.keep(r.Save)
	}
	return nil
}

func (c *checker) login(l Login) error {
	if !l.Admin && (len(l.User) > maxText || len(l.Password) > maxText) {
		return bad("a login over its limits")
	}
	if err := c.tmpl(l.User, false, false); err != nil {
		return err
	}
	return c.tmpl(l.Password, false, false)
}

// keep makes what a request saved known to those after it.
func (c *checker) keep(saves []Save) {
	for _, sv := range saves {
		c.saved[sv.Name] = true
		if sv.Header == "X-Auth-Token" {
			c.tokens[sv.Name] = true
		}
	}
}

// controlled says whether s holds a control byte, which no program can be given as an argument.
func controlled(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// token says whether a text names a saved session token.
func (c *checker) token(s string) bool {
	for _, m := range Placeholder.FindAllStringSubmatch(s, -1) {
		if n, saved := strings.CutPrefix(m[1], "$"); saved && c.tokens[n] {
			return true
		}
	}
	return false
}

// request checks one request, of a session or a wait's poll.
func (c *checker) request(r *Request, as answer) error {
	item := r.Each != nil
	if !slices.Contains(methods, r.Method) {
		return bad("a method tyto does not use")
	}
	if item {
		if !c.saved[r.Each.In] || r.Each.Pick != "" && !pointerOK(r.Each.Pick) {
			return bad("an each over a list not saved earlier, or by a pointer that is no pointer")
		}
		if len(r.Save) > 0 {
			return bad("a save in a request that repeats")
		}
	}
	if r.Body.Set {
		if r.Method == "GET" || r.Method == "DELETE" {
			return bad("a body on a request that takes none")
		}
		if r.Body.Bad {
			return bad("a body that is not JSON as JSON writes it")
		}
		left := maxBodyJSON
		if err := c.walk(r.Body.V, &left, item); err != nil {
			return err
		}
	}
	if err := c.path(r.Path, item); err != nil {
		return err
	}
	if r.Match.Path != "" {
		if err := c.path(r.Match.Path, item); err != nil {
			return err
		}
	}
	if err := c.expect(r.Expect, as, item); err != nil {
		return err
	}
	return c.saves(r.Save, as)
}

// walk checks a JSON value: left bytes of it as it is encoded, its text a template, its member names no template.
func (c *checker) walk(v any, left *int, item bool) error {
	spend := func(n int) error {
		if left == nil {
			return nil
		}
		if *left -= n; *left < 0 {
			return bad("a body over 64 KiB as encoded")
		}
		return nil
	}
	quoted := func(s string) int {
		b, _ := json.Marshal(s)
		return len(b)
	}
	switch v := v.(type) {
	case nil:
		return spend(4)
	case bool:
		return spend(len(map[bool]string{true: "true", false: "false"}[v]))
	case Number:
		return spend(len(v))
	case string:
		if err := spend(quoted(v)); err != nil {
			return err
		}
		return c.tmpl(v, true, item)
	case []any:
		if err := spend(2 + max(len(v)-1, 0)); err != nil {
			return err
		}
		for _, e := range v {
			if err := c.walk(e, left, item); err != nil {
				return err
			}
		}
	case Object:
		if err := spend(2 + max(len(v)-1, 0)); err != nil {
			return err
		}
		for _, m := range v {
			if strings.ContainsAny(m.Name, "{}") {
				return bad("a brace in a member name")
			}
			if err := spend(quoted(m.Name) + 1); err != nil {
				return err
			}
			if err := c.walk(m.Value, left, item); err != nil {
				return err
			}
		}
	}
	return nil
}

// tmpl checks a text that holds placeholders: each is in the closed set, at most so many, and no brace is left that is
// not part of one. A list takes the place of a whole text only where whole says it may.
func (c *checker) tmpl(s string, whole, item bool) error {
	at := Placeholder.FindAllStringSubmatchIndex(s, -1)
	if len(at) > maxPlaceholders || strings.ContainsAny(Placeholder.ReplaceAllString(s, ""), "{}") {
		return bad("more placeholders than allowed in one text, or a brace that is no placeholder")
	}
	for _, m := range at {
		list, ok := c.resolve(s[m[2]:m[3]], item)
		if !ok {
			return bad("a placeholder outside the closed set")
		}
		if list && (!whole || m[0] != 0 || m[1] != len(s)) {
			return bad("a list parameter in the middle of a text")
		}
	}
	return nil
}

// resolve says whether a placeholder's name is in the closed set, and whether it is a list.
func (c *checker) resolve(n string, item bool) (list, ok bool) {
	if saved, found := strings.CutPrefix(n, "$"); found {
		return false, c.saved[saved]
	}
	if p, found := c.s.With[n]; found {
		return p.IsList, true
	}
	return false, n == "root" || n == "item" && item || c.roles[n]
}

// path checks a request path as written: under /redfish, or leading with a placeholder, which stands for a whole path.
func (c *checker) path(p string, item bool) error {
	if p == "" || len(p) > maxPathText {
		return bad("a path of no bytes, or over 2 KiB")
	}
	if err := c.tmpl(p, false, item); err != nil {
		return err
	}
	stand := p
	if strings.HasPrefix(p, "{") {
		stand = "/redfish/x" + p[Placeholder.FindStringIndex(p)[1]:]
	}
	stand = Placeholder.ReplaceAllString(stand, "x")
	if !PathOK(stand) {
		return bad("a path outside /redfish, or with an empty segment but one trailing slash, a dot segment, " +
			"a backslash or a fragment, or a query that is empty or holds a space, a byte outside printable ASCII or a " +
			"second question mark")
	}
	return nil
}

// argOK says whether a is an argument of the client as written: within its length, no control byte, no URL, and, where it
// leads with a dash, one of the options (a token never does). A tool's arguments are its roost's own, so a dash is no
// matter.
func argOK(a string, token, tool bool) bool {
	if a == "" {
		return true // an empty one is refused on its own
	}
	switch {
	case len(a) > maxText, strings.Contains(a, "://"), controlled(a):
		return false
	case a[0] == '-':
		return !token && (tool || slices.Contains(options, a))
	}
	return true
}

// pointerOK says whether p is a JSON Pointer of at most so many bytes and segments, with no control byte or brace.
func pointerOK(p string) bool {
	tokens, ok := redfish.Tokens(p)
	return ok && len(p) <= maxPointer && len(tokens) <= maxSegments &&
		!strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f || r == '{' || r == '}' })
}

// expect checks what an answer of kind as must be.
func (c *checker) expect(e *Expect, as answer, item bool) error {
	if e == nil {
		return nil
	}
	checks := len(e.At) + len(e.Excludes) + len(e.Headers)
	for _, given := range []bool{e.Outcome != "", e.Status != nil, e.Exit != "", e.Captured != nil, len(e.Contains) > 0,
		e.Golden != "", e.Code != nil, e.Length != nil, e.Login != ""} {
		if given {
			checks++
		}
	}
	switch {
	case checks == 0 || checks > maxChecks:
		return bad("an expect of no checks, or more than allowed")
	case e.Code != nil || e.Length != nil || e.Login != "":
		return bad("a code, a length or a login of an answer that is not an ipmi command's")
	case e.Outcome != "" && (as != ofRedfish || !slices.Contains(outcomes, e.Outcome)),
		e.Status != nil && (as == ofStatus || *e.Status < 100 || *e.Status > 599 || e.Outcome != ""),
		e.Exit != "" && (as != ofClient || !exitOK(e.Exit)):
		return bad("an outcome, status or exit that is not one of its answer's")
	}
	if err := c.headers(e.Headers, as, item); err != nil {
		return err
	}
	if len(e.Contains) > 0 && as != ofClient {
		return bad("a contains check of an answer that is not a client's or a tool's")
	}
	if e.Golden != "" && as != ofClient {
		return bad("a golden check of an answer that is not a client's or a tool's")
	}
	for p, t := range e.At {
		if !pointerOK(p) {
			return bad("a pointer that is no pointer")
		}
		if t.Op == "" {
			// YAML leaves a null as the zero Test without reading it; it is the JSON null, tested for equality.
			t = Test{Op: "equal"}
			e.At[p] = t
		}
		if t.Mask != "" {
			return bad("a mask of a value that is not bytes")
		}
		if err := c.test(t, item); err != nil {
			return err
		}
	}
	for _, x := range e.Excludes {
		if x == "" || len(x) > maxText {
			return bad("an excluded text of no bytes, or over 256")
		}
		if err := c.tmpl(x, false, item); err != nil {
			return err
		}
	}
	if len(e.Contains) > maxContains ||
		slices.ContainsFunc(e.Contains, func(x string) bool { return x == "" || len(x) > maxText }) {
		return bad("a contains check of more than 64 texts, or of one outside 1 to 256 bytes")
	}
	for _, x := range e.Contains {
		if err := c.tmpl(x, false, item); err != nil {
			return err
		}
	}
	if e.Golden != "" && !ValidID(e.Golden) {
		return bad("a golden of a name that is no name of the layout")
	}
	return c.captured(e.Captured, as, item)
}

// headerName is a header's name as a scenario writes one: a letter, then letters, digits and hyphens.
var headerName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)

// headers checks the headers an answer must carry: a Redfish answer's, each by a name no other has in any case, with a
// value of printable ASCII within the length of a text and with no space at either end, whose placeholders resolve, or
// none, for a header it lacks.
func (c *checker) headers(hs map[string]*HeaderValue, as answer, item bool) error {
	if len(hs) > 0 && as != ofRedfish {
		return bad("a header check of an answer with no head, or of a name that is no header name or is named twice")
	}
	seen := make(map[string]bool, len(hs))
	for n, v := range hs {
		lower := strings.ToLower(n)
		if !headerName.MatchString(n) || seen[lower] {
			return bad("a header check of an answer with no head, or of a name that is no header name or is named twice")
		}
		seen[lower] = true
		if v == nil {
			continue
		}
		// HTTP trims a value's surrounding spaces, so a value written with them could never be met.
		if s := string(*v); len(s) > maxText || strings.TrimSpace(s) != s ||
			strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r >= 0x7f }) {
			return bad("a header check of a value that is not printable ASCII, has a space at either end, or is over 256 bytes")
		}
		if err := c.tmpl(string(*v), false, item); err != nil {
			return err
		}
	}
	return nil
}

func (c *checker) captured(k *Captured, as answer, item bool) error {
	if k == nil {
		return nil
	}
	b, j := k.Bytes, k.JSON
	given := func(p PathRef) bool { return p.Own || p.Path != "" }
	switch {
	case given(b) && given(j), !given(b) && !given(j) && !k.Head, !given(j) && len(k.Except) > 0, as == ofStatus,
		k.Head && as != ofRedfish:
		return bad("a capture check of neither bytes, JSON nor head, or of both bytes and JSON, or an except of bytes, " +
			"or of an operator status, or a head of an answer that has none")
	case as == ofClient && (b.Own || j.Own):
		return bad("a capture check of a client's answer with no path")
	case slices.ContainsFunc(k.Except, func(p string) bool { return !pointerOK(p) }) || len(k.Except) > maxChecks:
		return bad("an except that is no pointer, or more than allowed")
	}
	for _, p := range []string{b.Path, j.Path} {
		if p != "" {
			return c.path(p, item)
		}
	}
	return nil
}

func (c *checker) test(t Test, item bool) error {
	switch t.Op {
	case "same":
		if !c.saved[t.Name] {
			return bad("a same of a name saved by no earlier step")
		}
	case "oneOf":
		if t.Value.Row != "" || t.Value.Err != "" {
			return c.operand(t.Value, item)
		}
		if len(t.Values) == 0 || len(t.Values) > maxOneOf {
			return bad("a oneOf of no values, or of more than allowed")
		}
		for i := range t.Values {
			if err := c.operand(t.Values[i], item); err != nil {
				return err
			}
		}
	default:
		return c.operand(t.Value, item)
	}
	return nil
}

// operand checks a value a test compares with: JSON, or the name of a row.
func (c *checker) operand(o Operand, item bool) error {
	switch {
	case o.Err != "":
		return bad(o.Err)
	case o.Row != "":
		return nil
	}
	return c.walk(o.V, nil, item)
}

// saves checks what a request keeps of its answer: each under a name no other has, at a pointer, or a header, or the
// answer whole, and at most so many names in all.
func (c *checker) saves(list []Save, as answer) error {
	for _, sv := range list {
		forms := 0
		for _, given := range []bool{sv.At != "", sv.Header != "", sv.Answer} {
			if given {
				forms++
			}
		}
		switch {
		case !name.MatchString(sv.Name) || c.used[sv.Name] || len(c.used) >= maxSaves:
			return bad("a saved name that is no name, or taken, or more names than allowed")
		case as == ofIPMI:
			if err := numbers(sv.Length); err != nil {
				return err
			}
			if !ipmiSave(sv) {
				return bad("a save that is not of bytes the answer of an ipmi command can hold")
			}
		case sv.Length != nil:
			return bad("a save of a length of an answer that is not an ipmi command's")
		case forms != 1, sv.At != "" && !pointerOK(sv.At),
			sv.Header != "" && (as == ofClient || !slices.Contains(headers, sv.Header)):
			return bad("a save of no form or more than one, of a pointer that is no pointer, or of a header not kept")
		}
		c.used[sv.Name] = true
	}
	return nil
}

func (c *checker) client(t *Client) error {
	named := t.Name
	if t.Tool != "" {
		named = t.Tool
	}
	switch {
	case t.Name != "" && t.Tool != "":
		return bad("a client of both a name and a tool")
	case !name.MatchString(named):
		return bad("a client of no name, or of a name that is not one")
	case !slices.Contains(auths, t.Auth):
		return bad("an authentication tyto does not know")
	case (t.Auth == "token") != (t.Token != "") || t.Auth == "token" && t.Login != nil:
		return bad("a token with a login or another authentication, or a token authentication with none")
	case len(t.Args) == 0 || len(t.Args) > maxArgs:
		return bad("a client run of no arguments, or more than allowed")
	}
	if t.Login != nil {
		if err := c.login(*t.Login); err != nil {
			return err
		}
	}
	if t.Token != "" && !argOK(t.Token, true, false) {
		return bad("an argument over 256 bytes or holding a control byte, an option outside the closed list, or a URL")
	}
	for _, a := range append([]string{t.Token}, t.Args...) {
		if !argOK(a, false, t.Tool != "") {
			return bad("an argument over 256 bytes or holding a control byte, an option outside the closed list, or a URL")
		}
		if err := c.tmpl(a, false, false); err != nil {
			return err
		}
	}
	if slices.Contains(t.Args, "") {
		return bad("an empty argument")
	}
	if slices.ContainsFunc(t.Args, c.token) {
		return bad("a saved session token in a client's arguments")
	}
	if t.Data.Set {
		if t.Data.Bad {
			return bad("a body that is not JSON as JSON writes it")
		}
		left := maxBodyJSON
		if err := c.walk(t.Data.V, &left, false); err != nil {
			return err
		}
	}
	if err := c.expect(t.Expect, ofClient, false); err != nil {
		return err
	}
	if err := c.saves(t.Save, ofClient); err != nil {
		return err
	}
	c.keep(t.Save)
	return nil
}

// actName is an operation id of the operator API.
var actName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// actNeeds are the acts that only a machine with a capability can take, and the capability each needs: a scenario that
// names one fails at check, never on a machine that lacks it.
var actNeeds = map[string]string{"desync-arm": "desync", "desync-clear": "desync", "update-expect": "firmware-update",
	"update-expect-clear": "firmware-update", "update-refuse": "firmware-update", "update-refuse-clear": "firmware-update",
	"update-stall": "firmware-update", "update-stall-clear": "firmware-update", "surface-set": "surface-life"}

// needs refuses the act that only a machine with a capability can take, where the scenario does not need it.
func (c *checker) needs(act string) error {
	if need, ok := actNeeds[act]; ok && !slices.Contains(c.s.Needs, need) {
		return bad("an act that needs a capability the scenario does not need")
	}
	return nil
}

// schedule checks the entries of the schedule: as many as allowed, each a wait of no less than none and an act judged as
// a step's is, whose body can name nothing a run saves, since nothing has been saved when they are loaded. What the
// operator API holds of an act, its bounds and the acts an entry may not name is for the check of the whole roost.
func (c *checker) schedule() error {
	if c.s.Schedule != nil && (len(c.s.Schedule) == 0 || len(c.s.Schedule) > maxSchedule) {
		return bad("a schedule of no entries, or of more than 256")
	}
	for _, e := range c.s.Schedule {
		if e.After == nil || *e.After < 0 {
			return bad("a scheduled act with no wait, or with a negative one")
		}
		if err := c.act(&Operator{Act: e.Act, Body: e.Body}); err != nil {
			return err
		}
	}
	return nil
}

// act checks what an operator step can be checked of alone: the name is shaped as an operation id and the body is a
// closed object. Whether the operator API has the act and takes the body is for the check of the whole roost.
func (c *checker) act(o *Operator) error {
	if !actName.MatchString(o.Act) {
		return bad("an act that is not an operation id")
	}
	if err := c.needs(o.Act); err != nil {
		return err
	}
	body, object := o.Body.V.(Object)
	if !o.Body.Set || o.Body.Bad || !object {
		return bad("an act of no body, or of one that is not an object")
	}
	if o.Act == "schedule-add" {
		// The act an entry holds is judged as a step's is: a name no placeholder stands for, so that its need is known.
		for _, m := range body {
			if inner, ok := m.Value.(string); ok && m.Name == "act" {
				if Placeholder.MatchString(inner) {
					return bad("a scheduled act that is named by a placeholder")
				}
				if err := c.needs(inner); err != nil {
					return err
				}
			}
		}
	}
	left := maxBodyJSON
	if err := c.walk(o.Body.V, &left, false); err != nil {
		return err
	}
	if o.Expect != nil && (o.Expect.Status < 100 || o.Expect.Status > 599) {
		return bad("an act expected to answer a status that is none")
	}
	return nil
}

func (c *checker) wait(w *Wait) error {
	r := w.Request
	every, polls := time.Duration(w.Every), w.Polls
	switch {
	case w.IPMI != nil && (r != nil || w.OperatorStatus):
		return bad("a wait of an ipmi command and of something else")
	case (r != nil) == (w.OperatorStatus || w.IPMI != nil), w.Expect == nil:
		return bad("a wait of a request and a status, or of neither, or of no expect")
	case polls < 1 || polls > maxPolls || every < 0 || every > maxSpan || polls > 1 && every == 0 ||
		every > maxSpan/time.Duration(polls):
		return bad("a wait of polls outside 1 to 1024, an interval outside 24 hours, or no interval, or over 24 hours in all")
	case w.Retry < 0 || w.Retry > maxRetries || every*time.Duration(polls) > maxSpan/time.Duration(w.Retry+1):
		return bad("a wait that retries outside 0 to 16 times, or over 24 hours in all")
	}
	if i := w.IPMI; i != nil {
		if i.Expect != nil || len(i.Save) > 0 {
			return bad("a wait's ipmi command with an expect or a save of its own")
		}
		if err := c.ipmi(i); err != nil {
			return err
		}
		return c.ipmiExpect(w.Expect)
	}
	as := ofStatus
	if r != nil {
		if r.Method != "GET" || r.Each != nil || len(r.Save) > 0 || r.Expect != nil || r.Body.Set ||
			r.Match != (PathRef{}) {
			return bad("a wait's request that is not a plain read")
		}
		if err := c.request(r, ofRedfish); err != nil {
			return err
		}
		as = ofRedfish
	}
	return c.expect(w.Expect, as, false)
}

func (c *checker) bundle(b *BundleStep) error {
	if b.Bundle == "" || len(b.Bundle) > maxText || !strings.Contains(b.Bundle, "{") && !ValidID(b.Bundle) {
		return bad("a bundle that is no id")
	}
	return c.tmpl(b.Bundle, false, false)
}
