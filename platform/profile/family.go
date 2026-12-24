// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/clone"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/yamlread"
)

// Where a family came from: tyto's own, or a roost's.
const (
	Embedded = "embedded"
	Roost    = "roost"
)

// DMTF is the baseline of a plain Redfish service.
const DMTF = "dmtf"

//go:embed baselines/*.yaml
var baselines embed.FS

// The limits on a directory of families: bytes per file, files, and bytes in all; and on one file, its nodes, the
// entries of one mapping or sequence, and its nesting. A hand-written file is decoded at several hundred times its
// size, so one is at most 384 KiB.
var maxFile, maxFiles, maxTotal, maxNodes, maxWidth, maxDepth = 384 << 10, 256, 16 << 20, 64 << 10, 4 << 10, 64

// maxDecoded bounds the nodes one load decodes from the directories it is given: each family's defaults and each of
// its images are decoded merged over what they overlay, so every image decodes the defaults again.
var maxDecoded = 1 << 20

// The refusals of a family file, after the yamlread kinds, which name the file and quote nothing of it.
var (
	ErrClash    = errors.New("has the name of another family")
	ErrBaseline = errors.New("names no baseline tyto has")
	ErrDecoded  = errors.New("takes the families over the nodes they may decode")
	ErrInvalid  = errors.New("is not a valid family")
)

// The refusals of a directory of families.
var (
	ErrTooMany = errors.New("holds more files than allowed")
	ErrStray   = errors.New("holds a file that is not a family's")
)

