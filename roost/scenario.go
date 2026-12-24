// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/yamlread"
)

// scenarios is the layout's directory of scenarios.
const scenarios = "scenarios"

// The limits on a directory of scenarios: bytes per file, files, and bytes in all; and on one file, its nodes, the
// entries of one mapping or sequence, and its nesting. The nodes of a roost's scenarios share the roost-wide budget a
// roost's machines have, one reader for each kind. Then what a scenario holds: its steps, the requests of a session,
// the checks of an expect, the names it saves, the parameters it gives, the roles it names, a body as encoded, a
// path, a pointer and its segments, a short text, and the arguments of a client.
var (
	maxScenarioFile, maxScenarios, maxScenarioTotal    = 384 << 10, 256, 16 << 20
	maxScenarioNodes, maxScenarioWidth, maxScenarioDep = 64 << 10, 4 << 10, 32
	maxSteps, maxRequests, maxChecks, maxSaves         = 1024, 256, 64, 64
	maxWith, maxWithText, maxWithList, maxScenRoles    = 64, 1 << 10, 64, 32
	maxBodyJSON, maxPathText, maxPointer, maxSegments  = 64 << 10, 2 << 10, 1 << 10, 32
	maxText, maxArgs, maxPlaceholders, maxPolls        = 256, 32, 16, 1024
	maxOneOf, maxContains, maxNamedChecks              = 64, 64, 64
	maxSchedule, maxRetries                            = 256, 16
)

// maxCheckBytes is the most the named checks of a scenario may hold, as the text of their names, keys and values.
const maxCheckBytes = 16 << 10

// maxSpan is the longest a wait's polls may run, and the longest one advance of the clock or one wait's every may be.
const maxSpan = 24 * time.Hour

// The refusals of a scenario, after the yamlread kinds, each naming the file and quoting nothing of it. The last
// six are found only by a check of the whole roost.
var (
	ErrScenario  = errors.New("is not a valid scenario")
	ErrNoRole    = errors.New("names a role no family has")
	ErrNoMachine = errors.New("names a machine the roost does not have")
	ErrNoBundle  = errors.New("names a bundle a machine that would run it lacks")
	ErrNoLevel   = errors.New("names a level act a machine that would run it cannot take")
	ErrNoTool    = errors.New("names a tool the roost does not have")
	ErrToolUse   = errors.New("uses a tool in a way its definition does not allow")
)

// Scenario is one scenario file: plain data, a list of steps run against a machine, with no branch, no expression and
// no loop but Each over a list the run has read. Placeholders are the closed set of whole names {root}, {item}, one
// for each of Roles, one for each of With, and {$name} for what a step saved earlier; nothing is evaluated.
type Scenario struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	// Needs are the features and capabilities a machine must have to run it, and Roles the family roles whose
	// placeholders it uses; a machine without them is not one it runs on.
	Needs []string `yaml:"needs"`
	Roles []string `yaml:"roles"`
	// With are its named parameters: a JSON scalar, or a flat list of strings.
	With map[string]Param `yaml:"with"`
	// Start is the bundle the node starts on, and the switches the machine's capture uses.
	Start *Start `yaml:"start"`
	// Machines give, by machine name, a start and parameters of their own in place of these.
	Machines map[string]Override `yaml:"machines"`
	// Checks are named expects, each used by its name where an expect goes, and each used at least once. They are
	// substituted as written, so a check has no place of its own: its placeholders resolve where it is used.
	Checks map[string]Expect `yaml:"checks"`
	// Schedule is what the node does to itself: operator acts, each a wait after the node is loaded with them, the
	// first of them before the steps run. It is the scenario's, whatever the machine; a machine's own entry changes
	// only the parameters the bodies are filled with.
	Schedule []ScheduleEntry `yaml:"schedule"`
	// Require are read-only checks, run before the steps, which a machine that fails them is not run on.
	Require []Step `yaml:"require"`
	Steps   []Step `yaml:"steps"`
}

// ScheduleEntry is an act of the operator API and its body, due After the node is loaded with it, on the node's clock.
// After is none where the scenario gives none, which is no wait of zero.
type ScheduleEntry struct {
	After *Duration `yaml:"after"`
	Act   string    `yaml:"act"`
	Body  Doc       `yaml:"body"`
}

// Param is a parameter: a scalar as JSON holds one (a string, a Number, a bool or nil), or a list of strings.
type Param struct {
	Scalar any
	List   []string
	IsList bool
}

