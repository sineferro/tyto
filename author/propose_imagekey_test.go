// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/sanitize"
)

func TestImageMember(t *testing.T) {
	t.Run("T-ROOST-135", func(t *testing.T) {
		const inventory, managers = "/redfish/v1/UpdateService/FirmwareInventory/", "/redfish/v1/Managers/"
		version := func(id, text string) imageText { return imageText{inventory + id, "/Version", text, false} }
		related := func(id, text string) imageText { return imageText{inventory + id, "/Version", text, true} }
		manager := func(id, text string) imageText { return imageText{managers + id, "/FirmwareVersion", text, false} }
		for _, c := range []struct {
			name     string
			captures [][]imageText
			want     string // the members in the order they are tried, by id and text
			judged   string
			roles    map[string]string
		}{
			{"a dotted version at a stable id, the manager's, then the manager", [][]imageText{{version("BMC", "v4.1"),
				manager("1", "4.1")}}, "BMC v4.1; 1 4.1", "0 hold its version in their id, 0 give no dotted version, 0 are not",
				nil},
			{"a member of another version than the manager's", [][]imageText{{version("BMC-4.1.2", "4.1.2"),
				version("BIOS", "2.0.1"), manager("1", "4.1.2")}}, "1 4.1.2", "1 hold its version in their id, 0 give no " +
				"dotted version, 0 are not in every capture, 0 have an id that may be a unit's own and 1 neither", nil},
			{"a member of the manager's version in one capture alone", [][]imageText{{version("BIOS", "4.1"),
				manager("1", "4.2")}, {version("BIOS", "4.1"), manager("1", "4.1")}}, "1 4.2 4.1", "1 neither", nil},
			{"a member related to a manager, at another version", [][]imageText{{related("BMC", "9.1"), manager("1", "4.1")}},
				"BMC 9.1; 1 4.1", "0 neither", nil},
			{"a member related in one capture alone", [][]imageText{{related("BMC", "9.1"), manager("1", "4.1")},
				{version("BMC", "9.2"), manager("1", "4.2")}}, "1 4.1 4.2", "1 neither", nil},
			{"two members of the manager's version", [][]imageText{{version("BIOS", "4.1"), version("BMC", "4.1"),
				manager("1", "4.1")}}, "1 4.1", "2 neither", nil},
			{"two members of the manager's version, one related to it", [][]imageText{{version("BIOS", "4.1"),
				related("BMC", "4.1"), manager("1", "4.1")}}, "BMC 4.1; BIOS 4.1; 1 4.1", "0 neither", nil},
			{"two members of the version of a manager named by an id of the unit's own", [][]imageText{{version("BIOS", "4.1"),
				version("BMC", "4.1"), manager("SN123456", "4.1")}}, "BIOS 4.1; BMC 4.1", "2 neither", nil},
			{"members of no manager to hold them to", [][]imageText{{version("BIOS", "2.0"), version("BMC", "4.1")}},
				"BIOS 2.0; BMC 4.1", "2 neither", nil},
			{"a member of one of two managers' versions", [][]imageText{{version("BMC", "4.1"), manager("1", "4.1"),
				manager("2", "5.1")}}, "BMC 4.1", "1 neither", nil},
			{"an id that may be a unit's own", [][]imageText{{related("BMC-12345", "4.1"), manager("1", "4.1")}}, "1 4.1",
				"1 have an id that may be a unit's own", nil},
			{"an id that may be a unit's own, of a role of the family's", [][]imageText{{related("BMC-12345", "4.1")}},
				"BMC-12345 4.1", "0 have an id", map[string]string{"bmc": inventory + "BMC-12345"}},
			{"an id that holds a number the version ends", [][]imageText{{related("BMC-11.2", "1.2")}},
				"BMC-11.2 1.2", "0 hold", map[string]string{"bmc": inventory + "BMC-11.2"}},
			{"an id that holds a number the version starts", [][]imageText{{related("BMC-1.25", "1.2")}},
				"BMC-1.25 1.2", "0 hold", map[string]string{"bmc": inventory + "BMC-1.25"}},
			{"an id that holds its version beside more", [][]imageText{{related("fw-1-4.1.2-20250210", "4.1.2")}}, "", "1 hold",
				nil},
			{"an id that holds its version", [][]imageText{{version("BMC-4.1.2", "v4.1.2"), manager("1", "4.1.2")}},
				"1 4.1.2", "1 hold", nil},
			{"an id that holds its version by other marks", [][]imageText{{version("BMC_4_1_2", "4.1.2")}}, "", "1 hold", nil},
			{"a version with no dots", [][]imageText{{version("BMC", "L4"), version("BMC2", "4.1")}}, "BMC2 4.1", "1 give no",
				nil},
			{"a member one capture lacks", [][]imageText{{version("BMC", "4.1"), version("Spare", "4.1")},
				{version("BMC", "4.2")}}, "BMC 4.1 4.2", "1 are not in every", nil},
			{"a member one capture gives no version by", [][]imageText{{version("BMC", "4.1")}, {version("BMC", "L4")}},
				"", "1 give no", nil},
			{"two managers that each give a version", [][]imageText{{manager("1", "4.1"), manager("2", "4.1")}}, "", "", nil},
			{"two managers, one with a version", [][]imageText{{manager("1", "one"), manager("2", "4.1")}}, "2 4.1", "", nil},
			{"a manager of another id in another capture", [][]imageText{{manager("1", "4.1")}, {manager("2", "4.1")}}, "", "",
				nil},
			{"a manager one capture lacks", [][]imageText{{manager("1", "4.1")}, {}}, "", "", nil},
			{"a manager named by an id of the unit's own", [][]imageText{{manager("SN123456", "4.1")}}, "", "", nil},
			{"no capture", nil, "", "", nil},
		} {
			var caps []shapes
			for _, texts := range c.captures {
				caps = append(caps, shapes{images: texts})
			}
			ms, why := imageSources(caps, c.roles)
			var got []string
			for _, m := range ms {
				got = append(got, strings.Join(append([]string{m.path[strings.LastIndex(m.path, "/")+1:]}, m.texts...), " "))
			}
			if strings.Join(got, "; ") != c.want || !strings.Contains(why, c.judged) {
				t.Errorf("%s: %q, %q; want %q, judged %q", c.name, got, why, c.want, c.judged)
			}
		}
		t.Run("the key proposed is judged by what it was read off, and by the captures left out", func(t *testing.T) {
			dir := authortest.Roost(t, "levels", "cap")
			o, err := open(Request{Roost: dir, Capture: "cap"}, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer o.close()
			// The family as it is before it has a key.
			rules := o.table.Rules["levels"]
			rules.Key, rules.Roles = profile.KeyRule{}, nil
			o.table.Rules = map[string]profile.CaptureRules{"levels": rules}
			const said, left = "of 1 inventory members that could name the image in 1 captures", "1 captures of the roost do not"
			models := [2]string{"/redfish/v1/Systems/1", "/redfish/v1/Chassis/1"}
			for _, c := range []struct {
				name   string
				texts  []imageText
				models [2]string
				role   string // the path of the role proposed for the image, "" where the key is judged
				judged []string
			}{
				{"a member of the manager's version", []imageText{version("BMC", "4.1"), manager("1", "4.1")}, models,
					inventory + "BMC", []string{"the pattern takes the whole name", left}},
				{"two members related to a manager", []imageText{related("A", "4.1"), related("B", "4.2")}, models,
					inventory + "A", []string{"2 inventory members could name the image", "the pattern takes the whole", left}},
				{"a member nothing shows is the BMC's", []imageText{version("BIOS", "2.0")}, models, inventory + "BIOS",
					[]string{said, "the pattern takes the whole name", left}},
				{"the manager", []imageText{version("BIOS", "2.0"), manager("1", "4.1")}, models, managers + "1",
					[]string{said, "the pattern takes the whole name", left}},
				{"a name with a stamp of its build", []imageText{manager("1", "4.1.2-20250210")}, models, managers + "1",
					[]string{"of 0 inventory members", "the pattern cuts the dotted version in word 1", left}},
				{"no member", []imageText{version("BMC", "L4")}, models, "", []string{said, left}},
				{"no model", []imageText{version("BMC", "4.1"), manager("1", "4.1")}, [2]string{}, "",
					[]string{"no one system and chassis model", left}},
			} {
				var doc yaml.Node
				if err := yaml.Unmarshal([]byte("kind: Family\n"), &doc); err != nil {
					t.Fatal(err)
				}
				const family = "families/levels.yaml"
				p := &proposer{o: o, y: platform.Reader(), family: family, docs: map[string]*yaml.Node{family: &doc},
					reads: &reads{}, shapes: []shapes{{images: c.texts, models: c.models}}, left: 1}
				p.propose(Gap{Class: ImageKey, Count: 1, File: family, Pointer: "/key/image"})
				i := slices.IndexFunc(p.out, func(f Fragment) bool { return f.At == "/key/image" })
				if i < 0 || (p.out[i].Value != nil) != (c.role != "") || c.role != "" && !slices.ContainsFunc(p.out,
					func(f Fragment) bool { return strings.HasPrefix(f.At, "/roles/") && f.Value == c.role }) {
					t.Errorf("%s: %+v, want the key on %q", c.name, p.out, c.role)
					continue
				}
				js := p.out[i].Judgements
				if !slices.EqualFunc(js, c.judged, strings.Contains) || strings.Contains(strings.Join(js, " "), "level") ||
					strings.Contains(strings.Join(js, " "), "controller") {
					t.Errorf("%s: judged %q, want %q, in no words of a relay's", c.name, js, c.judged)
				}
			}
		})
		t.Run("a set none of whose captures is read over the family has its key judged", func(t *testing.T) {
			const set = "platforms/x/controllers/bmc/L1.yaml"
			p := &proposer{o: &opened{}, shapes: []shapes{}}
			key := func() Fragment {
				return p.setKey(Gap{Class: ImageKey, Count: 1}, set, imageMember{}, profile.ImageSource{})
			}
			if f := key(); f.Value != nil || len(f.Judgements) != 1 ||
				!strings.Contains(f.Judgements[0], "none gives its version") {
				t.Errorf("proposal %+v, want the key judged", f)
			}
			p.shapes = []shapes{{name: "cap"}}
			p.o.sets.lists = []capSet{{file: set, set: platform.ControllerSet{Captures: []platform.Capture{{Sanitized: "cap"}}}}}
			if f := key(); f.Value != nil || len(f.Judgements) != 1 || !strings.Contains(f.Judgements[0], "does not cut") {
				t.Errorf("proposal %+v of a capture whose image the rule does not cut, want the key judged", f)
			}
		})
		t.Run("a text longer than a key's pattern cuts names no image", func(t *testing.T) {
			was := verifyReport
			t.Cleanup(func() { verifyReport = was })
			verifyReport = func(sanitize.Env, map[string]string) error { return nil }
			at := managers + "Two"
			for n, want := range map[int]bool{255: true, 256: false} {
				name := strings.Repeat("v", n)
				body := `{"FirmwareVersion":"` + name + `"}`
				dir := authortest.Roost(t, "relay", "cap")
				grow(t, dir, "cap", at, body)
				o, err := open(Request{Roost: dir, Capture: "cap"}, false, nil)
				if err != nil {
					t.Fatal(err)
				}
				read := slices.ContainsFunc(imageTextsOf(o.store), func(x imageText) bool { return x.path == at })
				r, _ := o.store.Resource(at)
				_, member := memberText(o.store, string(r.Controller), at, "/FirmwareVersion")
				o.close()
				image := profile.ImageSource{Source: profile.Source{Role: "bmc", Pointer: "/FirmwareVersion", Pattern: ".*"}}
				rules := profile.CaptureRules{Roles: map[string]string{"bmc": at}, Key: profile.KeyRule{Image: image}}
				fw := firmwareOf(rules, []generate.Resource{{Path: at, Body: []byte(body)}}) != nil
				if read != want || member != want || fw != want {
					t.Errorf("a name of %d bytes: read as an image's %v, a relay's %v, the firmware %v; want %v", n, read,
						member, fw, want)
				}
			}
		})
		t.Run("a relay's manager names no image of the BMC's, nor does a body strict JSON refuses", func(t *testing.T) {
			was := verifyReport
			t.Cleanup(func() { verifyReport = was })
			verifyReport = func(sanitize.Env, map[string]string) error { return nil }
			image := inventory + "BMC#/Version"
			for body, want := range map[string][]string{
				`{"FirmwareVersion":"4.1"}`:                                {image, managers + "Two#/FirmwareVersion"},
				`{"FirmwareVersion":"4.1","Name":"first","Name":"second"}`: {image},
			} {
				dir := authortest.Roost(t, "relay", "cap")
				grow(t, dir, "cap", managers+"Two", body)
				o, err := open(Request{Roost: dir, Capture: "cap"}, false, nil)
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, x := range imageTextsOf(o.store) {
					got = append(got, x.path+"#"+x.pointer)
				}
				o.close()
				if !slices.Equal(got, want) {
					t.Errorf("%s: texts at %q, want %q", body, got, want)
				}
			}
		})
	})
}
