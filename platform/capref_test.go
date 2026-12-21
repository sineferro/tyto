// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const capabilityPage = "../docs/reference/capabilities.md"

// goDoc is the doc comments of a package's types, by name: each type's own, and each field's.
type goDoc struct {
	types  map[string]string
	fields map[string]map[string]string
}

// readGoDoc is the doc comments of the types the Go file at path declares.
func readGoDoc(path string) (goDoc, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments)
	if err != nil {
		return goDoc{}, err
	}
	d := goDoc{types: map[string]string{}, fields: map[string]map[string]string{}}
	for _, decl := range f.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || g.Tok != token.TYPE {
			continue
		}
		for _, s := range g.Specs {
			ts := s.(*ast.TypeSpec)
			doc := ts.Doc
			if doc == nil && len(g.Specs) == 1 {
				doc = g.Doc
			}
			d.types[ts.Name.Name] = doc.Text()
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				continue
			}
			d.fields[ts.Name.Name] = map[string]string{}
			for _, fld := range st.Fields.List {
				text := fld.Doc.Text()
				if text == "" {
					text = fld.Comment.Text()
				}
				for _, n := range fld.Names {
					d.fields[ts.Name.Name][n.Name] = text
				}
			}
		}
	}
	return d, nil
}

// capabilityWords are the closed words a capability's parameter takes, by "<type>.<field>", and the word taken where
// none is given, if any.
func capabilityWords() map[string][]string {
	return map[string][]string{
		"Reset.Acts":                   stringsOf(ResetActs),
		"BootOverride.TargetAfterOnce": onceTargets,
		"StagedSettings.LivePatch":     livePatches,
		"StagedSettings.Copy":          copies,
		"StagedSettings.ApplyOn":       applyOns,
		"StoredPointer.Kind":           storedKinds,
		"VirtualMedia.Protocols":       slices.Sorted(maps.Keys(TransferProtocols)),
		"DesyncEffect.Effect":          DesyncEffects,
		"DesyncEffect.Outcome":         {DesyncDropped, DesyncDeferred},
		"DesyncEffect.Until":           DesyncUntil,
		"DesyncEffect.Reports":         {ReportsTruth, ReportsAsked},
		"SurfaceTrigger.State":         SurfaceStates,
		"Ladder.Scope":                 LoadScopes,
		"Ladder.Clears":                LoadClears,
		"SymptomForm.Symptom":          Symptoms,
	}
}

