// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
)

// The layout: the file that marks a roost, and the directories of its kinds.
const (
	marker    = "roost.yaml"
	families  = "families"
	platforms = "platforms"
	sanitizer = "sanitizer"
)

// What init writes. The ignore file keeps what tyto writes under captures/ by default out of the roost's history,
// and lets the tools' check that their output is ignored pass there; a sanitized unit is added by name.
const (
	roostYAML = "apiVersion: " + yamlread.APIVersion + "\nkind: Roost\n"
	ignore    = "/captures/raw/\n/captures/sanitized/*\n"
)

// SanitizedDir is where a roost keeps its sanitized captures, one directory each with its report beside it.
const SanitizedDir = "captures/sanitized"

// WaiversDir is where a roost keeps the waivers each sanitized capture's report is verified with, as <capture>.jsonl.
const WaiversDir = "waivers"

// The limits: the marker's bytes and nesting, the platform trees, the bundles of one tree, which with the tree's
// other files stay within the files one tree read takes, and the bytes a check reads of every tree in all.
var maxMarker, maxMarkerDepth, maxPlatforms, maxBundles, maxPlatformBytes = 4 << 10, 8, 256, 256, 256 << 20

// maxRuleFiles is the most rule files the sanitizer directory holds, its dotfiles aside.
const maxRuleFiles = 64

// The errors of a directory that cannot be used as asked, which are the caller's to fix, unlike a roost refused.
var (
	ErrNoDir    = errors.New("roost: the directory is not there, or is not a directory")
	ErrNotEmpty = errors.New("roost: the directory is not empty")
	ErrMake     = errors.New("roost: the directory cannot be made")
)

// The refusals of a roost, after the yamlread kinds, each naming where in the layout and quoting nothing.
var (
	ErrLayout       = errors.New("is not laid out as a roost")
	ErrTooMany      = errors.New("holds more entries than allowed")
	ErrBytes        = errors.New("take the roost over the bytes a check reads")
	ErrNoSuchBundle = errors.New("has no such bundle")
	ErrNoRuleFile   = errors.New("names a rule file the roost does not hold")
	ErrSetKey       = errors.New("has a key where its family reads no image name, or none where it reads one")
)

// ValidID says whether name is an id of the layout, a platform tree's, a bundle's or a family's, which a sanitized capture
// is named by too. It is a family's name as a capture records it, so that every family a capture can be tagged with is
// one a roost can name.
func ValidID(name string) bool { return capdir.ValidFamily(name) }

// Roost is an open roost: its directory, its families directory when it has one, its sanitizer directory once it was asked
// for, and what its platform trees may still be read for.
type Roost struct {
	root, families, sanitizer *os.Root
	read                      budget
	room                      int64 // the bytes the sanitized captures may still be read, once bounded
	bounded                   bool
	mu                        sync.Mutex
	trees                     map[string]treeRead // each platform tree read so far, by name
}

// treeRead is what reading a platform tree gave, which is given again, not read again, to whoever asks for it next.
type treeRead struct {
	l   *loaded
	err error
}

// Init makes dir a roost: dir, which must be absent or empty, gains the marker, the ignore file and the kinds'
// directories. Its parent must exist.
func Init(dir string) error {
	if err := os.Mkdir(dir, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
		return ErrMake
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ErrNoDir
	}
	defer root.Close()
	d, err := root.Open(".")
	if err != nil {
		return ErrMake
	}
	names, err := d.Readdirnames(1)
	d.Close()
	switch {
	case len(names) > 0:
		return ErrNotEmpty
	case err != nil && !errors.Is(err, io.EOF):
		return ErrMake
	}
	for _, f := range []struct{ name, body string }{{marker, roostYAML}, {".gitignore", ignore}} {
		if err := create(root, f.name, f.body); err != nil {
			return ErrMake
		}
	}
	for _, kind := range []string{families, platforms} {
		if err := root.Mkdir(kind, 0o750); err != nil {
			return ErrMake
		}
	}
	return nil
}

func create(root *os.Root, name, body string) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Open opens the roost at dir: a directory whose marker is a Roost's, and whose families, if it has any, are a
// directory within it. A link where a kind's directory belongs is refused, not followed.
func Open(dir string) (*Roost, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, ErrNoDir
	}
	r := &Roost{root: root, read: budget{left: maxPlatformBytes}}
	if err := marked(root); err != nil {
		r.Close()
		return nil, err
	}
	switch ok, err := kind(root, families, families); {
	case err != nil:
		r.Close()
		return nil, err
	case ok:
		if r.families, err = root.OpenRoot(families); err != nil {
			r.Close()
			return nil, refused(families, yamlread.ErrRead)
		}
	}
	return r, nil
}