// familyName is a family file's name: a platform id and .yaml.
var familyName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}\.yaml$`)

// family is one family file: the baseline it overlays, its defaults over that, the profile of each of its BMC images over
// the defaults, and its rules. A baseline's own file names none, and a family names only a baseline, so overlays never
// chain. An image gives the parts of the key its family's image pattern names, and no others.
type family struct {
	APIVersion string    `yaml:"apiVersion"`
	Kind       string    `yaml:"kind"`
	Baseline   string    `yaml:"baseline"`
	Defaults   yaml.Node `yaml:"defaults"`
	Images     []struct {
		Line    string    `yaml:"line"`
		Channel string    `yaml:"channel"`
		Version string    `yaml:"version"`
		Profile yaml.Node `yaml:"profile"`
	} `yaml:"images"`
	CaptureRules `yaml:",inline"`
}

// loading is one load of families into t. base holds each baseline's defaults by name once the baselines are in.
type loading struct {
	t    Table
	base map[string]*yaml.Node
}

// Families is the table of tyto's baselines and the families in each of fsys, a directory of <name>.yaml files,
// whose dotfiles are not read. A family is named by its file and overlays a baseline; one whose name a baseline or
// another family has is refused. A family from fsys gives each of its values a source, which may be a capture. One
// budget bounds what the families of fsys decode. No error quotes what was read.
func Families(fsys ...fs.FS) (Table, error) {
	given := make([]familyDir, 0, len(fsys))
	for _, dir := range fsys {
		if given = append(given, readDir(dir)); given[len(given)-1].err != nil {
			break
		}
	}
	key, whole := keyOf(given)
	if t, ok := families.Get(key); whole && ok {
		return t, nil
	}
	l, err := baselined()
	if err != nil {
		return Table{}, err
	}
	budget := decoder(maxDecoded)
	for _, d := range given {
		if err := l.decode(d, true, budget); err != nil {
			return Table{}, err
		}
		if d.err != nil {
			return Table{}, d.err
		}
	}
	families.Put(key, l.t)
	return clone.Of(l.t), nil
}

// families holds the tables decoded so far by what they were decoded of: a roost opened again, or another with the same
// families, decodes none of them.
var families = &clone.Memo[Table]{Most: 32, Bytes: 32 << 20}

// familyDir is the family files of a directory as read, in name order, and the refusal that stopped the reading.
type familyDir struct {
	files []familyFile
	err   error
}

type familyFile struct {
	name string
	data []byte
}

// keyOf names the files read and the bounds they are read and decoded within, with the bytes they hold; whole says
// that every directory was read to its end.
func keyOf(given []familyDir) (key string, whole bool) {
	h := sha256.New()
	fmt.Fprintln(h, maxFile, maxFiles, maxTotal, maxNodes, maxWidth, maxDepth, maxDecoded)
	for _, d := range given {
		if d.err != nil {
			return "", false
		}
		fmt.Fprintln(h, "dir", len(d.files))
		for _, f := range d.files {
			fmt.Fprintln(h, f.name, len(f.data))
			h.Write(f.data)
		}
	}
	return string(h.Sum(nil)), true
}

// baselined is a load holding tyto's baselines alone.
func baselined() (*loading, error) {
	sub, err := fs.Sub(baselines, "baselines")
	if err != nil {
		return nil, err
	}
	l := &loading{t: Table{Defaults: map[string]Profile{}, Images: map[Key]Profile{}, Rules: map[string]CaptureRules{},
		Origins: map[string]string{}}}
	if err := l.dir(embedded{sub}, false, decoder(builtInDecoded)); err != nil {
		return nil, err
	}
	return l, nil
}

// builtInDecoded bounds the baselines' directory, though it is fixed.
const builtInDecoded = 1 << 20

func decoder(nodes int) *yamlread.Reader {
	return yamlread.New(yamlread.Limits{Nodes: nodes, Width: maxWidth, Depth: maxDepth,
		KeyWork: 2 * maxWidth * maxWidth})
}

// embedded is a directory compiled into tyto, whose files cannot block an open, so its stat may open them.
type embedded struct{ fs.FS }

func (e embedded) Stat(name string) (fs.FileInfo, error) { return fs.Stat(e.FS, name) }

// dir adds the families of dir to l, each decoded within budget; given, they are held to a source on every value.
// While l holds no baselines, dir's files are the baselines.
func (l *loading) dir(dir fs.FS, given bool, budget *yamlread.Reader) error {
	d := readDir(dir)
	if err := l.decode(d, given, budget); err != nil {
		return err
	}
	return d.err
}

// readDir reads dir's family files, within the bounds, up to the first it is refused.
func readDir(dir fs.FS) familyDir {
	names, err := listed(dir)
	if err != nil {
		return familyDir{err: err}
	}
	files := yamlread.New(yamlread.Limits{Bytes: maxFile, Files: maxFiles, Total: maxTotal})
	var d familyDir
	for _, file := range names {
		data, err := files.File(dir, file)
		if err != nil {
			d.err = refused(file, err)
			break
		}
		d.files = append(d.files, familyFile{file, data})
	}
	return d
}

// decode adds the families of the files read in d to l, as dir does.
func (l *loading) decode(d familyDir, given bool, budget *yamlread.Reader) error {
	baselines := l.base == nil
	defaults := map[string]*yaml.Node{}
	for _, ff := range d.files {
		file, data := ff.name, ff.data
		name := strings.TrimSuffix(file, ".yaml")
		if _, ok := l.t.Defaults[name]; ok {
			return refused(file, ErrClash)
		}
		f, err := read(data)
		if err != nil {
			return refused(file, err)
		}
		over := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if !baselines {
			if over = l.base[f.Baseline]; over == nil {
				return refused(file, ErrBaseline)
			}
		}
		if given {
			if err := f.sourced(); err != nil {
				return refused(file, err)
			}
		}
		l.t.Origins[name] = Embedded
		if given {
			l.t.Origins[name] = Roost
		}
		if defaults[name], err = f.into(l.t, name, over, budget); err != nil {
			return refused(file, err)
		}
	}
	if baselines {
		l.base = defaults
	}
	return nil
}

func refused(file string, err error) error { return fmt.Errorf("profile: family %s %w", file, err) }

// listed is dir's family files by name, refused if another file is there, or more than the files allowed.
func listed(dir fs.FS) ([]string, error) {
	d, err := dir.Open(".")
	if err != nil {
		return nil, fmt.Errorf("profile: the families directory %w", yamlread.ErrRead)
	}
	defer d.Close()
	rd, ok := d.(fs.ReadDirFile)
	if !ok {
		return nil, fmt.Errorf("profile: the families directory %w", yamlread.ErrRead)
	}
	entries, err := rd.ReadDir(maxFiles + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("profile: the families directory %w", yamlread.ErrRead)
	}
	if len(entries) > maxFiles {
		return nil, fmt.Errorf("profile: the families directory %w", ErrTooMany)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		switch {
		case strings.HasPrefix(e.Name(), "."):
		case !familyName.MatchString(e.Name()):
			return nil, fmt.Errorf("profile: the families directory %w", ErrStray)
		default:
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

// FileBytes is the most bytes a family file may hold.
func FileBytes() int { return maxFile }

// ImageBytes is the longest name of an image Cut reads.
func ImageBytes() int { return maxName }

// FileNodes is the most YAML nodes a family file may hold, counted before it is parsed.
func FileNodes() int { return maxNodes }

// read parses one family file within its limits.
func read(data []byte) (*family, error) {
	doc, err := yamlread.New(yamlread.Limits{Bytes: maxFile, Nodes: maxNodes, Width: maxWidth, Depth: maxDepth,
		KeyWork: 2 * maxWidth * maxWidth}).Parse(data)
	if err != nil {
		return nil, err
	}
	if err := yamlread.Header(doc, yamlread.APIVersion, "Family"); err != nil {
		return nil, err
	}
	if err := yamlread.Numbers(reflect.TypeFor[family](), doc, ""); err != nil {
		return nil, invalid(err.Error())
	}
	var f family
	if err := yamlread.DecodeText(data, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// sourced refuses a value f gives that lacks its source or its value. A null is no value: it removes the one under it.
func (f *family) sourced() error {
	var values []*yaml.Node
	mark := func(_ string, n *yaml.Node) { values = append(values, n) }
	valuesOf(profileType, &f.Defaults, "", mark)
	if err := numbered(&f.Defaults, atDefaults); err != nil {
		return err
	}
	for i := range f.Images {
		valuesOf(profileType, &f.Images[i].Profile, "", mark)
		if err := numbered(&f.Images[i].Profile, atImage(i)); err != nil {
			return err
		}
	}
	for _, n := range values {
		keys := keysOf(n)
		switch {
		case n.Kind != yaml.MappingNode:
		case !slices.Contains(keys, "from"):
			return invalid("a value without its source")
		case !slices.Contains(keys, "value"):
			return invalid("a value without its value key")
		}
	}
	return nil
}

// numbered refuses a null in the IPMI of the profile p at at, and a number of p not written as every number of a roost is.
func numbered(p *yaml.Node, at string) error {
	if err := nulledIPMI(p, at); err != nil {
		return err
	}
	if err := yamlread.Numbers(profileType, p, at); err != nil {
		return invalid(err.Error())
	}
	return nil
}

var profileType = reflect.TypeFor[Profile]()

// valuesOf marks each node of n that stands where t holds a Value, by its place in t and never by its keys, so a
// relayed controller may be named value or from. Each is marked with its place under at, of t's keys alone: a key of a map
// is the file's own, and is left out.
func valuesOf(t reflect.Type, n *yaml.Node, at string, mark func(at string, n *yaml.Node)) {
	if t.Implements(valueType) {
		mark(at, n)
		return
	}
	if n.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		switch t.Kind() {
		case reflect.Map:
			valuesOf(t.Elem(), n.Content[i+1], at, mark)
		case reflect.Struct:
			for j := range t.NumField() {
				if name, _, _ := strings.Cut(t.Field(j).Tag.Get("yaml"), ","); name == n.Content[i].Value {
					valuesOf(t.Field(j).Type, n.Content[i+1], at+"/"+name, mark)
				}
			}
		}
	}
}

// keysOf is a mapping's keys as written; none for any other node.
func keysOf(n *yaml.Node) []string {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	keys := make([]string, 0, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		keys = append(keys, n.Content[i].Value)
	}
	return keys
}

// into decodes f's defaults over base, and each image over them, into t, every merged tree counted against budget
// before it is decoded. It returns the defaults as merged.
func (f *family) into(t Table, name string, base *yaml.Node, budget *yamlread.Reader) (*yaml.Node, error) {
	defaults, err := overlaid(budget, base, &f.Defaults)
	if err != nil {
		return nil, err
	}
	if t.Defaults[name], err = decoded(defaults, atDefaults); err != nil {
		return nil, err
	}
	if err := f.check(); err != nil {
		return nil, err
	}
	t.Rules[name] = f.CaptureRules
	parts := f.Key.Parts()
	for i, l := range f.Images {
		k := Key{Family: name, Line: l.Line, Channel: l.Channel, Version: l.Version}
		_, twice := t.Images[k]
		if twice || !k.has(parts) {
			return nil, invalid("an image not named by the parts its family's key names, or named twice")
		}
		n, err := overlaid(budget, defaults, &l.Profile)
		if err != nil {
			return nil, err
		}
		if t.Images[k], err = decoded(n, atImage(i)); err != nil {
			return nil, err
		}
	}
	return defaults, nil
}

// overlaid is patch merged over target, counted against budget; an absent patch leaves target as it is.
func overlaid(budget *yamlread.Reader, target, patch *yaml.Node) (*yaml.Node, error) {
	merged := target
	switch patch.Kind {
	case 0:
	case yaml.MappingNode:
		values := map[*yaml.Node]bool{}
		valuesOf(profileType, patch, "", func(_ string, n *yaml.Node) { values[n] = true })
		var err error
		// A value given over another replaces it whole: a part kept would carry the source of what it does not restate.
		if merged, err = yamlread.Merge(target, patch, maxWidth, func(n *yaml.Node) bool { return values[n] }); err != nil {
			return nil, err
		}
	default:
		return nil, invalid("a profile that is not a mapping")
	}
	if err := budget.Walk(merged); errors.Is(err, yamlread.ErrNodes) {
		return nil, ErrDecoded
	} else if err != nil {
		return nil, err
	}
	return merged, nil
}

// The places of a file's profiles.
const atDefaults = "/defaults"

func atImage(i int) string { return fmt.Sprintf("/images/%d/profile", i) }

// decoded is the profile n holds, checked. A refusal of its IPMI keys names their place under at, where the file gives
// the profile: what it was merged over was checked before it, so what is refused is the file's own there.
func decoded(n *yaml.Node, at string) (Profile, error) {
	var p Profile
	if err := yamlread.Decode(n, &p); err != nil {
		return Profile{}, err
	}
	if err := p.check(); err != nil {
		return p, err
	}
	return p, p.IPMI.check(at + "/ipmi")
}

// maxBody is the most bytes of a page or body a profile holds.
const maxBody = 64 << 10

// maxInvalid bounds the value a report entry whose quantity cannot be read is written with.
const maxInvalid = 64

// The most controllers a profile relays, and member forms one controller gives.
const maxRelays, maxMembers = 16, 256

// typeName is a resource type's name, as a body's @odata.type gives it without its namespace's version.
var typeName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,127}$`)