// capabilityNotes are what a capability's own checks refuse beyond its parameters' forms, by its type.
func capabilityNotes() map[string]string {
	quote := func(ws []string) string { return "`" + strings.Join(ws, "`, `") + "`" }
	return map[string]string{
		"Reset": "Each key of `acts` names a `ResetType`, and its value the act that type does. A key the system does not " +
			"advertise is never reached, and a `ResetType` it does not name does what its DMTF definition says. A system " +
			"advertises the values its reset action lists inline and those the `ActionInfo` it links to lists, a value " +
			"either lists counting, as no capture yet shows a controller that holds one list over the other.",
		"Desync": "A set holds one rule for an effect. A deferred rule names `until` and a dropped one does not; a rule " +
			"that waits for `host-reset`, `dc-cycle` or `power-on` needs a controller that powers a computer, and a " +
			"power-on never waits for a power-on. An effect of power or a reset reports the truth, since a believed power " +
			"state needs a second machine. A `pattern` gives `every` or `probability`, never both, and `offset` goes only " +
			"with `every`, below it. A deferred effect lands as its event happens, in order with every other write, and a " +
			"later write of the controller's to one of its keys supersedes it.",
		"SurfaceLife": "A surface is up, stuck, crashed, restarting or stale. A stuck surface takes no connection and answers " +
			"nothing, a crashed or restarting one refuses connections on Linux and elsewhere takes them and resets them " +
			"(over IPMI it refuses on Linux where the kernel lets it, and else drops what comes), and a stale one answers " +
			"from a copy of its controller's state taken as it went stale. A crashed surface restarts after `restart`, " +
			"and a state with a `for` ends when it is over; with none it holds until the operator ends it or the " +
			"controller resets. A crash ends every Redfish session, and so does a restart of a stuck surface, which is " +
			"killed; a clean restart, `restarting` by itself, keeps them. A trigger is tried only while the " +
			"surface is up and counts afresh when its state ends. The first trigger that fires wins. A `connections` " +
			"count must be below the connection cap of the controller's family, and a `sessions` count below its session cap. " +
			"Only the exposing controller has a surface. The set names `redfish`, `ipmi` or both: `ipmi` only where it " +
			"serves IPMI over LAN. `connections` is of `redfish` alone and `sessions` of `ipmi` alone.",
		"Ladder": "Thresholds are the platform's data; each step's `when` holds as a surface trigger's does, counting the " +
			"connections of the process up now. A step holds what its time and load leave it, and steps down by itself on " +
			"the node clock, with no request needed. The exposing controller's slow and refusing steps answer in its " +
			"listener's place, and its silent and stuck states hold connections as a stuck surface does; where its set " +
			"states no `surface-life`, its surface restarts as long as it boots. A last state that recovers restarts the " +
			"surface at once, its connections reset, until the controller's reboot ends it. An act that sets the surface, " +
			"or a trigger that fires, replaces the state its load reached. A relayed controller's ladder states no " +
			"`connections`, an exposing controller's step above a silent one counts only `connections`, and a " +
			"`connections` count must be below the connection cap of the controller's family. Only on Linux does a " +
			"silent state notice a client it holds that leaves, so that the connection stops counting; on other unix " +
			"systems a silent step reached by `connections` should state `for`, or it holds until an act ends it.",
		"FirmwareUpdate": "A controller with it takes an image pushed to the update service's `HttpPushUri` as the request " +
			"body, or to its `MultipartHttpPushUri` as the `UpdateFile` part of a form, and answers 202 with a `Location` " +
			"for the task it made. The image is hashed as it streams and kept nowhere. What its SHA-256 digest names is the " +
			"operator's expectation of it, else the tree's `images.yaml`: the versions it sets in the pending slots of the " +
			"parts the controller flashes, or the refusal it is refused with. Where any digest is stated, an image none names " +
			"is refused as `mismatch`; where none is, it is taken and sets no version. A `SimpleUpdate` action is " +
			"unsupported unless `fetch` is given. With it the controller fetches the image the action names over HTTP or " +
			"HTTPS, with no check of the certificate, no proxy and none of the client's credentials, and following at most " +
			"three redirects, each to a protocol it takes and an address with no login, and answers when the fetch is done: " +
			"the image is judged as a pushed one " +
			"is. A fetch that fails for any reason, a body over `maxImage`, one cut off and one framed only by the " +
			"connection's close included, is refused as `fetchFailed`, which says nothing of the cause. A protocol the " +
			"action names that `fetch` does not take, or one the action does not advertise, inline or in its " +
			"`ActionInfo`, where it advertises any, is refused as the family refuses a value outside its list, and an " +
			"address that is not one the controller can read, one with no scheme or whose scheme is not the protocol's " +
			"included, as one of the wrong form, before anything is fetched. A refusal that repeats the address leaves " +
			"out any login it holds. A form's parameters and a `SimpleUpdate` may name `Targets`, the inventory resources " +
			"an update is for. Where `targets` is given, a target whose resource the controller's binding shows the " +
			"version of no slot of is refused in that form, before a `SimpleUpdate` fetches anything, and an update " +
			"writes only the slots its targets name, refused as `mismatch` where its image sets none of them; an empty " +
			"target names nothing.",
		"MachineActs": "A form whose `path` is an action takes a POST whose body holds `value` at `pointer` and nothing " +
			"else; one whose `path` is a resource takes a PATCH setting `value` there, through every gate a write passes, " +
			"and refuses another value as the family refuses one outside its list. Any other request is answered as where " +
			"no form is stated. A form that gives `method` is taken by that method alone, an action by a PATCH whose body " +
			"holds `value` at `pointer` and nothing else, and a resource likewise by a POST, each through the gates an " +
			"action passes, and an action its owner does not list is not found by either method. A `method` the " +
			"captured `Allow` of the resource excludes is refused. An `ac-cycle`, here or of a `reset` type, is done as " +
			"the operator's AC cycle is, once the write is answered: the controllers lose their power and answer nothing " +
			"until their boot ends. Only the BMC hands an AC cycle on: on a relayed controller's set it is refused.",
		"BootOverride": "Where a list is not given it takes the values the DMTF schema defines for the property.\n\n" +
			"Where the set serves IPMI the override is its [boot flags](../guides/ipmi.md#the-boot-flags) too, unless the\n" +
			"set's `ipmi` [splits them](roost.md#ipmi-1). " +
			"A boot takes a `Once` override as it completes. `BootSourceOverrideEnabled` is then `Disabled`, " +
			"`BootSourceOverrideTarget` `None` and `BootNext` null; the mode stays. Where `targetAfterOnce` is `keep`, or the " +
			"capture lists allowable targets and `None` is not one of them, the target stays the one the boot took, so " +
			"that a client's write of what it reads is one the system lists; a write of `Once` alone then arms that target " +
			"again. A factory default leaves the target of an override as such a boot does. " +
			"A `Continuous` override stays as it is, and one that a client disabled keeps its target. " +
			"An override that the capture shows armed stands from the start, and the first boot takes it. " +
			"The captured `BootNext` is null as soon as a client writes any of the override, unless that gives another.",
		"StoredSettings": "It never keeps an annotation or the properties " + quote(unstored) + ", and no resource " +
			"at or under " + quote(notSettings) + ". It names at least one resource or pointer.",
	}
}

