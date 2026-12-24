// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/clone"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/yamlread"
)

// machines is the layout's directory of machines.
const machines = "machines"

// The limits on a directory of machines: bytes per file, files, and bytes in all; and on one file, its nodes, the
// entries of one mapping or sequence, and its nesting. The machines of a roost share one budget of nodes, and its
// scenarios, and its tools, each another of maxRoostNodes. A machine holds at most so many switches, marks on a
// resource, and bytes in one of its short fields, which a header and an error object are made of, and in a body an
// answer repeats; its resources and failures are lists, which the width bounds.
//
// A machine that holds a whole service's resource tree is far larger than one written by hand: thousands of resources,
// megabytes of text, single bodies of hundreds of KiB. The file bound is sized so that such a tree fits several times
// over, and the roost's total so that several machines at the bound fit. The node bound allows a node for every 16
// bytes, so that the bytes bind first on a file of realistic bodies.
var (
	maxMachineFile, maxMachines, maxMachineTotal      = 32 << 20, 256, 256 << 20
	maxMachineNodes, maxMachineWidth, maxMachineDepth = 2 << 20, 16 << 10, 64
	maxMachineRoostNodes, maxRoostNodes               = 16 << 20, 1 << 20
	maxSwitches, maxShort, maxMarks, maxBody          = 16, 256, 8, 4 << 10
)

// MachineBytes is the most bytes a machine file may hold: the reader refuses a larger one.
func MachineBytes() int { return maxMachineFile }

// FitMachine holds data, a machine file to be written as machines/<name>.yaml, with the roost's machines to the limits
// they share, as a check reads them: their files, their bytes and their nodes. It reads every machine of the roost.
func (r *Roost) FitMachine(name string, data []byte) error {
	label := machines + "/" + name + ".yaml"
	nodes := nodeReader(maxMachineRoostNodes, maxMachineWidth, maxMachineDepth)
	if len(data) > maxMachineFile {
		return refused(label, yamlread.ErrBytes)
	}
	if _, err := readMachine(data, nodes); err != nil {
		return refused(label, err)
	}
	ok, err := kind(r.root, machines, machines)
	if err != nil || !ok {
		return err
	}
	d, err := r.root.OpenRoot(machines)
	if err != nil {
		return refused(machines, yamlread.ErrRead)
	}
	defer d.Close()
	names, err := yamlFiles(d.FS(), machines, maxMachines-1)
	if err != nil {
		return err
	}
	return eachFile(d, machines, names, maxMachines-1, maxMachineFile, maxMachineTotal-len(data), nodes, readMachine,
		func(string, *Oracle) error { return nil })
}

// The refusals of a machine, after the yamlread kinds, each naming the file and quoting nothing of it.
var (
	ErrMachine  = errors.New("is not a valid machine")
	ErrNoFamily = errors.New("names a family the roost and tyto do not have")
	ErrNoTree   = errors.New("names a platform tree the roost does not have")
)

// Divergences is the need of a platform tree whose register lists a divergence. roost derives it from the tree.
const Divergences = "divergences"

// FirmwareSteps is the need of a platform tree with a firmware step graph. roost derives it from the tree.
const FirmwareSteps = "firmware-steps"

// encodings are the answer encodings a controller may name; "" takes the first, compact.
var encodings = []string{"", "compact", "sorted", "indented"}

// NeedIPMI is the need of a platform tree that serves IPMI over LAN at a bundle. roost derives it from the tree.
const NeedIPMI = "ipmi"

// Features are what a machine's shape may give a case to need, beside the capabilities its platform tree names; Offers
// derives each of them.
var Features = []string{"relay", "relays", "ports", "sensors", "metric-report", "host-off", Divergences, FirmwareSteps,
	NeedIPMI}

