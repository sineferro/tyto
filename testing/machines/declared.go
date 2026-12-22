// SPDX-License-Identifier: BSD-3-Clause

package machines

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/fixtures"
)

// What follows reads the machine file, or the roost beside it, and never the simulator: a case takes these as its
// oracle, so none of them takes a name the simulator gives.

// Expanded is the machine file's resources and failures in its default variant.
func (m *M) Expanded(t testing.TB) *roost.Expanded {
	t.Helper()
	x, err := m.Machine.Expand(nil)
	if err != nil {
		t.Fatalf("machine %s does not expand: %v", m.Name, err)
	}
	return x
}

// Declared is the JSON the machine file gives at pointer in the resource at path, "" where the resource has no such
// member. A resource the file lacks fails the test.
func (m *M) Declared(t testing.TB, path, pointer string) string {
	t.Helper()
	for _, res := range m.Expanded(t).Resources {
		if res.Path != path {
			continue
		}
		var v any
		dec := json.NewDecoder(bytes.NewReader(roost.Encode(res.Body, m.Machine.Styles[""])))
		dec.UseNumber() // a counter past 2^53 stays whole
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		for _, seg := range strings.Split(pointer, "/")[1:] {
			switch o := v.(type) {
			case map[string]any:
				var ok bool
				if v, ok = o[seg]; !ok {
					return ""
				}
			case []any:
				i, err := strconv.Atoi(seg)
				if err != nil || i < 0 || i >= len(o) {
					return ""
				}
				v = o[i]
			default:
				return ""
			}
		}
		text, _ := json.Marshal(v)
		return string(text)
	}
	t.Fatalf("machine %s declares no %s", m.Name, path)
	return ""
}

// Resource is the machine file's resource at path with the switches in on turned on; one the file lacks fails the test.
func (m *M) Resource(t testing.TB, path string, on ...string) roost.Res {
	t.Helper()
	x, err := m.Machine.Expand(on)
	if err != nil {
		t.Fatalf("machine %s does not expand: %v", m.Name, err)
	}
	for _, r := range x.Resources {
		if r.Path == path {
			return r
		}
	}
	t.Fatalf("machine %s declares no %s", m.Name, path)
	return roost.Res{}
}

// Members are the paths the collection at path lists in the machine file's default variant, whether the file has it built
// from its members or writes its body out. A resource that lists none fails the test.
func (m *M) Members(t testing.TB, path string) []string {
	t.Helper()
	if r := m.Resource(t, path); r.Collection != nil {
		return r.Collection.Members
	}
	var listed []struct {
		ID string `json:"@odata.id"`
	}
	if err := json.Unmarshal([]byte(m.Declared(t, path, "/Members")), &listed); err != nil || len(listed) == 0 {
		t.Fatalf("machine %s lists no members at %s: %v", m.Name, path, err)
	}
	out := make([]string, len(listed))
	for i, l := range listed {
		out[i] = l.ID
	}
	return out
}

// Header is the values of the headers the file of controller ctl writes under name, in order, as the file has them:
// a template stands as it is written.
func (m *M) Header(ctl, name string) []string {
	var out []string
	for _, h := range m.Machine.Styles[ctl].Headers {
		if len(h) > 1 && strings.EqualFold(h[0], name) {
			out = append(out, h[1])
		}
	}
	return out
}

// DeclaredList is the list of text the machine file gives at pointer in the resource at path; an empty or absent
// one fails the test.
func (m *M) DeclaredList(t testing.TB, path, pointer string) []string {
	t.Helper()
	var out []string
	if err := json.Unmarshal([]byte(m.Declared(t, path, pointer)), &out); err != nil || len(out) == 0 {
		t.Fatalf("machine %s gives no list at %s%s: %v", m.Name, path, pointer, err)
	}
	return out
}

// Scalar is a declared member's text where it is a string or a flag.
func Scalar(v any) (string, bool) {
	switch reflect.ValueOf(v).Kind() {
	case reflect.String, reflect.Bool:
		return fmt.Sprint(v), true
	}
	return "", false
}

// DeclaredMember is the member of the resource at path in the machine file, as text. A member that is no scalar, or
// absent, fails the test.
func (m *M) DeclaredMember(t testing.TB, path, member string) string {
	t.Helper()
	for _, r := range m.Expanded(t).Resources {
		if r.Path != path {
			continue
		}
		for _, mem := range r.Body {
			if s, ok := Scalar(mem.Value); ok && mem.Name == member {
				return s
			}
		}
	}
	t.Fatalf("machine %s declares no scalar %s at %s", m.Name, member, path)
	return ""
}