// Substitute is s with each placeholder put the text of its parameter in, and whether every one is a scalar parameter
// that with gives, as the scenarios' runs put it in.
func Substitute(s string, with map[string]Param) (string, bool) {
	var b strings.Builder
	last := 0
	for _, m := range Placeholder.FindAllStringSubmatchIndex(s, -1) {
		p, ok := with[s[m[2]:m[3]]]
		if !ok || p.IsList {
			return "", false
		}
		b.WriteString(s[last:m[0]])
		switch v := p.Scalar.(type) {
		case string:
			b.WriteString(v)
		case Number:
			b.WriteString(string(v))
		case bool:
			b.WriteString(strconv.FormatBool(v))
		default:
			b.WriteString("null")
		}
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String(), true
}

// Start is a bundle of a platform tree.
type Start struct {
	Bundle string `yaml:"bundle"`
}

// Override is a machine's own start and parameters; each names a parameter the scenario declares, of its kind.
type Override struct {
	Start *Start           `yaml:"start"`
	With  map[string]Param `yaml:"with"`
}

// Step is one step: a name, which documents it and is never printed, and exactly one of the seven kinds, of which Request
// is a session of one request, written short; reading a scenario expands it into that session.
type Step struct {
	Name     string      `yaml:"name"`
	Session  *Session    `yaml:"session"`
	Request  *OneRequest `yaml:"request"`
	IPMI     *IPMI       `yaml:"ipmi"`
	Client   *Client     `yaml:"client"`
	Operator *Operator   `yaml:"operator"`
	Wait     *Wait       `yaml:"wait"`
	Bundle   *BundleStep `yaml:"bundle"`
}

// Login is the administrator, or a user and password.
type Login struct {
	Admin          bool
	User, Password string
}

// Session is a login, the requests in order, and a logout on every way out.
type Session struct {
	Login    Login     `yaml:"login"`
	Requests []Request `yaml:"requests"`
}

// OneRequest is a session that holds one request: the login, and the request's own members beside it.
type OneRequest struct {
	Login   Login `yaml:"login"`
	Request `yaml:",inline"`
}

// PathRef is a path, or the choice of the request's own: written as true.
type PathRef struct {
	Own  bool
	Path string
}

// Request is one request: Match sends If-Match with the ETag last read of its own path or of the path named, and
// Each repeats it once for each element of a saved list, as {item}.
type Request struct {
	Method string  `yaml:"method"`
	Path   string  `yaml:"path"`
	Body   Doc     `yaml:"body"`
	Match  PathRef `yaml:"match"`
	Expect *Expect `yaml:"expect"`
	Save   []Save  `yaml:"save"`
	Each   *Each   `yaml:"each"`
}

// Each is a saved list, and the pointer to the string of each element that is the item, the element itself where
// there is none.
type Each struct {
	In   string `yaml:"in"`
	Pick string `yaml:"pick"`
}

// Save keeps one thing of an answer under Name: the value at a pointer, a header, or the answer whole. Of the answer of an
// ipmi command it is the bytes from the offset At on, Length of them or all, kept as hexadecimal text.
type Save struct {
	Name   string `yaml:"name"`
	At     string `yaml:"at"`
	Length *Num   `yaml:"length"`
	Header string `yaml:"header"`
	Answer bool   `yaml:"answer"`
}

// Expect is what an answer must be, each check made: its class (Outcome or Status; for a client, Exit, a number from 0 to
// 255 or nonzero), the Headers it must carry, the values At pointers, what is Captured, and what its body must Exclude. Of
// an ipmi command it is the completion Code, none being zero, the Length of the data after it, and the bytes At offsets into
// that data; or, with nothing else, that the Login is refused.
type Expect struct {
	// use is the name of a check of the scenario, written where the expect goes in its place.
	use     string
	Outcome string `yaml:"outcome"`
	Status  *int   `yaml:"status"`
	Exit    string `yaml:"exit"`
	// Headers are header values, by header name, which the name matches without regard to case. A nil value says the
	// header is absent.
	Headers  map[string]*HeaderValue `yaml:"headers"`
	At       map[string]Test         `yaml:"at"`
	Captured *Captured               `yaml:"captured"`
	Excludes []string                `yaml:"excludes"`
	// Contains are texts the output of a client or a tool must hold, the positive twin of Excludes.
	Contains []string `yaml:"contains"`
	// Golden is the name of a file of the roost's goldens directory that the output of a client or a tool must equal, but
	// for the white space around either.
	Golden string `yaml:"golden"`
	Code   *Num   `yaml:"code"`
	Length *Num   `yaml:"length"`
	Login  string `yaml:"login"`
}

// Test judges the value at a pointer. Op is "equal" (a bare scalar, or the member equal), "not", "oneOf", "has" or
// "same". Value is the value of the first three but oneOf, Values of oneOf, Name the saved name of same. A value is
// JSON, or a mapping of the one member source: a row of the operator status. A oneOf of a source alone has it in Value
// and no Values: it takes the row, which must be a list, as its values. Mask, of a test of bytes alone, is the bits that
// count, in hexadecimal as the bytes are.
type Test struct {
	Op     string
	Mask   string
	Value  Operand
	Values []Operand
	Name   string
}

// Doc is a JSON value as a scenario writes it, decoded when the scenario is read: V is nil, a bool, a Number, a string,
// a []any or an Object, whose members keep their order, and Set says one was written. Bad says what was written is not
// JSON as JSON writes it, which the check of the scenario refuses.
type Doc struct {
	Set, Bad bool
	V        any
}

// UnmarshalYAML reads any value.
func (d *Doc) UnmarshalYAML(n *yaml.Node) error {
	v, err := value(n)
	*d = Doc{Set: true, V: v, Bad: err != nil}
	return nil
}

// Operand is what a test compares with: a JSON value, or Row, the name of a row of the operator's status. Err is why it
// is neither, in fixed words, which the check of the scenario refuses.
type Operand struct {
	Row string
	V   any
	Err string
}

// operandOf reads the operand a node writes: a value, or a mapping of the one member source.
func operandOf(n *yaml.Node) Operand {
	if n.Kind == yaml.MappingNode && sourced(n) {
		m, err := members(n, "source")
		row, ok := text(m["source"])
		if err != nil || !ok || row == "" || len(row) > maxText || strings.ContainsAny(row, "{}") {
			return Operand{Err: "a source that is not the name of a row"}
		}
		return Operand{Row: row}
	}
	v, err := value(n)
	if err != nil {
		return Operand{Err: "a value that is not JSON as JSON writes it"}
	}
	return Operand{V: v}
}

// sourced says whether a mapping has a member named source.
func sourced(n *yaml.Node) bool {
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == "source" {
			return true
		}
	}
	return false
}