// Oracle is one machine file: the oracle a case builds its fixture from, and the capture a platform tree's set names. It is
// data as written: a resource, failure or edit with a condition is there only in the variants that meet it.
type Oracle struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	// Family and Platform name the family and the platform tree a run of it uses; Platform is optional.
	Family   string `yaml:"family"`
	Platform string `yaml:"platform"`
	// PlatformID is the platform id a capture of it records.
	PlatformID string `yaml:"platformId"`
	// Switches name its variants: a condition holds a switch on, or with a ! before it, off.
	Switches []string `yaml:"switches"`
	// Identity are the identifying values its bodies hold, which a plant may replace.
	Identity   []Identity             `yaml:"identity"`
	Styles     map[string]AnswerStyle `yaml:"styles"`
	Errors     map[string]ErrorForm   `yaml:"errors"`
	ErrorCodes ErrorCodes             `yaml:"errorCodes"`
	Answers    Answers                `yaml:"answers"`
	HostOff    *HostOff               `yaml:"hostOff"`
	Resources  []Resource             `yaml:"resources"`
	Failures   []Failure              `yaml:"failures"`
}

// Identity is an identifying value of a class.
type Identity struct {
	Class identity.Class `yaml:"class"`
	Value string         `yaml:"value"`
}

// Skew is how far behind its true time a style's Date runs: Behind, and up to Spread more, each in whole seconds.
type Skew struct {
	Behind Duration `yaml:"behind"`
	Spread Duration `yaml:"spread"`
}

// AnswerStyle is how one style, a name the machine picks, writes its answers.
type AnswerStyle struct {
	// Encoding is compact (the default), sorted (every object by member name) or indented, by Indent spaces, 1 to 8
	// (two where not given).
	Encoding    string     `yaml:"encoding"`
	Indent      *int       `yaml:"indent"`
	ETag        *ETag      `yaml:"etag"`
	ContentType string     `yaml:"contentType"`
	Headers     [][]string `yaml:"headers"`
	Skew        *Skew      `yaml:"skew"`
}

// ETag is a controller's ETag: its hex digits from a hash of the body (of the path and the body when withPath), or
// drawn from the seed when seeded or the body is not JSON; quoted, and weak, as the controller writes it.
type ETag struct {
	Seeded   bool `yaml:"seeded"`
	WithPath bool `yaml:"withPath"`
	Digits   int  `yaml:"digits"`
	Upper    bool `yaml:"upper"`
	Quoted   bool `yaml:"quoted"`
	Weak     bool `yaml:"weak"`
	InBody   bool `yaml:"inBody"`
}

// ErrorForm is how an answer of one kind that is not a resource is written: its head and its body when none is given.
type ErrorForm struct {
	ContentType string     `yaml:"contentType"`
	Headers     [][]string `yaml:"headers"`
	Body        string     `yaml:"body"`
}

// ErrorCodes is the error object's codes: the prefixes of its code and of each message's id, and its message.
type ErrorCodes struct {
	Code      string `yaml:"code"`
	MessageID string `yaml:"messageId"`
	Message   string `yaml:"message"`
}

// ErrorObject is the error object an answer carries: the code and the Base registry message it names, and the
// message's arguments, in which ${path} is the path asked for.
type ErrorObject struct {
	Code      string   `yaml:"code"`
	MessageID string   `yaml:"messageId"`
	Args      []string `yaml:"args"`
}

// Answer is a status written in an error form, with a given body or an error object, and headers put first.
type Answer struct {
	Status int          `yaml:"status"`
	Form   string       `yaml:"form"`
	Body   string       `yaml:"body"`
	Error  *ErrorObject `yaml:"error"`
	First  [][]string   `yaml:"first"`
}

// Answers are the BMC's answers to what is not a resource as it stands.
type Answers struct {
	Unauthorized *Answer `yaml:"unauthorized"`
	// Missing is the answer to a path the BMC does not have, by the prefix it falls under, the first that does.
	Missing []struct {
		Under string `yaml:"under"`
		Form  string `yaml:"form"`
	} `yaml:"missing"`
	// Select names the members a $select answers with; Top answers a $top; Only and Expand say whether only and
	// $expand are answered; NotModified are the paths a matching If-None-Match answers 304, and its form.
	Select      []string `yaml:"select"`
	Top         *Answer  `yaml:"top"`
	Only        bool     `yaml:"only"`
	Expand      bool     `yaml:"expand"`
	NotModified *struct {
		Form  string   `yaml:"form"`
		Paths []string `yaml:"paths"`
	} `yaml:"notModified"`
}