// statusWord is a word a Status's State or Health is written as.
var statusWord = regexp.MustCompile(`^[A-Za-z]{1,64}$`)

// relayed is a relayed controller's id, as the platform topology names controllers.
var relayed = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// headerName is a header field name: an HTTP token.
var headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

func invalid(says string) error { return fmt.Errorf("%w: %s", ErrInvalid, says) }

// check refuses a profile the node could not serve, holding it to what the controller takes of its sessions: a final
// status outside 200 to 599, or none where an answer is always given; an unauthorised answer that is no client error,
// or a logout that is no success; no session cap, timeout or resource name, or a session collection that is not one
// JSON object; a header that would break the head or sets the raw line; a page or body over maxBody; a negative
// connection cap; a duration given that is not over zero and at most a day; a report entry's invalid value that is
// not printable text of at most 64 bytes, or stale mark that is no pointer or falls on the entry's value;
// a seeded tag that is kept or not of 1 to 64 digits; an error head of over 64 headers, or stating one the node frames
// or that names one resource; and a session token too guessable or longer than any client expects.
func (p Profile) check() error {
	w, s := p.Writes, p.Sessions
	var refusals []Refusal
	for _, f := range w.Forms() {
		refusals = append(refusals, f.Refusal)
	}
	if len(p.Relays) > maxRelays || len(p.Errors.Members) > maxMembers {
		return invalid("more relayed controllers or member forms than allowed")
	}
	invalids := []map[Surface]Value[Invalid]{p.Bodies.Invalid}
	for _, r := range p.Relays {
		invalids = append(invalids, r.Bodies.Invalid)
	}
	for _, fs := range invalids {
		for s, f := range fs {
			if s == Report || f.V.State != "" && !statusWord.MatchString(f.V.State) ||
				f.V.Health != "" && !statusWord.MatchString(f.V.Health) {
				return invalid("an invalid form for the reports, or a status word that is not one")
			}
		}
	}
	members := slices.Collect(maps.Keys(p.Errors.Members))
	forms := []EntryForms{p.Bodies.Report.V}
	bodies := []string{p.Errors.Page.V, s.Collection.V}
	durations := []Value[time.Duration]{s.Timeout, p.Listener.Guard}
	queries := []Queries{p.Queries}
	etags := []ETag{p.Bodies.ETag.V}
	heads := []map[Form]Value[[][]string]{p.Errors.Heads}
	for id, r := range p.Relays {
		if !relayed.MatchString(id) || len(r.Errors.Members) > maxMembers {
			return invalid("a relayed controller not named by an id, or more member forms than allowed")
		}
		members = slices.AppendSeq(members, maps.Keys(r.Errors.Members))
		bodies = append(bodies, r.Errors.Page.V, r.NotReady.V)
		durations = append(durations, r.Skew)
		forms = append(forms, r.Bodies.Report.V)
		queries = append(queries, r.Queries)
		etags, heads = append(etags, r.Bodies.ETag.V), append(heads, r.Errors.Heads)
	}
	for _, e := range etags {
		if e.Seeded && (e.Kept || e.Digits < 1 || e.Digits > 2*sha256.Size) {
			return invalid("a seeded tag that is kept, or of no hex digits or over 64")
		}
	}
	for _, hs := range heads {
		for _, h := range hs {
			if err := checkHead(h.V); err != nil {
				return err
			}
		}
	}
	if slices.ContainsFunc(members, func(m string) bool { return !typeName.MatchString(m) }) {
		return invalid("a member form not keyed by a collection type")
	}
	for _, f := range forms {
		if len(f.Invalid) > maxInvalid || strings.ContainsFunc(f.Invalid, func(r rune) bool { return r < ' ' || r > '~' }) {
			return invalid("a report entry's invalid value that is not printable text of at most 64 bytes")
		}
		if f.Stale != "" && !pointer(f.Stale) {
			return invalid("a report entry's stale mark that is no pointer")
		}
		if f.Stale == "/MetricValue" {
			return invalid("a report entry's stale mark at its value")
		}
	}
	for _, q := range queries {
		refusals = append(refusals, q.All.V, q.Unknown.V, q.Malformed.V, q.Range.V, q.Combination.V, q.Select.V.Refusal,
			q.TopSkip.V.Refusal, q.Only.V.Refusal)
		for _, e := range q.Expand {
			refusals = append(refusals, e.V.Refusal)
		}
		durations = append(durations, q.AllAfter)
	}
	for _, r := range refusals {
		if r.Status != 0 && !final(r.Status) {
			return invalid("a status outside 200 to 599")
		}
		if strings.ContainsAny(r.Location, "\r\n\x00") {
			return invalid("a header that is not a name and a value on one line")
		}
	}
	switch {
	case p.Listener.Conns.V < 0:
		return invalid("a negative connection cap")
	case p.Listener.Conns.From != "" && p.Listener.Conns.V == 0 || p.Listener.Guard.From != "" && p.Listener.Guard.V == 0:
		return invalid("a connection cap or socket guard written as zero")
	case s.Unauthorized.V.Status/100 != 4:
		return invalid("an unauthorised answer that is not a client error")
	case s.Logout.V.Status/100 != 2:
		return invalid("a logout that is not a success")
	case s.Cap.V <= 0 || s.Timeout.V <= 0:
		return invalid("a session cap or timeout that is not over zero")
	case s.Session.V.Type == "" || s.Session.V.Name == "":
		return invalid("a session resource without its type and name")
	}
	nf := s.NotFound.V
	answers := []Answer{s.Unauthorized.V, s.LoginRefused.V, s.Full.V, s.Malformed.V, s.Forbidden.V, s.Logout.V}
	// Only the session not-found answer may be none, which answers it as any path not found.
	if nf.Status != 0 || len(nf.Headers) > 0 || nf.Body != "" {
		answers = append(answers, nf)
	}
	for _, a := range answers {
		if !final(a.Status) {
			return invalid("a status outside 200 to 599")
		}
		for _, h := range a.Headers {
			if len(h) != 2 || !headerName.MatchString(h[0]) || strings.ContainsAny(h[1], "\r\n\x00") {
				return invalid("a header that is not a name and a value on one line")
			}
		}
		bodies = append(bodies, a.Body)
	}
	if _, err := redfish.Members([]byte(s.Collection.V)); err != nil {
		return invalid("a session collection that is not one JSON object")
	}
	for _, b := range bodies {
		if len(b) > maxBody {
			return invalid("a page or body over 64 KiB")
		}
	}
	for _, d := range durations {
		if outOfBounds(d) {
			return invalid(badDuration)
		}
	}
	return s.Token.V.check()
}