// HeaderValue is the text a header must have once its placeholders are filled in, written as a YAML string.
type HeaderValue string

// UnmarshalYAML reads a string.
func (h *HeaderValue) UnmarshalYAML(n *yaml.Node) error {
	s, ok := text(n)
	if !ok {
		return errUnion
	}
	*h = HeaderValue(s)
	return nil
}

// Captured says the answer must be that of the capture at a path: its body, as Bytes, equal but for surrounding white
// space, or as JSON, equal but for the pointers Except lists, besides those the harness knows; and, when Head is set,
// its status and head, which a Redfish answer alone has. With neither Bytes nor JSON, Head is of the request's own path.
type Captured struct {
	Bytes  PathRef  `yaml:"bytes"`
	JSON   PathRef  `yaml:"json"`
	Head   bool     `yaml:"head"`
	Except []string `yaml:"except"`
}

// Client is one run of a client the harness carries by Name, or of a tool the roost holds by Tool, one of the two: Auth
// is basic, session or token, with Login or Token.
type Client struct {
	Name   string   `yaml:"name"`
	Tool   string   `yaml:"tool"`
	Auth   string   `yaml:"auth"`
	Login  *Login   `yaml:"login"`
	Token  string   `yaml:"token"`
	Args   []string `yaml:"args"`
	Data   Doc      `yaml:"data"` // a JSON body, which the client is given as -d
	Expect *Expect  `yaml:"expect"`
	Save   []Save   `yaml:"save"`
}

// Operator is one act of the operator API, named by its operation id, with its body. Expect is the status it must answer;
// absent, it must be carried out.
type Operator struct {
	Act    string          `yaml:"act"`
	Body   Doc             `yaml:"body"`
	Expect *OperatorExpect `yaml:"expect"`
}

// OperatorExpect is the status an act must answer.
type OperatorExpect struct {
	Status int `yaml:"status"`
}