// Dir is the roost's directory, which a sanitized capture is opened in by name.
func (r *Roost) Dir() *os.Root { return r.root }

// LimitCaptures bounds the bytes the sanitized captures read through the roost may total, from now on; the roost has
// no bound until it is set.
func (r *Roost) LimitCaptures(n int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.room, r.bounded = n, true
}

// CaptureRoom is the bytes of sanitized captures the roost may still be read, and whether it is bounded.
func (r *Roost) CaptureRoom() (room int64, bounded bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return max(r.room, 0), r.bounded
}

// ChargeCaptures counts n bytes read of a sanitized capture against the roost's bound, which every read of a capture is
// charged to and nothing returns.
func (r *Roost) ChargeCaptures(n int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.room -= n
}

// Close lets the roost go.
func (r *Roost) Close() error {
	if r.families != nil {
		r.families.Close()
	}
	if r.sanitizer != nil {
		r.sanitizer.Close()
	}
	return r.root.Close()
}

// kind reports whether root holds the directory name, called label in errors, refusing anything else there, a link
// included.
func kind(root *os.Root, name, label string) (bool, error) {
	fi, err := root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, refused(label, yamlread.ErrRead)
	case !fi.IsDir():
		return false, refused(label, fmt.Errorf("%w: not a directory", ErrLayout))
	}
	return true, nil
}

// marked refuses a directory whose marker is missing, or is not a Roost's alone.
func marked(root *os.Root) error {
	y := yamlread.New(yamlread.Limits{Bytes: maxMarker, Files: 1, Total: maxMarker, Nodes: maxMarker, Width: maxMarker,
		Depth: maxMarkerDepth, KeyWork: 2 * maxMarker * maxMarker})
	data, err := y.File(root.FS(), marker)
	if err != nil {
		return refused(marker, err)
	}
	doc, err := y.Parse(data)
	if err == nil {
		err = yamlread.Header(doc, yamlread.APIVersion, "Roost")
	}
	if err == nil {
		err = yamlread.DecodeText(data, new(platform.Header))
	}
	if err != nil {
		return refused(marker, err)
	}
	return nil
}

func refused(name string, err error) error { return fmt.Errorf("roost: %s %w", name, err) }

// Sanitizer is the roost's directory of sanitizer rule files, <name>.yaml each; one the roost does not have holds none. It
// is opened when asked for, not by Open, so only what reads rule files can be refused for it. A file whose name is no rule
// file's, a link, a subdirectory and anything else that is not a regular file is refused, and so are more than 64 rule
// files; a dotfile is skipped, and not counted.
func (r *Roost) Sanitizer() (fs.FS, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sanitizer == nil {
		switch ok, err := kind(r.root, sanitizer, sanitizer); {
		case err != nil:
			return nil, err
		case !ok:
			return noRuleFiles{}, nil
		}
		dir, err := r.root.OpenRoot(sanitizer)
		if err != nil {
			return nil, refused(sanitizer, yamlread.ErrRead)
		}
		if err := ruleFiles(dir); err != nil {
			dir.Close()
			return nil, err
		}
		r.sanitizer = dir
	}
	return r.sanitizer.FS(), nil
}

// noRuleFiles is the sanitizer directory a roost does not have: the empty directory, which has no file to stat.
type noRuleFiles struct{ embed.FS }

func (noRuleFiles) Stat(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist }

// ruleFiles holds the sanitizer directory dir to its layout, naming an entry that is outside it when the name is plain.
func ruleFiles(dir *os.Root) error {
	d, err := dir.Open(".")
	if err != nil {
		return refused(sanitizer, yamlread.ErrRead)
	}
	defer d.Close()
	for n := 0; ; {
		es, err := d.ReadDir(maxRuleFiles + 1)
		for _, e := range es {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if n++; n > maxRuleFiles {
				return refused(sanitizer, ErrTooMany)
			}
			if name, yaml := strings.CutSuffix(e.Name(), ".yaml"); !yaml || !e.Type().IsRegular() || !rules.ValidName(name) {
				label := sanitizer
				if ValidID(e.Name()) {
					label += "/" + e.Name()
				}
				return refused(label, fmt.Errorf("%w: an entry outside the layout", ErrLayout))
			}
		}
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return refused(sanitizer, yamlread.ErrRead)
		}
	}
}