// badDuration is how a duration that is outOfBounds is refused.
const badDuration = "a duration not over zero and at most a day"

// outOfBounds says whether a duration is given and is none a node can wait.
func outOfBounds(d Value[time.Duration]) bool {
	return (d.From != "" || d.V != 0) && (d.V <= 0 || d.V > 24*time.Hour)
}

// maxHead is the most headers an error head holds.
const maxHead = 64

// framedHeaders are the headers an error head may not state: the node frames the answer itself, and an error answer
// names no one resource.
var framedHeaders = map[string]bool{"transfer-encoding": true, "etag": true, "allow": true, "link": true}

// checkHead refuses an error head of more than maxHead headers, one that is not a name and a value on one line, and
// one framedHeaders names.
func checkHead(head [][]string) error {
	if len(head) > maxHead {
		return invalid("an error head of over 64 headers, or with one the node frames or that names one resource")
	}
	for _, h := range head {
		if len(h) != 2 || !headerName.MatchString(h[0]) || strings.ContainsAny(h[1], "\r\n\x00") {
			return invalid("a header that is not a name and a value on one line")
		}
		if framedHeaders[strings.ToLower(h[0])] {
			return invalid("an error head of over 64 headers, or with one the node frames or that names one resource")
		}
	}
	return nil
}