// Wait polls a request, the operator's status, or a command over IPMI, until Expect holds, at most Polls times; after each
// poll that fails it, the clock advances by Every, or on a node whose clock is real the engine waits, no longer than Every,
// for the machine to come to rest. Where the polls run out, the step before the wait is made again, and the polls begun
// again, at most Retry times: as a client does with a controller that drops what it asked for while the machine moves.
type Wait struct {
	Request        *Request `yaml:"request"`
	IPMI           *IPMI    `yaml:"ipmi"`
	OperatorStatus bool     `yaml:"operatorStatus"`
	Expect         *Expect  `yaml:"expect"`
	Polls          int      `yaml:"polls"`
	Every          Duration `yaml:"every"`
	Retry          int      `yaml:"retry"`
}

// BundleStep moves the machine to another bundle of its tree.
type BundleStep struct {
	Bundle string `yaml:"bundle"`
}

// Duration is a length of time written as Go writes one: 31s, 5m, 1h.
type Duration time.Duration

// The unions are decoded by hand, leaf by leaf, since a node decoded inside an unmarshaler is read without the
// strictness of the document's decoder. Each refuses what it does not know, as a value of the wrong type.

var errUnion = errors.New("a union that is none of its forms")

// members is the members of a mapping node whose names are among names; a member not named is an error.
func members(n *yaml.Node, names ...string) (map[string]*yaml.Node, error) {
	if n.Kind != yaml.MappingNode {
		return nil, errUnion
	}
	out := make(map[string]*yaml.Node, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if k.Kind != yaml.ScalarNode || !slices.Contains(names, k.Value) {
			return nil, errUnion
		}
		out[k.Value] = n.Content[i+1]
	}
	return out, nil
}

// text is a string scalar's text, written as a YAML string, not a number, a bool or null.
func text(n *yaml.Node) (string, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" {
		return "", false
	}
	return n.Value, true
}

// UnmarshalYAML reads admin, or a mapping of user and password.
func (l *Login) UnmarshalYAML(n *yaml.Node) error {
	if s, ok := text(n); ok && s == "admin" {
		*l = Login{Admin: true}
		return nil
	}
	m, err := members(n, "user", "password")
	if err != nil {
		return err
	}
	user, ok1 := text(m["user"])
	pass, ok2 := text(m["password"])
	if !ok1 || !ok2 {
		return errUnion
	}
	*l = Login{User: user, Password: pass}
	return nil
}

// UnmarshalYAML reads true, or a path.
func (p *PathRef) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!bool" && n.Value == "true" {
		*p = PathRef{Own: true}
		return nil
	}
	s, ok := text(n)
	if !ok {
		return errUnion
	}
	*p = PathRef{Path: s}
	return nil
}

// UnmarshalYAML reads a duration in a string.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	s, ok := text(n)
	if !ok {
		return errUnion
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return errUnion
	}
	*d = Duration(v)
	return nil
}

// UnmarshalYAML reads a JSON scalar, or a list of strings.
func (p *Param) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.SequenceNode {
		list := make([]string, 0, len(n.Content))
		for _, e := range n.Content {
			s, ok := text(e)
			if !ok {
				return errUnion
			}
			list = append(list, s)
		}
		*p = Param{List: list, IsList: true}
		return nil
	}
	if n.Kind != yaml.ScalarNode {
		return errUnion
	}
	v, err := value(n)
	if err != nil {
		return errUnion
	}
	*p = Param{Scalar: v}
	return nil
}

var testOps = []string{"not", "oneOf", "has", "same", "equal"}

// UnmarshalYAML reads a scalar, equal as JSON, a mapping of the one member source, or a mapping of the one member of a
// test word. An object or a list to compare with is the operand of equal, so that a word added to the tests never
// changes what a mapping written now means. A mask may stand beside the one test word.
func (t *Test) UnmarshalYAML(n *yaml.Node) error {
	if rest, mask, ok := masked(n); ok {
		if err := t.UnmarshalYAML(rest); err != nil {
			return err
		}
		t.Mask = mask
		return nil
	}
	switch {
	case n.Kind == yaml.ScalarNode, n.Kind == yaml.MappingNode && sourced(n):
		*t = Test{Op: "equal", Value: operandOf(n)}
		return nil
	case n.Kind != yaml.MappingNode || len(n.Content) != 2 || !slices.Contains(testOps, n.Content[0].Value):
		return errUnion
	}
	op := n.Content[0].Value
	switch op {
	case "oneOf":
		if n.Content[1].Kind == yaml.MappingNode && sourced(n.Content[1]) {
			*t = Test{Op: op, Value: operandOf(n.Content[1])}
			return nil
		}
		if n.Content[1].Kind != yaml.SequenceNode {
			return errUnion
		}
		*t = Test{Op: op}
		for _, e := range n.Content[1].Content {
			t.Values = append(t.Values, operandOf(e))
		}
	case "same":
		s, ok := text(n.Content[1])
		if !ok {
			return errUnion
		}
		*t = Test{Op: op, Name: s}
	default:
		*t = Test{Op: op, Value: operandOf(n.Content[1])}
	}
	return nil
}