// checkRuleFiles reads every rule file of the sanitizer directory as a roost's, each with base alone, so that one with a
// rule base also gives is noticed, and returns the notices; and holds each family to name only files that the roost or
// the binary has, which load together over base as a capture of the family applies them.
func (r *Roost) checkRuleFiles(table profile.Table) (notices []string, err error) {
	fsys, err := r.Sanitizer()
	if err != nil {
		return nil, err
	}
	base, err := rules.Embedded("base")
	if err != nil {
		return nil, refused(sanitizer, err)
	}
	es, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, refused(sanitizer, yamlread.ErrRead)
	}
	held := map[string]rules.File{}
	for _, e := range es {
		name, yaml := strings.CutSuffix(e.Name(), ".yaml")
		if !yaml || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		f, err := rules.Read(fsys, name)
		var s *rules.Set
		if err == nil {
			s, err = rules.New(base, f)
		}
		if err != nil {
			return nil, refused(sanitizer, err)
		}
		if len(s.Covered()) > 0 {
			notices = append(notices, sanitizer+"/"+name+".yaml holds a rule that base also gives")
		}
		held[name] = f
	}
	for _, fam := range slices.Sorted(maps.Keys(table.Rules)) {
		set := []rules.File{base}
		for _, n := range table.Rules[fam].Sanitizer {
			f, ok := held[n]
			if !ok {
				if f, err = rules.Embedded(n); err != nil {
					return nil, refused(families+"/"+fam+".yaml", ErrNoRuleFile)
				}
			}
			set = append(set, f)
		}
		if _, err := rules.New(set...); err != nil {
			return nil, refused(families+"/"+fam+".yaml", err)
		}
	}
	return notices, nil
}

// suiteNotices names each family that states the limit of a cipher suite and leaves suiteLimits out, in its defaults or for
// an image, so that no login is held to what may have been meant to hold it.
func suiteNotices(table profile.Table) (notices []string) {
	tells := func(p profile.Profile) bool {
		return p.IPMI.SuiteLimits.From == profile.Provisional &&
			slices.ContainsFunc(p.IPMI.CipherSuites.V, func(c profile.CipherSuite) bool { return c.Limit != 0 })
	}
	for _, fam := range slices.Sorted(maps.Keys(table.Defaults)) {
		found := tells(table.Defaults[fam])
		for k, p := range table.Images {
			found = found || k.Family == fam && tells(p)
		}
		if found {
			notices = append(notices, families+"/"+fam+".yaml limits a cipher suite and leaves out suiteLimits, "+
				"so no login is held to the limit")
		}
	}
	return notices
}

// Families is the roost's directory of families; one the roost does not have holds none.
func (r *Roost) Families() fs.FS {
	if r.families == nil {
		// The zero embed.FS is an empty directory.
		return embed.FS{}
	}
	return r.families.FS()
}

// Checked reads the roost as a run would, and every file of its kinds: the families serve loads, each over its baseline,
// each platform tree for each of its bundles, and each machine, whose family and platform tree must be there; each tool,
// and the sources it names, without running a build; and each scenario, against them. It reads nothing outside the layout,
// and no capture of a machine; the sanitized captures a tree names are the callers', who read them within the budget the
// roost holds for them. It returns what it read: the families, each platform tree loaded once, and each machine with the
// variants it is checked in, at most so many in all.
func (r *Roost) Checked() (*Checked, error) {
	table, err := profile.Families(r.Families())
	if err != nil {
		return nil, err
	}
	notices, err := r.checkRuleFiles(table)
	if err != nil {
		return nil, err
	}
	names, err := r.treeNames()
	if err != nil {
		return nil, err
	}
	trees := map[string]*loaded{}
	for _, name := range names {
		if trees[name], err = r.tree(name); err != nil {
			return nil, err
		}
	}
	var ms []*seen
	err = r.EachMachine(func(name string, m *Oracle) error {
		switch {
		case !table.Has(m.Family):
			return refused(machines+"/"+name+".yaml", ErrNoFamily)
		case m.Platform != "" && trees[m.Platform] == nil:
			return refused(machines+"/"+name+".yaml", ErrNoTree)
		}
		s := &seen{name: name, family: m.Family, platform: m.Platform, switches: m.Switches}
		var tree []string
		if t := trees[m.Platform]; t != nil {
			tree, s.bundles = t.caps, t.bundles
		}
		s.offers = Offers(m, table, tree)
		ms = append(ms, s)
		return nil
	})
	if err != nil {
		return nil, err
	}
	held, err := r.checkTools()
	if err != nil {
		return nil, err
	}
	named, err := r.checkGoldens()
	if err != nil {
		return nil, err
	}
	acts, err := r.checkScenarios(table, ms, held, named)
	if err != nil {
		return nil, err
	}
	if err := checkKeys(table, names, trees); err != nil {
		return nil, err
	}
	entries, err := checkCaptures(names, trees, ms)
	if err != nil {
		return nil, err
	}
	ch, err := launches(names, trees, ms, entries)
	if ch != nil {
		ch.acts, ch.notices = acts, slices.Concat(notices, suiteNotices(table))
	}
	return ch, err
}