// HostOff is the machine with its host off: the controllers that go dark, whose resources the others link answering
// in an error form, and the edits to what still answers.
type HostOff struct {
	Dark   []string `yaml:"dark"`
	Status int      `yaml:"status"`
	Form   string   `yaml:"form"`
	Edits  []struct {
		When    []string  `yaml:"when"`
		Path    string    `yaml:"path"`
		Pointer string    `yaml:"pointer"`
		Value   yaml.Node `yaml:"value"`
	} `yaml:"edits"`
}

// Resource is one resource: a body as given, one under the head its DMTF schema's builder writes, a collection, or
// a text.
type Resource struct {
	When        []string    `yaml:"when"`
	Path        string      `yaml:"path"`
	Style       string      `yaml:"style"`
	Allow       string      `yaml:"allow"`
	HeaderTags  []string    `yaml:"marks"`
	Build       string      `yaml:"build"`
	Version     string      `yaml:"version"`
	Body        yaml.Node   `yaml:"body"`
	Text        string      `yaml:"text"`
	ContentType string      `yaml:"contentType"`
	Collection  *Collection `yaml:"collection"`
}

// Collection is a resource collection, its members listed in order.
type Collection struct {
	Type        string   `yaml:"type"`
	Name        string   `yaml:"name"`
	Members     []string `yaml:"members"`
	Undescribed bool     `yaml:"undescribed"`
}

// Failure is a path the BMC answers with an error, in an error form.
type Failure struct {
	When   []string     `yaml:"when"`
	Path   string       `yaml:"path"`
	Status int          `yaml:"status"`
	Form   string       `yaml:"form"`
	Body   string       `yaml:"body"`
	Error  *ErrorObject `yaml:"error"`
}