// masked is a mapping of a mask and one test word without its mask. A mask that is not a text of some bytes is given as a
// text that is no bytes, so that the check of the scenario refuses it.
func masked(n *yaml.Node) (rest *yaml.Node, mask string, ok bool) {
	if n.Kind != yaml.MappingNode || len(n.Content) != 4 {
		return nil, "", false
	}
	for i, word := range []int{2, 0} {
		if n.Content[2*i].Value == "mask" && slices.Contains(testOps, n.Content[word].Value) {
			if mask, _ = text(n.Content[2*i+1]); mask == "" {
				mask = "none"
			}
			return &yaml.Node{Kind: yaml.MappingNode, Content: n.Content[word : word+2]}, mask, true
		}
	}
	return nil, "", false
}

// ReadScenario reads one scenario file within its limits, refusing one that is not a valid scenario.
func ReadScenario(data []byte) (*Scenario, error) {
	return readScenario(data, nil)
}

// readScenario is ReadScenario charging the file's nodes to shared, when given.
func readScenario(data []byte, shared *yamlread.Reader) (*Scenario, error) {
	doc, err := yamlread.New(yamlread.Limits{Bytes: maxScenarioFile, Nodes: maxScenarioNodes, Width: maxScenarioWidth,
		Depth: maxScenarioDep, KeyWork: 2 * maxScenarioWidth * maxScenarioWidth}).Parse(data)
	if err != nil {
		return nil, err
	}
	if shared != nil {
		if err := shared.Walk(doc); err != nil {
			return nil, err
		}
	}
	if err := yamlread.Header(doc, yamlread.APIVersion, "Scenario"); err != nil {
		return nil, err
	}
	if err := yamlread.Numbers(reflect.TypeFor[Scenario](), doc, ""); err != nil {
		return nil, bad(err.Error())
	}
	if err := checksFit(doc); err != nil {
		return nil, err
	}
	var s Scenario
	if err := yamlread.DecodeText(data, &s); err != nil {
		return nil, err
	}
	nullBodies(doc, &s)
	if err := s.valid(); err != nil {
		return nil, err
	}
	return &s, nil
}

// nullBodies marks as written the body of each request of s that doc writes as null, which the decoder leaves as one not
// written.
func nullBodies(doc *yaml.Node, s *Scenario) {
	member := func(n *yaml.Node, name string) *yaml.Node {
		for i := 0; n != nil && n.Kind == yaml.MappingNode && i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == name {
				return n.Content[i+1]
			}
		}
		return nil
	}
	// The decoder drops a null item of a list, so the others move up.
	items := func(n *yaml.Node) []*yaml.Node {
		if n == nil {
			return nil
		}
		return slices.DeleteFunc(slices.Clone(n.Content), func(c *yaml.Node) bool { return c.ShortTag() == "!!null" })
	}
	mark := func(n *yaml.Node, r *Request) {
		if body := member(n, "body"); body != nil && body.ShortTag() == "!!null" {
			r.Body.Set = true
		}
	}
	for name, steps := range map[string][]Step{"require": s.Require, "steps": s.Steps} {
		for i, n := range items(member(doc.Content[0], name)) {
			st := &steps[i]
			if st.Request != nil {
				mark(member(n, "request"), &st.Request.Request)
			}
			if st.Session != nil {
				for j, r := range items(member(member(n, "session"), "requests")) {
					mark(r, &st.Session.Requests[j])
				}
			}
			if st.Wait != nil && st.Wait.Request != nil {
				mark(member(member(n, "wait"), "request"), st.Wait.Request)
			}
		}
	}
}

func bad(why string) error { return fmt.Errorf("%w: %s", ErrScenario, why) }

// EachScenario reads the roost's scenarios one at a time, in name order, giving each to f, which may keep it or let it
// go. Their files share the directory's limits, and their nodes the roost-wide budget. A roost with no scenarios
// directory has none; dotfiles are not read.
func (r *Roost) EachScenario(f func(name string, s *Scenario) error) error {
	return each(r, scenarios, maxScenarios, maxScenarioFile, maxScenarioTotal, maxRoostNodes, maxScenarioWidth,
		maxScenarioDep, readScenario, f)
}