// checkKeys holds each set of an exposing controller that a tree selects or takes its templates from to carry a key
// exactly where the controller's family reads one: from the image's name, by an image rule.
func checkKeys(table profile.Table, trees []string, loads map[string]*loaded) error {
	for _, tree := range trees {
		for _, p := range loads[tree].platforms {
			c, set := p.Exposing()
			rules, known := table.Rules[p.Topology.Controllers[c].Family]
			if set == nil || !known {
				continue
			}
			reads := rules.Key.Image.Source != (profile.Source{})
			if (set.Key != nil) != reads {
				return refused(platforms+"/"+tree+"/controllers/"+set.ID+".yaml", ErrSetKey)
			}
			if (set.ReferenceKey != nil) != reads {
				return refused(platforms+"/"+tree+"/controllers/"+set.CaptureSet+".yaml", ErrSetKey)
			}
		}
	}
	return nil
}

// loaded is a platform tree the check loaded: its bundles, the capabilities any of them switches on, and the platform of
// each bundle, in the order of bundles.
type loaded struct {
	bundles, caps []string
	platforms     []*platform.Platform
}

// Platform is the platform tree at bundle. A tree is read for all its bundles at once and once, however many starts
// name it, its bytes charged to the roost's budget as a check charges them.
func (r *Roost) Platform(tree, bundle string) (*platform.Platform, error) {
	l, err := r.tree(tree)
	if err != nil {
		return nil, err
	}
	i := slices.Index(l.bundles, bundle)
	if i < 0 {
		return nil, refused(platforms+"/"+tree+"/bundles", ErrNoSuchBundle)
	}
	return l.platforms[i], nil
}

// treeNames are the names of the roost's platform trees, sorted.
func (r *Roost) treeNames() ([]string, error) {
	switch ok, err := kind(r.root, platforms, platforms); {
	case err != nil:
		return nil, err
	case !ok:
		return nil, nil
	}
	return entries(r.root, platforms, platforms, maxPlatforms, true)
}

// CaptureSets are the sets of every platform tree whose files list captures, as tree/controller/level, by tree and then
// by set: those that no bundle selects too, which no check reads past the layout. Each tree is loaded first.
func (r *Roost) CaptureSets() ([]string, error) {
	names, err := r.treeNames()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, name := range names {
		if _, err := r.tree(name); err != nil {
			return nil, err
		}
		sets, err := r.captureSets(name)
		if err != nil {
			return nil, err
		}
		for _, s := range sets {
			out = append(out, name+"/"+s)
		}
	}
	return out, nil
}

// captureSets are the sets of the tree name whose files list captures, its reads charged to the roost's.
func (r *Roost) captureSets(name string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	dir := platforms + "/" + name
	tree, err := r.root.OpenRoot(dir)
	if err != nil {
		return nil, refused(dir, yamlread.ErrRead)
	}
	defer tree.Close()
	sets, err := platform.CaptureSets(charged{tree.FS(), &r.read})
	switch {
	case r.read.left < 0:
		return nil, refused(platforms, ErrBytes)
	case err != nil:
		return nil, fmt.Errorf("roost: %s: %w", dir, err)
	}
	return sets, nil
}

// Owns are the sets of controller that hold a capture of their own, among those the bundles of the tree select.
func (r *Roost) Owns(tree, controller string) ([]string, error) {
	l, err := r.tree(tree)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range l.platforms {
		if s := p.Sets[controller]; s != nil && s.CaptureSet == s.ID && !slices.Contains(out, s.ID) {
			out = append(out, s.ID)
		}
	}
	slices.Sort(out)
	return out, nil
}

