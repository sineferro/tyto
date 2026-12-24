// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/ingest/importer"
)

// The ids a family of the cases gives its resources: none of them is 1, or any id tyto knows.
const (
	selfSystem  = root + "/Systems/Self"
	selfChassis = root + "/Chassis/Self"
	selfImage   = root + "/UpdateService/FirmwareInventory/Active"
)

// ruled is the families table holding the one family f, whose file is body, over the DMTF baseline.
func ruled(t *testing.T, body string) profile.Table {
	t.Helper()
	table, err := profile.Families(fstest.MapFS{"f.yaml": &fstest.MapFile{Data: []byte(
		"apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n" + body), Mode: 0o644}})
	if err != nil {
		t.Fatalf("the family does not load: %v", err)
	}
	return table
}

const (
	neutralRoles = "roles: {sys: " + selfSystem + ", ch: " + selfChassis + ", img: " + selfImage + "}\n"
	neutralKey   = "key: {image: {role: img, pointer: /Version, pattern: '%s'}, model: {role: sys, pointer: /Model}, " +
		"board: {role: ch, pointer: /Model}}\n"
	threeParts = "^v-(?P<line>[a-z]+)-(?P<channel>[a-z]+)-(?P<version>[0-9]+)$"
	oneLevel   = "^v(?P<version>[0-9]+)$"
	marks      = "fingerprint: {controllers: {bmc: {etag: 16, charset: true, pragma: false}, " +
		string(relayCtl) + ": {etag: 4, charset: false, pragma: true}}}\n"
)

func keyRule(pattern string) string { return strings.Replace(neutralKey, "%s", pattern, 1) }

// unit is the neutral resources the key is read from, answered with the marks the family above names for the BMC.
func unit(image string) []rec {
	bmc := func(path, body string) rec {
		return rec{path, 200, []answerer.Header{{Name: "ETag", Value: `"0123456789abcdef"`},
			{Name: "Content-Type", Value: jsonCharset}}, body}
	}
	return []rec{bmc(selfSystem, `{"Model": "SYN-MODEL"}`), bmc(selfChassis, `{"Model": "SYN-BOARD"}`),
		bmc(selfImage, `{"Version": "`+image+`"}`)}
}

func TestFamilyKeyRule(t *testing.T) {
	t.Run("the family's roles name the resources its key is read from, and its pattern cuts the image into its parts",
		func(t *testing.T) {
			table := ruled(t, neutralRoles+marks+keyRule(threeParts))
			s, rep := imported(t, crawlOf(t, "", "f", unit("v-line-chan-12")...), importer.Options{Families: table})
			want := importer.Key{Model: "SYN-MODEL", Board: "SYN-BOARD", Line: "line", Channel: "chan", Version: "12"}
			if k, ok := s.Key(); !ok || k != want {
				t.Errorf("key %+v (derived %v), want %+v", k, ok, want)
			}
			if img, ok := s.Image(); !ok || img != (importer.Image{Line: "line", Channel: "chan", Version: "12"}) {
				t.Errorf("image %+v (%v), want its three parts", img, ok)
			}
			if len(rep.Warnings) != 0 || rep.Unknown != 0 {
				t.Errorf("warnings %v and %d unknown answers, want none: the family's marks tell the answers",
					rep.Warnings, rep.Unknown)
			}
		})
	t.Run("a family whose key names one part has that part and no other", func(t *testing.T) {
		table := ruled(t, neutralRoles+marks+keyRule(oneLevel))
		s, _ := imported(t, crawlOf(t, "", "f", unit("v7")...), importer.Options{Families: table})
		want := importer.Key{Model: "SYN-MODEL", Board: "SYN-BOARD", Version: "7"}
		if k, ok := s.Key(); !ok || k != want {
			t.Errorf("key %+v (derived %v), want the level alone: %+v", k, ok, want)
		}
	})
	t.Run("the roles are found where the family says, and not at the ids another family would use", func(t *testing.T) {
		table := ruled(t, neutralRoles+marks+keyRule(threeParts))
		elsewhere := []rec{native(root+"/Systems/1", `{"Model": "SYN-MODEL"}`),
			native(root+"/Chassis/1", `{"Model": "SYN-BOARD"}`), native(bmcPath, `{"Version": "v-line-chan-12"}`)}
		s, rep := imported(t, crawlOf(t, "", "f", elsewhere...), importer.Options{Families: table})
		if _, ok := s.Key(); ok || len(warnings(rep, importer.NoKey)) != 1 {
			t.Errorf("a key was derived (%v) from resources at ids the family does not name; warnings %v", ok, rep.Warnings)
		}
	})
	t.Run("a family with no key derives none, and tells no controller without marks", func(t *testing.T) {
		table := ruled(t, "")
		s, rep := imported(t, crawlOf(t, "", "f", unit("v-line-chan-12")...), importer.Options{Families: table})
		if k, ok := s.Key(); ok {
			t.Errorf("key %+v derived by a family with none", k)
		}
		if _, ok := s.Image(); ok || len(warnings(rep, importer.NoKey)) != 1 || rep.Unknown != 3 {
			t.Errorf("image found (%v), warnings %v, %d unknown answers; want none found, the no-key warning and three unknown",
				ok, rep.Warnings, rep.Unknown)
		}
	})
	t.Run("the family named is the one read, among those given", func(t *testing.T) {
		table := ruled(t, neutralRoles+marks+keyRule(threeParts))
		for family, keyed := range map[string]bool{"f": true, "dmtf": false, "absent": false, "": false} {
			s, _ := imported(t, crawlOf(t, "", "x", unit("v-line-chan-12")...), importer.Options{Family: family, Families: table})
			if _, ok := s.Key(); ok != keyed {
				t.Errorf("family %q: key derived %v, want %v", family, ok, keyed)
			}
		}
	})
	t.Run("a part in no token's shape is no image, and nor is a name of over 255 bytes", func(t *testing.T) {
		table := ruled(t, neutralRoles+marks+keyRule("^(?P<version>.*)$"))
		for name, image := range map[string]string{"a space": "has space", "a leading dash": "-lead",
			"65 bytes": strings.Repeat("a", 65), "empty": ""} {
			s, rep := imported(t, crawlOf(t, "", "f", unit(image)...), importer.Options{Families: table})
			if _, ok := s.Image(); ok || len(warnings(rep, importer.NoKey)) != 1 {
				t.Errorf("%s: an image was found (%v); warnings %v", name, ok, rep.Warnings)
			}
		}
		padded := ruled(t, neutralRoles+marks+keyRule(`^\.*(?P<version>[a-z]{1,64})$`))
		for name, c := range map[string]struct {
			image string
			found bool
		}{"64 bytes": {strings.Repeat("a", 64), true}, "255 bytes": {strings.Repeat(".", 191) + strings.Repeat("a", 64), true},
			"256 bytes": {strings.Repeat(".", 192) + strings.Repeat("a", 64), false}} {
			s, _ := imported(t, crawlOf(t, "", "f", unit(c.image)...), importer.Options{Families: padded})
			if img, ok := s.Image(); ok != c.found || ok && len(img.Version) != 64 {
				t.Errorf("%s: image %+v (%v), want found %v", name, img, ok, c.found)
			}
		}
	})
}