// Families is the families of the roost the machine is in, as they stand now; each caller gets a copy of its own.
func (m *M) Families(t testing.TB) profile.Table {
	t.Helper()
	table, err := familiesOf(m.Roost)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func familiesOf(dir string) (profile.Table, error) {
	root, err := os.OpenRoot(filepath.Join(dir, "families"))
	if err != nil {
		return profile.Table{}, err
	}
	defer root.Close()
	return profile.Families(root.FS())
}

// Starts are the starts a check of the machine's roost makes of the machine, in its order, so that a lane runs the machine
// where the roost starts it, with the switches it turns on, and nowhere else; a machine with none fails the test.
func (m *M) Starts(t testing.TB) []roost.Launch {
	t.Helper()
	starts, err := Starts(m.Roost)
	if err != nil {
		t.Fatalf("machine %s: the roost has no starts: %v", m.Name, err)
	}
	out := slices.DeleteFunc(starts, func(s roost.Launch) bool { return s.Machine != m.Name })
	if len(out) == 0 {
		t.Fatalf("machine %s has no start", m.Name)
	}
	return out
}

// Bundles are the bundles of the machine's starts, in their order.
func (m *M) Bundles(t testing.TB) []string {
	t.Helper()
	var out []string
	for _, s := range m.Starts(t) {
		if !slices.Contains(out, s.Bundle) {
			out = append(out, s.Bundle)
		}
	}
	return out
}

// On are the switches of the machine's first start at bundle, which a case that names the bundle alone turns on.
func (m *M) On(t testing.TB, bundle string) []string {
	t.Helper()
	starts := m.Starts(t)
	i := slices.IndexFunc(starts, func(s roost.Launch) bool { return s.Bundle == bundle })
	if i < 0 {
		t.Fatalf("machine %s has no start at %s", m.Name, bundle)
	}
	return starts[i].On
}

// Starts are the starts the roost at dir, tyto's own test roost where dir is empty, declares, as a check of it starts
// them, the captures its sets list beside their primary last, and the roost refused where it is. A roost is checked once
// for each content it has had.
func Starts(dir string) ([]roost.Launch, error) {
	if dir == "" {
		var err error
		if dir, err = OwnDir(); err != nil {
			return nil, err
		}
	}
	return starts.of(dir)
}

var starts = byContent[[]roost.Launch]{read: startsOf, copy: func(s []roost.Launch) []roost.Launch {
	out := slices.Clone(s)
	for i := range out {
		out[i].On = slices.Clone(out[i].On)
	}
	return out
}}

func startsOf(dir string) ([]roost.Launch, error) {
	r, err := roost.Open(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	ch, err := r.Checked()
	if err != nil {
		return nil, err
	}
	return append(ch.Starts(), ch.Entries()...), nil
}

// PlatformAt is the platform tree the machine names, loaded at bundle.
func (m *M) PlatformAt(t testing.TB, bundle string) *platform.Platform {
	t.Helper()
	r, err := roost.Open(m.Roost)
	if err != nil {
		t.Fatalf("machine %s has no roost: %v", m.Name, err)
	}
	defer r.Close()
	p, err := r.Platform(m.Machine.Platform, bundle)
	if err != nil {
		t.Fatalf("machine %s: %v", m.Name, err)
	}
	return p
}

// Replaceable is the first component of the platform, by name, whose serial a stated row binds: the one part of a
// machine a case can replace, whatever the platform calls its kind. at is the place the row binds, a path and a
// pointer joined by "#", its holes read from the component's name.
func Replaceable(t testing.TB, pl *platform.Platform) (component, at string) {
	t.Helper()
	component, at = Replaceables(pl)
	if component == "" {
		t.Fatal("the platform's stated rows bind no component's serial")
	}
	return component, at
}

// Replaceables is Replaceable where the platform may have none, which it answers with empty strings.
func Replaceables(pl *platform.Platform) (component, at string) {
	for _, name := range slices.Sorted(maps.Keys(pl.Hardware.Components)) {
		for _, set := range pl.Sets {
			for _, row := range set.Stated {
				re := regexp.MustCompile(`^` + holes.ReplaceAllString(regexp.QuoteMeta(row.Source), `(?P<$1>[^.]+)`) + `$`)
				g := re.FindStringSubmatch(machine.Serial(name).String())
				if g == nil {
					continue
				}
				at := row.At
				for i, hole := range re.SubexpNames() {
					if hole != "" {
						at = strings.ReplaceAll(at, "{"+hole+"}", g[i])
					}
				}
				return name, at
			}
		}
	}
	return "", ""
}

var holes = regexp.MustCompile(`\\\{([a-z]+)\\\}`)

// RelayIDs are the ids of the controllers the machine's family relays, sorted.
func (m *M) RelayIDs(t testing.TB) []string {
	t.Helper()
	return roost.Relayed(m.Families(t), m.Machine.Family)
}

// RelayID is the id of the controller the machine's family relays: the one key of its relays, or "" for a family that
// relays none.
func (m *M) RelayID(t testing.TB) string {
	t.Helper()
	ids := m.RelayIDs(t)
	if len(ids) > 1 {
		t.Fatalf("machine %s: the family relays %d controllers, want at most one", m.Name, len(ids))
	}
	return strings.Join(ids, "")
}

// Skew is how far behind the machine the Date of style runs: the machine's own, unless its family gives the relay of the
// controller id one as a placeholder it makes no claim with, which is what a node serves.
func (m *M) Skew(t *testing.T, style, id string) time.Duration {
	t.Helper()
	var own time.Duration
	if s := m.Machine.Styles[style].Skew; s != nil {
		own = time.Duration(s.Behind)
	}
	return skew(own, m.Families(t).Defaults[m.Machine.Family].Relays[id].Skew)
}

// skew is the family's value where it is a placeholder, and the machine's own otherwise.
func skew(own time.Duration, given profile.Value[time.Duration]) time.Duration {
	if given.From == profile.Provisional {
		return given.V
	}
	return own
}

// Running is the path and pointer where the platform has a component's firmware image read as the one it runs.
func Running(t testing.TB, pl *platform.Platform, component, firmware string) (path, pointer string) {
	t.Helper()
	for _, set := range pl.Sets {
		for _, row := range set.Stated {
			if row.Source == component+"."+firmware+".active" {
				path, pointer, _ = strings.Cut(row.At, "#")
				return path, pointer
			}
		}
	}
	t.Fatalf("the platform's stated rows read no running %s.%s", component, firmware)
	return "", ""
}

// LegacyEntries are the resources of the machine file, by path, with the pointer of the array entry in each that gives
// the sensor's number, which the family says a sensor gives at its alias pointer: the entries that number joins.
func (m *M) LegacyEntries(t *testing.T, sensor string) map[string]string {
	t.Helper()
	at := m.Families(t).Rules[m.Machine.Family].Aliases.SensorNumber
	number := ""
	if at != "" {
		number = m.Declared(t, sensor, at)
	}
	out := map[string]string{}
	if number == "" {
		return out
	}
	var walk func(path, pointer string, v any)
	walk = func(path, pointer string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				walk(path, pointer+"/"+k, e)
			}
		case []any:
			for i, e := range v {
				entry := fmt.Sprintf("%s/%d", pointer, i)
				given := any(nil)
				if o, ok := e.(map[string]any); ok {
					given = o["SensorNumber"] // the DMTF's legacy member
				}
				if text, _ := json.Marshal(given); given != nil && string(text) == number {
					out[path] = entry
				}
				walk(path, entry, e)
			}
		}
	}
	for _, r := range m.Expanded(t).Resources {
		var body any
		if r.Path == sensor || json.Unmarshal([]byte(m.Declared(t, r.Path, "")), &body) != nil {
			continue
		}
		walk(r.Path, "", body)
	}
	return out
}

// Unreached are the paths of the machine's resources, in file order, that capture's crawl never fetches: a resource
// that no seed reaches through links the crawl follows, a session's record aside. A case that holds a capture to the
// machine leaves them out.
func (m *M) Unreached(t testing.TB) []string {
	t.Helper()
	recs, _, err := fixtures.TreeRecords(m.Tree(t), fixtures.Tree{Now: Crawled})
	if err != nil {
		t.Fatal(err)
	}
	fetched := map[string]bool{}
	for _, r := range recs {
		fetched[redfish.ParseRef(r.Path).Key] = true
	}
	var out []string
	for _, s := range m.Expanded(t).Resources {
		if !fetched[s.Path] && !redfish.SessionChild(s.Path, "/redfish/v1/SessionService/Sessions") {
			out = append(out, s.Path)
		}
	}
	return out
}