// tree is the platform tree name loaded for each of its bundles, its reads charged to the roost's, the first time it is
// asked for. A name that is no id is refused unread.
func (r *Roost) tree(name string) (*loaded, error) {
	if !ValidID(name) {
		return nil, refused(platforms, ErrNoTree)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.trees[name]; ok {
		return t.l, t.err
	}
	l, err := r.read1(name)
	if r.trees == nil {
		r.trees = map[string]treeRead{}
	}
	r.trees[name] = treeRead{l, err}
	return l, err
}

// read1 loads the tree platforms/name for each of its bundles, its reads charged to the roost's.
func (r *Roost) read1(name string) (*loaded, error) {
	dir := platforms + "/" + name
	tree, err := r.root.OpenRoot(dir)
	if err != nil {
		return nil, refused(dir, yamlread.ErrRead)
	}
	defer tree.Close()
	switch ok, err := kind(tree, "bundles", dir+"/bundles"); {
	case err != nil:
		return nil, err
	case !ok:
		return nil, refused(dir+"/bundles", yamlread.ErrMissing)
	}
	bundles, err := entries(tree, "bundles", dir+"/bundles", maxBundles, false)
	if err != nil {
		return nil, err
	}
	if len(bundles) == 0 {
		return nil, refused(dir+"/bundles", yamlread.ErrMissing)
	}
	pls, err := platform.LoadBundles(charged{tree.FS(), &r.read}, bundles)
	switch {
	case r.read.left < 0:
		return nil, refused(platforms, ErrBytes)
	case err != nil:
		return nil, fmt.Errorf("roost: %s: %w", dir, err)
	}
	return &loaded{bundles: bundles, caps: derivedNeeds(pls), platforms: pls}, nil
}

// entries are the names in root's directory dir, called label in errors, but for its dotfiles: each a directory
// when dirs, else a .yaml file named without its extension, and at most most of them.
func entries(root *os.Root, dir, label string, most int, dirs bool) ([]string, error) {
	d, err := root.Open(dir)
	if err != nil {
		return nil, refused(label, yamlread.ErrRead)
	}
	defer d.Close()
	es, err := listing(d, label, most)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(es))
	for _, e := range es {
		name, yaml := strings.CutSuffix(e.Name(), ".yaml")
		if dirs {
			name, yaml = e.Name(), false
		}
		if !ValidID(name) || e.IsDir() != dirs || !dirs && !yaml {
			return nil, refused(label, fmt.Errorf("%w: an entry outside the layout", ErrLayout))
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

// listing is the entries of the directory d, called label in errors, but for its dotfiles, at most most of them.
func listing(d fs.File, label string, most int) ([]fs.DirEntry, error) {
	es, err := yamlread.Entries(d, most)
	switch {
	case errors.Is(err, yamlread.ErrEntries):
		return nil, refused(label, ErrTooMany)
	case err != nil:
		return nil, refused(label, yamlread.ErrRead)
	}
	return es, nil
}

// budget is what a check may still read.
type budget struct{ left int }

// charged is a tree whose reads are charged to a budget, refused once it is spent.
type charged struct {
	fs.FS
	b *budget
}

func (c charged) Stat(name string) (fs.FileInfo, error) { return fs.Stat(c.FS, name) }

func (c charged) ReadDir(name string) ([]fs.DirEntry, error) { return fs.ReadDir(c.FS, name) }

func (c charged) Open(name string) (fs.File, error) {
	f, err := c.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return chargedFile{f, c.b}, nil
}

type chargedFile struct {
	fs.File
	b *budget
}

// ReadDir lets a platform walk list a directory in parts, as it bounds what it lists.
func (f chargedFile) ReadDir(n int) ([]fs.DirEntry, error) {
	d, ok := f.File.(fs.ReadDirFile)
	if !ok {
		return nil, fs.ErrInvalid
	}
	return d.ReadDir(n)
}

func (f chargedFile) Read(p []byte) (int, error) {
	if f.b.left < 0 {
		return 0, ErrBytes
	}
	n, err := f.File.Read(p)
	f.b.left -= n
	return n, err
}

// PlatformBytes is the most bytes a check reads of the roost's platform trees in all.
func PlatformBytes() int { return maxPlatformBytes }

// Capabilities are the names of the capabilities the platform tree name switches on, in any set any of its bundles
// selects, and the needs that derivedNeeds adds, sorted: read with the tree, once and charged to the roost's budget, as
// its platforms are.
func (r *Roost) Capabilities(name string) ([]string, error) {
	l, err := r.tree(name)
	if err != nil {
		return nil, err
	}
	return slices.Clone(l.caps), nil
}

// derivedNeeds are what a platform tree gives a case to need: the capabilities any set of the platforms switches on, and
// divergences where any lists one in its register, firmware-steps where any has a step graph, and ipmi where any serves
// it, sorted.
func derivedNeeds(pls []*platform.Platform) []string {
	var names []string
	for _, p := range pls {
		if len(p.Divergences.Entries) > 0 {
			names = append(names, Divergences)
		}
		if p.Steps != nil {
			names = append(names, FirmwareSteps)
		}
		for _, s := range p.Sets {
			names = append(names, s.Capabilities.On()...)
			if s.IPMI != nil {
				names = append(names, NeedIPMI)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}