func TestFamilyKeyFormats(t *testing.T) {
	const names = "[A-Z][A-Za-z]+ [A-Z0-9]+( V[0-9]| Mk[0-9]+)?"
	patterned := func(model, board string) string {
		return neutralRoles + marks + "key: {image: {role: img, pointer: /Version, pattern: '" + threeParts +
			"'}, model: {role: sys, pointer: /Model, pattern: '" + model + "'}, board: {role: ch, pointer: /Model, pattern: '" +
			board + "'}}\n"
	}
	table := ruled(t, patterned(names, "[A-Za-z0-9 ]+"))
	for _, model := range []string{"AlphaUnit SYN100", "BetaSystem SYN200 V3", "GammaServer SYN300 Mk11", "DeltaRack A1"} {
		recs := unit("v-line-chan-12")
		recs[0].body = `{"Model": "` + model + `"}`
		recs[1].body = `{"Model": "Board 7"}`
		s, rep := imported(t, crawlOf(t, "", "f", recs...), importer.Options{Families: table})
		want := importer.Key{Model: model, Board: "Board 7", Line: "line", Channel: "chan", Version: "12"}
		if k, ok := s.Key(); !ok || k != want || len(warnings(rep, importer.NoKey)) != 0 {
			t.Errorf("%q: key %+v (derived %v), want %+v", model, k, ok, want)
		}
	}
	t.Run("a name its pattern does not match whole is no key, and nor is one past the safe shape", func(t *testing.T) {
		for _, model := range []string{"AlphaUnit SYN100 trailing words", "alphaUnit SYN100", "", strings.Repeat("A", 65)} {
			recs := unit("v-line-chan-12")
			recs[0].body = `{"Model": "` + model + `"}`
			s, rep := imported(t, crawlOf(t, "", "f", recs...), importer.Options{Families: table})
			if _, ok := s.Key(); ok || len(warnings(rep, importer.NoKey)) != 1 {
				t.Errorf("%q: a key was derived, or no warning given", model)
			}
		}
	})
	t.Run("a family with no pattern is held to the shapes tyto has", func(t *testing.T) {
		plain := ruled(t, neutralRoles+marks+keyRule(threeParts))
		recs := unit("v-line-chan-12")
		recs[0].body = `{"Model": "AlphaUnit SYN100"}`
		s, _ := imported(t, crawlOf(t, "", "f", recs...), importer.Options{Families: plain})
		if _, ok := s.Key(); ok {
			t.Error("a name of lower-case letters was a key with no family pattern")
		}
	})
}