// final reports whether n is a final HTTP status.
func final(n int) bool { return n >= 200 && n <= 599 }

// check refuses a token alphabet that is not distinct printable ASCII, and a token of under 96 bits, which a client
// could guess, or over 256.
func (t Token) check() error {
	seen := map[rune]bool{}
	for _, c := range t.Alphabet {
		if c < '!' || c > '~' || seen[c] {
			return invalid("a token alphabet that is not distinct printable characters")
		}
		seen[c] = true
	}
	if bits := float64(t.Length) * math.Log2(float64(len(seen))); len(seen) < 2 || bits < 96 || bits > 256 {
		return invalid("a token of under 96 or over 256 bits")
	}
	return nil
}

// The names a family file gives each enumeration's values.
var (
	fromNames     = map[From]string{Capture: "capture", Manual: "manual", Emulated: "emulated", Provisional: "provisional"}
	formNames     = map[Form]string{Page: "page", Empty: "empty", Redfish: "redfish"}
	envelopeNames = map[Envelope]string{Wrapped: "wrapped", Direct: "direct"}
	matchNames    = map[Match]string{ByMessageID: "message-id", ByStatus: "status"}
	supportNames  = map[Support]string{Refused: "refused", Served: "served", Ignored: "ignored"}
	surfaceNames  = map[Surface]string{SensorReading: "sensor-reading", Legacy: "legacy", Listed: "listed", Report: "report"}
	numberNames   = map[Number]string{AsCaptured: "as-captured", Shortest: "shortest", IntString: "int-string"}
	spellingNames = map[Spelling]string{KeptSpelling: "as-captured", Words: "words", Digits: "digits"}
	unreadNames   = map[Unread]string{Null: "null", Omitted: "omitted", Last: "last"}
	listingNames  = map[Listing]string{Kept: "kept", Dropped: "dropped", Unlisted: "unlisted"}
	repeatNames   = map[Repeat]string{AsHeader: "header"}
)