const capabilityHead = `# Capabilities

<!-- Generated from the capability registry by TestCapabilityReference in package platform. Do not edit it; rewrite it
with: go test ./platform -run '^TestCapabilityReference$' -update -->

A capability is a generic behaviour that a controller set switches on in its ` + "`capabilities`" + `, by its name
with its parameters, or ` + "`{}`" + ` for none. A capability the set does not name does not run, and one named with no
value at all (` + "`reset:`" + `) is refused. A platform tree offers each capability any of its sets switches on, so a
scenario that ` + "`needs`" + ` one runs only on machines whose tree has it. The roost reference,
[roost.md](roost.md), documents the files around these.

Parameters take these forms:

- A path is absolute under ` + "`/redfish/v1`" + `, or starts ` + "`{system}`" + ` or ` + "`{manager}`" + `: the system
  resource the controller powers, or the manager its capture links as managing it. It has no ` + "`.`" + ` or ` +
	"`..`" + ` segment.
- A pointer is a JSON Pointer to one property below the body's root.
`

// renderCapabilities is the capability reference: each capability of t, a struct whose fields are pointers to the
// parameters' structs, with the doc comments of d. It fails on a capability with no doc comment, a parameter of a kind
// it cannot name, and a word or note for a type or field the capabilities do not have.
func renderCapabilities(t reflect.Type, d goDoc, words map[string][]string, notes map[string]string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(capabilityHead)
	fmt.Fprintf(&b, "- A list or map holds at most %d entries, and a value at most %d bytes.\n", maxCapEntries, maxCapValue)
	b.WriteString("\n<!-- keys platform.Capabilities -->\n\n")
	used, seen := map[string]bool{}, map[string]string{}
	var body bytes.Buffer
	for f := range t.Fields() {
		name := yamlKey(f)
		pt := f.Type.Elem()
		text := cmpText(d.fields[t.Name()][f.Name], d.types[pt.Name()])
		if text == "" {
			return nil, fmt.Errorf("the capability %s has no doc comment", name)
		}
		desc := prose(text, pt, name)
		first, _, _ := strings.Cut(strings.TrimPrefix(desc, "`"+name+"` "), ". ")
		b.WriteString(wrap("`"+name+"`: "+strings.TrimSuffix(first, ".")+".", "- ") + "\n")
		fmt.Fprintf(&body, "\n## `%s`\n\n%s\n", name, wrap(desc, ""))
		if n, ok := notes[pt.Name()]; ok {
			used[pt.Name()] = true
			fmt.Fprintf(&body, "\n%s\n", wrap(n, ""))
		}
		if err := params(&body, pt, d, words, used, seen, name, "platform."+pt.Name(), ""); err != nil {
			return nil, err
		}
	}
	for _, k := range slices.Sorted(maps.Keys(words)) {
		if !used[k] {
			return nil, fmt.Errorf("the words for %s name no parameter", k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(notes)) {
		if !used[k] {
			return nil, fmt.Errorf("the note for %s names no capability", k)
		}
	}
	b.Write(body.Bytes())
	return b.Bytes(), nil
}

// params writes the parameters of the struct pt, of the capability capName, under the block's marker, then those of
// each struct it lists. A block seen already is named where it was seen and not written again: a block has one marker.
func params(b *bytes.Buffer, pt reflect.Type, d goDoc, words map[string][]string, used map[string]bool,
	seen map[string]string, capName, block, of string) error {
	if pt.NumField() == 0 {
		b.WriteString("\nIt takes no parameters: write it `{}`.\n")
		return nil
	}
	if first, ok := seen[block]; ok {
		fmt.Fprintf(b, "\nThe members of `%s` are those of %s above.\n", strings.TrimPrefix(of, "."), first)
		return nil
	}
	seen[block] = "`" + strings.TrimPrefix(of, ".") + "` of `" + capName + "`"
	switch {
	case strings.HasPrefix(of, "."):
		fmt.Fprintf(b, "\nThe members of `%s`:\n", of[1:])
	case of != "":
		fmt.Fprintf(b, "\nEach entry of `%s`:\n", of)
	}
	fmt.Fprintf(b, "\n<!-- keys %s -->\n\n", block)
	var nested []reflect.StructField
	for f := range pt.Fields() {
		kind, err := kindOf(f.Type)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", pt.Name(), f.Name, err)
		}
		line := fmt.Sprintf("`%s` (%s)", yamlKey(f), kind)
		if doc := d.fields[pt.Name()][f.Name]; doc != "" {
			line += ": " + strings.TrimSuffix(prose(doc, pt, ""), ".")
		}
		if ws, ok := words[pt.Name()+"."+f.Name]; ok {
			used[pt.Name()+"."+f.Name] = true
			line += oneOf(ws, f.Type.Kind())
		}
		b.WriteString(wrap(line+".", "- ") + "\n")
		in := f.Type
		if k := in.Kind(); k == reflect.Pointer || k == reflect.Slice || k == reflect.Map {
			in = in.Elem()
		}
		if in.Kind() == reflect.Struct && in.PkgPath() == pt.PkgPath() {
			nested = append(nested, f)
		}
	}
	for _, f := range nested {
		of, in := yamlKey(f), f.Type
		if in.Kind() != reflect.Struct {
			in = in.Elem()
		}
		if f.Type.Kind() == reflect.Pointer || f.Type.Kind() == reflect.Struct {
			of = "." + of
		}
		if err := params(b, in, d, words, used, seen, capName, "platform."+in.Name(), of); err != nil {
			return err
		}
	}
	return nil
}

// oneOf is a closed list's words as the page gives them for a parameter of kind k, naming the word an empty value
// takes.
func oneOf(ws []string, k reflect.Kind) string {
	var named []string
	for _, w := range ws {
		if w != "" {
			named = append(named, "`"+w+"`")
		}
	}
	lead := "; one of "
	switch k {
	case reflect.Map:
		lead = "; each value one of "
	case reflect.Slice:
		lead = "; each one of "
	}
	out := lead + strings.Join(named, ", ")
	if slices.Contains(ws, "") {
		out += "; " + named[0] + " where not given"
	}
	return out
}

// kindOf is a parameter's Go type as the page names it.
func kindOf(t reflect.Type) (string, error) {
	switch t.Kind() {
	case reflect.String:
		if t.PkgPath() != "" {
			return "word", nil
		}
		return "text", nil
	case reflect.Bool:
		return "true or false", nil
	case reflect.Int:
		return "integer", nil
	case reflect.Int64:
		if t == reflect.TypeFor[time.Duration]() {
			return "duration", nil
		}
		return "integer", nil
	case reflect.Float64:
		return "number", nil
	case reflect.Pointer:
		return kindOf(t.Elem())
	case reflect.Struct:
		return "object", nil
	case reflect.Slice:
		in, err := kindOf(t.Elem())
		return "list of " + in, err
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			break
		}
		in, err := kindOf(t.Elem())
		return "map of text to " + in, err
	}
	return "", errors.New("a parameter of a kind the page does not name")
}