// fileName is the name of a machine's or a scenario's file: an id and .yaml.
var fileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}\.yaml$`)

// word is a switch name.
var word = regexp.MustCompile(`^[a-z][a-zA-Z0-9-]{0,31}$`)

const badPath = "a path outside /redfish, or with an empty segment, a dot segment, a space, a backslash, " +
	"a non-ASCII byte, an escaped separator or dot, a query or a fragment"

// pathForm is a resource path: under /redfish, no empty segments, no query or fragment.
var pathForm = regexp.MustCompile(`^/redfish(/[^/?#]+)*$`)

// ReadMachine reads one machine file within its limits, refusing one that is not a valid machine.
func ReadMachine(data []byte) (*Oracle, error) {
	return readMachine(data, nil)
}

// readMachine is ReadMachine charging the file's nodes to shared, when given. Readings of one file at once share one
// parse, each given its own copy; one that charges a budget parses for itself, as it needs the tree.
func readMachine(data []byte, shared *yamlread.Reader) (*Oracle, error) {
	key := machineKey(data)
	if k, ok := machinesRead.Get(key); ok {
		if shared != nil {
			if err := k.Shape.charge(shared); err != nil {
				return nil, err
			}
		}
		return k.M, nil
	}
	if shared != nil {
		m, kept, err := parseMachine(key, data, shared)
		if err != nil || !kept {
			return m, err
		}
		return m.Clone(), nil
	}
	flights.Lock()
	if f, ok := flights.at[key]; ok {
		f.waiting++
		flights.Unlock()
		<-f.done
		if f.err != nil {
			return nil, f.err
		}
		return f.m.Clone(), nil
	}
	f := &flight{done: make(chan struct{}), err: errNotRead}
	flights.at[key] = f
	flights.Unlock()
	m, kept, waiting, err := f.fly(key, data)
	if err != nil || !kept && waiting == 0 {
		return m, err
	}
	return m.Clone(), nil
}

// Clone is a copy of o with every map, slice and pointer of its exported fields copied, so that an edit of either
// is not seen in the other.
func (o *Oracle) Clone() *Oracle { return clone.Of(o) }

// machineKey is what a reading of data is known by: its bytes and the bounds it is read within.
func machineKey(data []byte) string {
	return fmt.Sprint(maxMachineFile, maxMachineNodes, maxMachineWidth, maxMachineDepth, maxSwitches, maxShort, maxMarks,
		maxBody, sha256.Sum256(data))
}

// flights are the readings of machines under way, by key: a reading of a file another is parsing waits for that parse.
var flights = struct {
	sync.Mutex
	at map[string]*flight
}{at: map[string]*flight{}}

// flight is one parse of a machine, its readers waiting on done for the machine, which none of them changes, or the
// refusal. A parse that ends in a panic leaves errNotRead.
type flight struct {
	done    chan struct{}
	waiting int
	m       *Oracle
	err     error
}

var errNotRead = errors.New("is not read: its parse failed")

// fly parses the file of key for the readings waiting on f, and says how many there were once none can join.
func (f *flight) fly(key string, data []byte) (m *Oracle, kept bool, waiting int, err error) {
	defer func() {
		flights.Lock()
		delete(flights.at, key)
		waiting = f.waiting
		flights.Unlock()
		close(f.done)
	}()
	m, kept, err = parse(key, data, nil)
	f.m, f.err = m, err
	return m, kept, 0, err
}

// parseMachine reads data, the file of key, charging its nodes to shared when given, and keeps the machine in the memo
// when it fits there, saying whether it did: a machine kept is the memo's, and its caller copies it.
func parseMachine(key string, data []byte, shared *yamlread.Reader) (*Oracle, bool, error) {
	limits := yamlread.Limits{Bytes: maxMachineFile, Nodes: maxMachineNodes, Width: maxMachineWidth, Depth: maxMachineDepth,
		KeyWork: 2 * maxMachineWidth * maxMachineWidth}
	doc, err := yamlread.New(limits).Parse(data)
	if err != nil {
		return nil, false, err
	}
	if shared != nil {
		if err := shared.Walk(doc); err != nil {
			return nil, false, err
		}
	}
	if err := yamlread.Header(doc, yamlread.APIVersion, "Machine"); err != nil {
		return nil, false, err
	}
	if err := yamlread.Numbers(reflect.TypeFor[Oracle](), doc, ""); err != nil {
		return nil, false, invalid(err.Error())
	}
	// What is wanted of the tree is taken before the decode, so that the tree is let go while the decoder builds its own.
	empty, nodes := emptyContentType(doc), nodesIn(doc)
	var m Oracle
	if err := yamlread.DecodeText(data, &m); err != nil {
		return nil, false, err
	}
	if empty {
		return nil, false, invalid("a resource whose content type is written empty")
	}
	if err := m.valid(); err != nil {
		return nil, false, err
	}
	// The memo keeps a machine with the shape of its tree, which only a machine it keeps needs: the tree is parsed again
	// for it then, as it was let go, and never for one too large to keep.
	if nodes*clone.Size(shaped{}) > machinesRead.Bytes || clone.Size(&m) > machinesRead.Bytes {
		return &m, false, nil
	}
	again, err := yamlread.New(limits).Parse(data)
	if err != nil {
		return nil, false, err
	}
	return &m, machinesRead.Put(key, keptMachine{M: &m, Shape: shapeOf(again)}), nil
}

// machinesRead holds the machines read so far by the bytes they were read of and the bounds they were read within: a
// roost opened again, or a machine read again, parses none of them.
var machinesRead = &clone.Memo[keptMachine]{Most: 32, Bytes: 32 << 20}

// keptMachine is a machine as read, and the shape of its document, which a shared budget is charged as its reading was.
type keptMachine struct {
	M     *Oracle
	Shape shape
}

// shape is a document's nodes, each its kind and how many nodes it holds, each before those it holds, in the order written.
type shape []shaped

type shaped struct {
	Kind yaml.Kind
	N    int
}

// nodesIn is the nodes of a tree, as its shape holds them.
func nodesIn(n *yaml.Node) int {
	c := 1
	for _, k := range n.Content {
		c += nodesIn(k)
	}
	return c
}

func shapeOf(doc *yaml.Node) shape {
	var s shape
	var add func(n *yaml.Node)
	add = func(n *yaml.Node) {
		s = append(s, shaped{n.Kind, len(n.Content)})
		for _, c := range n.Content {
			add(c)
		}
	}
	add(doc)
	return s
}

// charge counts the shape against r as r.Walk counted the document it was taken of, node by node in the same order, so
// that the same limit is the first passed. No tree is built for it, which would take many times the shape.
func (s shape) charge(r *yamlread.Reader) error {
	size := make([]int, len(s)) // the nodes of each node's tree
	for i := len(s) - 1; i >= 0; i-- {
		size[i] = 1
		for range s[i].N {
			size[i] += size[i+size[i]]
		}
	}
	type at struct{ i, depth int }
	for stack := []at{{0, 0}}; len(stack) > 0; {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if err := r.Count(s[n.i].Kind, s[n.i].N, n.depth); err != nil {
			return err
		}
		for c, k := n.i+1, 0; k < s[n.i].N; c, k = c+size[c], k+1 {
			stack = append(stack, at{c, n.depth + 1})
		}
	}
	return nil
}

// emptyContentType says whether a resource writes contentType as an empty string, which reads as leaving it out:
// the style's content type. The decoder cannot tell the two apart.
func emptyContentType(doc *yaml.Node) bool {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "resources" {
			continue
		}
		for _, r := range root.Content[i+1].Content {
			for j := 0; j+1 < len(r.Content); j += 2 {
				v := r.Content[j+1]
				if r.Content[j].Value == "contentType" && v.Kind == yaml.ScalarNode && v.Tag == "!!str" && v.Value == "" {
					return true
				}
			}
		}
	}
	return false
}

func invalid(why string) error { return fmt.Errorf("%w: %s", ErrMachine, why) }

// valid checks what decoding cannot: the names it uses are declared, its paths are resource paths and no two hold
// in one variant, its short fields are short, and its bodies are JSON.
func (m *Oracle) valid() error {
	switch {
	case !ValidID(m.Family):
		return invalid("no family named")
	case m.Platform != "" && !ValidID(m.Platform):
		return invalid("a platform tree that is no id")
	case len(m.Switches) > maxSwitches || slices.ContainsFunc(m.Switches, func(s string) bool { return !word.MatchString(s) }):
		return invalid("more switches than allowed, or one that is not a word")
	case len(slices.Compact(slices.Sorted(slices.Values(m.Switches)))) != len(m.Switches):
		return invalid("a switch named twice")
	case slices.ContainsFunc(m.Identity, unidentified):
		return invalid("an identity value that is not of its class")
	}
	if err := m.forms(); err != nil {
		return err
	}
	if err := m.items(); err != nil {
		return err
	}
	return m.placed()
}

func unidentified(i Identity) bool {
	_, err := identity.Notations(i.Class, i.Value)
	return err != nil
}

// short reports whether every text is at most maxShort bytes.
func short(texts ...string) bool {
	return !slices.ContainsFunc(texts, func(s string) bool { return len(s) > maxShort })
}

// The values a header is filled in with as an answer is written, by the place that writes it. A header value holding
// "${" that is not exactly one of its place's is refused, so that a fill added later, or one written in the wrong
// place, never changes what a header written now means.
var (
	errorFills = []string{"${type}", "${length}", "${date}"}
	styleFills = []string{"${type}", "${length}", "${etag}", "${allow}", "${link}", "${date}", "${skewed}"}
)

var fillIn = regexp.MustCompile(`\$\{[^{}]*\}`)

// fillsOf are the fills a style's headers take: the etag's only where the style has one.
func fillsOf(c AnswerStyle) []string {
	if c.ETag != nil {
		return styleFills
	}
	return slices.DeleteFunc(slices.Clone(styleFills), func(f string) bool { return f == "${etag}" })
}

// filled says whether every header holding "${" is exactly one of the fills, and so is a fill.
func filled(h [][]string, fills []string) bool {
	return !slices.ContainsFunc(h, func(f []string) bool { return strings.Contains(f[1], "${") && !slices.Contains(fills, f[1]) })
}

const unknownFill = "a header value or an error argument written as a fill that tyto does not know"

// forms checks the answer forms: each style, error kind and mark a resource names exists, and each header holds a
// name, a value and at most a mark.
func (m *Oracle) forms() error {
	type place struct {
		heads [][]string
		fills []string
	}
	heads := []place{}
	for _, c := range m.Styles {
		if !slices.Contains(encodings, c.Encoding) || c.Indent != nil && (*c.Indent < 1 || *c.Indent > 8) ||
			!short(c.ContentType) {
			return invalid("an encoding tyto does not know, an indent outside one to eight, or a long content type")
		}
		if sk := c.Skew; sk != nil && (sk.Behind < 0 || sk.Spread < 0 ||
			time.Duration(sk.Behind)%time.Second != 0 || time.Duration(sk.Spread)%time.Second != 0) {
			return invalid("a skew that is negative or not in whole seconds")
		}
		if e := c.ETag; e != nil && (e.Digits < 1 || e.Digits > 64 || e.Weak && !e.Quoted) {
			return invalid("an ETag of no digits or more than a hash has, or weak and not quoted")
		}
		heads = append(heads, place{c.Headers, fillsOf(c)})
	}
	for _, e := range m.Errors {
		heads = append(heads, place{e.Headers, errorFills})
	}
	for _, p := range heads {
		h := p.heads
		if slices.ContainsFunc(h, func(f []string) bool { return len(f) < 2 || len(f) > 3 || f[0] == "" || !short(f...) }) {
			return invalid("a header that is not a name, a value and at most a mark, each short")
		}
	}
	for _, p := range heads {
		if !filled(p.heads, p.fills) {
			return invalid(unknownFill)
		}
	}
	bodies := []string{}
	for _, e := range m.Errors {
		bodies = append(bodies, e.Body)
	}
	for _, f := range m.Failures {
		bodies = append(bodies, f.Body)
	}
	env := m.ErrorCodes
	long := func(b string) bool { return len(b) > maxBody }
	if slices.ContainsFunc(bodies, long) || !short(env.Code, env.MessageID, env.Message) {
		return invalid("an answer's body or error object longer than allowed")
	}
	if !m.statuses() {
		return invalid("an answer of no status, or a failure or host off of one that is no error")
	}
	kinds := []string{}
	for _, a := range []*Answer{m.Answers.Unauthorized, m.Answers.Top} {
		if a == nil {
			continue
		}
		if slices.ContainsFunc(a.First, func(f []string) bool { return len(f) != 2 || f[0] == "" || !short(f...) }) ||
			len(a.Body) > maxBody || !shortError(a.Error) {
			return invalid("a header put first that is not a name and a value, or an answer longer than allowed")
		}
		if !filled(a.First, nil) {
			return invalid(unknownFill)
		}
		if err := message(a.Error); err != nil {
			return err
		}
		kinds = append(kinds, a.Form)
	}
	if a := m.Answers.NotModified; a != nil {
		kinds = append(kinds, a.Form)
	}
	for _, x := range m.Answers.Missing {
		kinds = append(kinds, x.Form)
	}
	for _, f := range m.Failures {
		kinds = append(kinds, f.Form)
	}
	if h := m.HostOff; h != nil {
		kinds = append(kinds, h.Form)
		if slices.ContainsFunc(h.Dark, func(c string) bool { _, ok := m.Styles[c]; return !ok }) {
			return invalid("host off darkens a controller the machine does not have")
		}
	}
	if slices.ContainsFunc(kinds, func(k string) bool { _, ok := m.Errors[k]; return !ok }) {
		return invalid("an answer in an error form the machine does not have")
	}
	return nil
}

// statuses says whether each answer is of a status HTTP has, and each failure and host off of an error's, since a node
// answers with whatever is written, and a status left out reads as none, which no client takes for an answer.
func (m *Oracle) statuses() bool {
	answer := func(s int) bool { return s >= 100 && s <= 599 }
	failed := func(s int) bool { return s >= 400 && s <= 599 }
	for _, a := range []*Answer{m.Answers.Unauthorized, m.Answers.Top} {
		if a != nil && !answer(a.Status) {
			return false
		}
	}
	if h := m.HostOff; h != nil && !failed(h.Status) {
		return false
	}
	return !slices.ContainsFunc(m.Failures, func(f Failure) bool { return !failed(f.Status) })
}

// items checks each resource, failure and edit: its conditions, its paths, its short fields, and its body.
func (m *Oracle) items() error {
	for i := range m.Resources {
		r := &m.Resources[i]
		if err := m.when(r.When); err != nil {
			return err
		}
		if _, ok := m.Styles[r.Style]; !ok {
			return invalid("a resource of a style the machine does not have")
		}
		bodies := 0
		for _, given := range []bool{r.Body.Kind != 0, r.Text != "", r.Collection != nil} {
			if given {
				bodies++
			}
		}
		switch {
		case bodies != 1 || r.Build != "" && r.Body.Kind == 0:
			return invalid("a resource with no body, or more than one")
		case !resourcePathOK(r.Path) || r.Collection != nil && slices.ContainsFunc(r.Collection.Members, outside):
			return invalid(badPath)
		case len(r.HeaderTags) > maxMarks || !short(append([]string{r.Allow, r.ContentType}, r.HeaderTags...)...):
			return invalid("more marks than allowed, or a short field that is long")
		case r.Build != "" && (!schema.MatchString(r.Build) || !version.MatchString(r.Version)) ||
			r.Collection != nil && !schema.MatchString(r.Collection.Type):
			return invalid("a resource of no DMTF schema name or version")
		}
		if r.Body.Kind != 0 {
			body, err := value(&r.Body)
			if err != nil {
				return err
			}
			if _, ok := body.(Object); !ok {
				return invalid("a body that is not an object")
			}
		}
	}
	for _, f := range m.Failures {
		if err := m.when(f.When); err != nil {
			return err
		}
		if err := message(f.Error); err != nil {
			return err
		}
		if !shortError(f.Error) {
			return invalid("an answer's body or error object longer than allowed")
		}
		if outside(f.Path) {
			return invalid(badPath)
		}
	}
	if h := m.HostOff; h != nil {
		for i := range h.Edits {
			e := &h.Edits[i]
			if err := m.when(e.When); err != nil {
				return err
			}
			if outside(e.Path) {
				return invalid(badPath)
			}
			if _, err := value(&e.Value); err != nil {
				return err
			}
		}
	}
	return nil
}

// message checks an error object, if one is given: it names a code, and a message, which the builder finds in the Base
// registry.
func message(e *ErrorObject) error {
	if e == nil {
		return nil
	}
	if e.Code == "" || e.MessageID == "" {
		return invalid("an error of no code or message")
	}
	for _, a := range e.Args {
		if slices.ContainsFunc(fillIn.FindAllString(a, -1), func(f string) bool { return f != "${path}" }) {
			return invalid(unknownFill)
		}
	}
	return nil
}

// shortError reports whether every text of e, if it is given, is at most maxShort bytes.
func shortError(e *ErrorObject) bool {
	return e == nil || short(append([]string{e.Code, e.MessageID}, e.Args...)...)
}

// schema and version are a DMTF schema's name and a version of it, as a type names them.
var (
	schema  = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,63}$`)
	version = regexp.MustCompile(`^v[0-9]{1,3}_[0-9]{1,3}_[0-9]{1,3}$`)
)

func outside(p string) bool { return !resourcePathOK(p) }

// when checks a condition: switches the machine has, each turned on or, after a !, off.
func (m *Oracle) when(conds []string) error {
	for _, c := range conds {
		if !slices.Contains(m.Switches, strings.TrimPrefix(c, "!")) {
			return invalid("a condition on a switch the machine does not have")
		}
	}
	return nil
}

// placed refuses a path that two resources or failures take in a variant both are in.
func (m *Oracle) placed() error {
	at := map[string][][]string{}
	add := func(p string, conds []string) error {
		for _, other := range at[p] {
			if together(conds, other) {
				return invalid("a path written twice")
			}
		}
		at[p] = append(at[p], conds)
		return nil
	}
	for _, r := range m.Resources {
		if err := add(r.Path, r.When); err != nil {
			return err
		}
	}
	for _, f := range m.Failures {
		if err := add(f.Path, f.When); err != nil {
			return err
		}
	}
	return nil
}

// together reports whether some variant meets both conditions: neither turns on a switch the other turns off.
func together(a, b []string) bool {
	for _, c := range a {
		if name, off := strings.CutPrefix(c, "!"); slices.Contains(b, name) && off || !off && slices.Contains(b, "!"+name) {
			return false
		}
	}
	return true
}

// Machine is the machine named name, read from its file.
func (r *Roost) Machine(name string) (*Oracle, error) {
	label := machines + "/" + name + ".yaml"
	if !ValidID(name) {
		return nil, refused(machines, yamlread.ErrMissing)
	}
	d, err := r.root.OpenRoot(machines)
	if err != nil {
		return nil, refused(label, yamlread.ErrMissing)
	}
	defer d.Close()
	data, err := yamlread.New(yamlread.Limits{Bytes: maxMachineFile, Files: 1, Total: maxMachineFile}).File(d.FS(), name+".yaml")
	if err != nil {
		return nil, refused(label, err)
	}
	m, err := ReadMachine(data)
	if err != nil {
		return nil, refused(label, err)
	}
	return m, nil
}

// EachMachine reads the roost's machines one at a time, in name order, giving each to f, which may keep it or let it
// go. Their files share the directory's limits, and their nodes one budget. A roost with no machines directory has
// none; dotfiles are not read.
func (r *Roost) EachMachine(f func(name string, m *Oracle) error) error {
	return each(r, machines, maxMachines, maxMachineFile, maxMachineTotal, maxMachineRoostNodes, maxMachineWidth,
		maxMachineDepth, readMachine, f)
}

// each reads the files of the roost's directory dir, at most most of them, one at a time in name order, with read, and
// gives each to f. Their bytes share the limits, their nodes a budget of nodes, and each is read within width and depth.
func each[T any](r *Roost, dir string, most, file, total, nodes, width, depth int,
	read func([]byte, *yamlread.Reader) (*T, error), f func(name string, v *T) error) error {
	ok, err := kind(r.root, dir, dir)
	if err != nil || !ok {
		return err
	}
	d, err := r.root.OpenRoot(dir)
	if err != nil {
		return refused(dir, yamlread.ErrRead)
	}
	defer d.Close()
	names, err := yamlFiles(d.FS(), dir, most)
	if err != nil {
		return err
	}
	return eachFile(d, dir, names, most, file, total, nodeReader(nodes, width, depth), read, f)
}

// nodeReader is a reader that charges what it parses to a budget of nodes, each file read within width and depth.
func nodeReader(budget, width, depth int) *yamlread.Reader {
	return yamlread.New(yamlread.Limits{Nodes: budget, Width: width, Depth: depth, KeyWork: budget * width})
}

// eachFile reads the files names of the directory d, called label in errors, one at a time, with read, and gives each to f.
func eachFile[T any](d *os.Root, label string, names []string, most, file, total int, nodes *yamlread.Reader,
	read func([]byte, *yamlread.Reader) (*T, error), f func(name string, v *T) error) error {
	files := yamlread.New(yamlread.Limits{Bytes: file, Files: most, Total: total})
	for _, name := range names {
		data, err := files.File(d.FS(), name)
		var v *T
		if err == nil {
			v, err = read(data, nodes)
		}
		if err != nil {
			return refused(label+"/"+name, err)
		}
		if err := f(strings.TrimSuffix(name, ".yaml"), v); err != nil {
			return err
		}
	}
	return nil
}

// yamlFiles is dir's .yaml files by name, called label in errors, refused if another file is there, or more than most.
func yamlFiles(dir fs.FS, label string, most int) ([]string, error) {
	d, err := dir.Open(".")
	if err != nil {
		return nil, refused(label, yamlread.ErrRead)
	}
	defer d.Close()
	rd, ok := d.(fs.ReadDirFile)
	if !ok {
		return nil, refused(label, yamlread.ErrRead)
	}
	es, err := rd.ReadDir(most + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, refused(label, yamlread.ErrRead)
	}
	if len(es) > most {
		return nil, refused(label, ErrTooMany)
	}
	var names []string
	for _, e := range es {
		switch {
		case strings.HasPrefix(e.Name(), "."):
		case !fileName.MatchString(e.Name()):
			return nil, refused(label, fmt.Errorf("%w: an entry outside the layout", ErrLayout))
		default:
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}