// named sets v to the value names gives text, refusing a name it does not give.
func named[T comparable](names map[T]string, text []byte, v *T) error {
	for k, s := range names {
		if s == string(text) {
			*v = k
			return nil
		}
	}
	return errors.New("profile: no such name")
}

// UnmarshalText reads a From by its name in a family file, refusing a name not given.
func (f *From) UnmarshalText(text []byte) error { return named(fromNames, text, f) }

// UnmarshalText reads a Form by its name in a family file.
func (f *Form) UnmarshalText(text []byte) error { return named(formNames, text, f) }

// UnmarshalText reads an Envelope by its name in a family file.
func (e *Envelope) UnmarshalText(text []byte) error { return named(envelopeNames, text, e) }

// UnmarshalText reads a Match by its name in a family file.
func (m *Match) UnmarshalText(text []byte) error { return named(matchNames, text, m) }

// UnmarshalText reads a Support by its name in a family file.
func (s *Support) UnmarshalText(text []byte) error { return named(supportNames, text, s) }

// UnmarshalText reads a Surface by its name in a family file.
func (s *Surface) UnmarshalText(text []byte) error { return named(surfaceNames, text, s) }

// UnmarshalText reads a Number by its name in a family file.
func (n *Number) UnmarshalText(text []byte) error { return named(numberNames, text, n) }

// UnmarshalText reads a Spelling by its name in a family file.
func (s *Spelling) UnmarshalText(text []byte) error { return named(spellingNames, text, s) }

// UnmarshalText reads an Unread by its name in a family file.
func (u *Unread) UnmarshalText(text []byte) error { return named(unreadNames, text, u) }

// UnmarshalText reads a Listing by its name in a family file.
func (l *Listing) UnmarshalText(text []byte) error { return named(listingNames, text, l) }

// UnmarshalText reads a Repeat by its name in a family file.
func (r *Repeat) UnmarshalText(text []byte) error { return named(repeatNames, text, r) }