func yamlKey(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
	return name
}

func cmpText(texts ...string) string {
	for _, t := range texts {
		if t = strings.TrimSpace(t); t != "" {
			return t
		}
	}
	return ""
}

var identifier = regexp.MustCompile(`\b[A-Z][A-Za-z]*\b`)

// prose is a doc comment as the page reads it: on one line, the type's name as the capability's, and each field's name
// as its key.
func prose(text string, t reflect.Type, capability string) string {
	text = strings.Join(strings.Fields(text), " ")
	return identifier.ReplaceAllStringFunc(text, func(w string) string {
		if w == t.Name() && capability != "" {
			return "`" + capability + "`"
		}
		if f, ok := t.FieldByName(w); ok && t.Kind() == reflect.Struct {
			return "`" + yamlKey(f) + "`"
		}
		return w
	})
}

// wrap breaks text into lines of at most 120 columns, the first led by lead and the rest indented under it.
func wrap(text, lead string) string {
	const width = 120
	indent := strings.Repeat(" ", len(lead))
	var lines []string
	line, empty := lead, true
	for _, w := range strings.Fields(text) {
		if !empty && len(line)+1+len(w) > width {
			lines = append(lines, line)
			line, empty = indent, true
		}
		if !empty {
			line += " "
		}
		line, empty = line+w, false
	}
	return strings.Join(append(lines, line), "\n")
}

