// SPDX-License-Identifier: BSD-3-Clause

package rules_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/rules"
)

// FuzzRuleFile holds a rule file read as a roost's to be refused, or to be a set that walks every body without a
// panic, whose every rule has a known action and a class exactly when it replaces, and that takes nothing from base
// but the Identify hits it gives alone: no Keep or Plain hit appears that base alone lacked.
func FuzzRuleFile(f *testing.F) {
	for _, s := range []string{everything, vendorFile, props("{property: Model, action: replace, class: serial}"),
		props("{property: Gate, action: replace, class: name}", "{property: Value, action: replace, class: ip}"),
		props("{property: A, action: replace, class: secret, suffix: true}") + "credentialHeaders: [X-Acme]\n",
		props("{property: SerialNumber, action: replace, class: name}"), props("{property: Description, action: keep}"),
		props("{property: Acme, action: replace, class: mac}"),
		fileHead + "parts:\n  - {type: ComputerSystem, property: Model, pattern: '-([A-Za-z]{2}[0-9]{3})$'}\n" +
			"  - {type: SoftwareInventory, pattern: '(?:^|[^A-Za-z0-9])([A-Za-z]{2}[0-9]{5})(?:[^A-Za-z0-9]|$)'}\n",
		fileHead + "parts:\n  - {type: T, pattern: '(x*)'}\n  - {type: T, pattern: '(x)(y)'}\n",
		`{"rules": 1, "name": "v", "version": 1, "properties": []}`} {
		f.Add([]byte(s))
	}
	data, err := os.ReadFile("testdata/base_bodies.txt")
	if err != nil {
		f.Fatal(err)
	}
	bodies := append(strings.Split(strings.TrimSpace(string(data)), "\n"),
		`{"Model": "RvModel-9000", "Description": "d", "Gateway": {"Value": "192.0.2.1"}, "Gate": {"Value": "x"}}`,
		`{"Oem": {"Acme": {"Password": "abc", "Token": "rvtoken-0001", "HostName": "rvhost.example.test"}}}`)
	base, err := rules.Embedded("base")
	if err != nil {
		f.Fatal(err)
	}
	alone, err := rules.New(base)
	if err != nil {
		f.Fatal(err)
	}
	seen := func(s *rules.Set) (identified, other map[string]bool) {
		identified, other = map[string]bool{}, map[string]bool{}
		for i, b := range bodies {
			if _, err := s.Scan([]byte(b), true, func(h rules.Hit) {
				key := fmt.Sprintf("%d %d %d %s %q", i, h.Kind, h.Offset, h.Original.Class, h.Original.Value)
				if h.Kind == rules.Identify {
					identified[key] = true
				} else if h.Kind != rules.Review {
					other[key] = true
				}
			}, nil); err != nil {
				f.Fatalf("a body is refused: %v", err)
			}
		}
		return identified, other
	}
	aloneIdentified, aloneOther := seen(alone)
	f.Fuzz(func(t *testing.T, text []byte) {
		if sf, err := rules.Parse("fz", text, rules.Bundled); err == nil {
			for _, r := range sf.Properties {
				known := slices.Contains([]rules.Action{rules.ActionReplace, rules.ActionKeep, rules.ActionReview,
					rules.ActionVocabulary}, r.Action)
				if !known || (r.Action == rules.ActionReplace) != (r.Class != "") {
					t.Fatalf("a shipped file holds the rule %+v", r)
				}
			}
		}
		file, err := rules.Parse("fz", text, rules.Roost)
		if err != nil {
			return
		}
		for _, r := range file.Properties {
			if r.Action != rules.ActionReplace || r.Class == "" || r.Prefix != "" || r.Members != nil {
				t.Fatalf("a roost file holds the rule %+v", r)
			}
		}
		set, err := rules.New(base, file)
		if err != nil {
			return
		}
		for _, v := range []string{"RV-QX123", "bios-QA12345B67-v1", "xx", string(text)} {
			for _, typ := range []string{"ComputerSystem", "SoftwareInventory", "T"} {
				got := set.Parts(typ, "Model", v)
				for _, o := range alone.Parts(typ, "Model", v) {
					if !slices.Contains(got, o) {
						t.Fatalf("a part base alone gives is lost: %q", o.Value)
					}
				}
				for _, o := range got {
					if o.Class != "name" || o.Value == "" || !strings.Contains(v, o.Value) {
						t.Fatalf("a part collects %+v from %q", o, v)
					}
				}
			}
		}
		identified, other := seen(set)
		for k := range aloneIdentified {
			if !identified[k] {
				t.Fatalf("a hit base alone gives is lost: %s", k)
			}
		}
		for k := range other {
			if !aloneOther[k] {
				t.Fatalf("a hit appears that base alone lacks: %s", k)
			}
		}
	})
}