func TestCapabilityReference(t *testing.T) {
	d, err := readGoDoc("capabilities.go")
	if err != nil {
		t.Fatal(err)
	}
	got, err := renderCapabilities(reflect.TypeFor[Capabilities](), d, capabilityWords(), capabilityNotes())
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile(capabilityPage, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if want, err := os.ReadFile(capabilityPage); err != nil || !bytes.Equal(want, got) {
		t.Errorf("the capability reference differs from %s: if the change is meant, rerun with -update and commit it",
			capabilityPage)
	}
}

func TestCapabilityReferenceRefuses(t *testing.T) {
	d, err := readGoDoc("capabilities.go")
	if err != nil {
		t.Fatal(err)
	}
	ct := reflect.TypeFor[Capabilities]()
	if _, err := renderCapabilities(ct, d, capabilityWords(), capabilityNotes()); err != nil {
		t.Fatalf("the registry as it stands is refused: %v", err)
	}
	undocumented := goDoc{types: maps.Clone(d.types), fields: maps.Clone(d.fields)}
	delete(undocumented.types, "BootOrder")
	cases := []struct {
		name  string
		d     goDoc
		words map[string][]string
		notes map[string]string
	}{
		{"a capability with no doc comment", undocumented, capabilityWords(), capabilityNotes()},
		{"words for no parameter", d, map[string][]string{"Reset.Gone": {"x"}}, capabilityNotes()},
		{"a note for no capability", d, capabilityWords(), map[string]string{"Gone": "x"}},
	}
	for _, c := range cases {
		t.Run(c.name+" is refused", func(t *testing.T) {
			if _, err := renderCapabilities(ct, c.d, c.words, c.notes); err == nil {
				t.Error("renderCapabilities = nil error, want a refusal")
			}
		})
	}
	type bad struct {
		M map[int]string `yaml:"m"`
	}
	type withBad struct {
		B *bad `yaml:"b"`
	}
	bd := goDoc{types: map[string]string{"bad": "bad is a capability."}, fields: map[string]map[string]string{}}
	if _, err := renderCapabilities(reflect.TypeFor[withBad](), bd, nil, nil); err == nil {
		t.Error("a parameter keyed by an integer is rendered, want a refusal")
	}
}
