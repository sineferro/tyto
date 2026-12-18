// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"flag"
	"reflect"
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/dev/tagdump"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform"
)

var update = flag.Bool("update", false, "rewrite testdata/roost-schema.txt")

const schemaGolden = "testdata/roost-schema.txt"

func schemaRoots() []tagdump.Root {
	return []tagdump.Root{
		{File: "roost.yaml", Kind: "Roost", Reader: "yaml", Type: reflect.TypeFor[platform.Header]()},
		{File: "machines/*.yaml", Kind: "Machine", Reader: "yaml", Type: reflect.TypeFor[Oracle]()},
		{File: "scenarios/*.yaml", Kind: "Scenario", Reader: "yaml", Type: reflect.TypeFor[Scenario]()},
		{File: "tools/*.yaml", Kind: "Tool", Reader: "yaml", Type: reflect.TypeFor[Tool]()},
		{File: "sanitizer/*.yaml", Kind: "SanitizerRules", Reader: "yaml", Type: reflect.TypeFor[rules.RoostFile]()},
	}
}

func schemaLayout() tagdump.Layout {
	var classRows []string
	for _, c := range identity.Classes() {
		classRows = append(classRows, string(c))
	}
	rulable := slices.DeleteFunc(slices.Clone(classRows), func(c string) bool {
		return c == string(identity.Freetext) || c == string(identity.Timestamp)
	})
	return tagdump.Layout{
		Roots: schemaRoots(),
		Custom: map[reflect.Type]string{
			reflect.TypeFor[Doc]():         "any JSON value, as YAML writes it",
			reflect.TypeFor[Login]():       "admin | {user, password}",
			reflect.TypeFor[IPMILogin]():   "admin | {user, password}",
			reflect.TypeFor[Num]():         "a whole number from 0, in decimal digits or as 0x and hexadecimal ones",
			reflect.TypeFor[PathRef]():     "true | a path",
			reflect.TypeFor[Duration]():    "a Go duration in a string: 31s, 5m, 1h",
			reflect.TypeFor[HeaderValue](): "a string, or null for a header that is absent",
			reflect.TypeFor[Param]():       "a JSON scalar | a list of strings",
			reflect.TypeFor[Expect]():      "the name of one of the scenario's checks | the mapping of its keys",
			reflect.TypeFor[Test](): "a scalar | {source: a row name} | one member of {not, oneOf, has, same, equal}, " +
				"and a mask beside it for the bytes of an ipmi command",
		},
		Nodes: map[string]string{
			"roost.HostOff.edits.value": "free YAML, carried as data",
			"roost.Resource.body":       "free YAML, carried as data",
		},
		Words: map[string][]string{
			"every file apiVersion":             {yamlread.APIVersion},
			"SanitizerRules action":             {string(rules.ActionReplace)},
			"SanitizerRules class":              rulable,
			"Machine identity[].class":          classRows,
			"Machine styles.*.encoding":         encodings,
			"Scenario roles reserved":           reservedRoles,
			"Scenario needs":                    slices.Concat(Features, platform.CapabilityNames()),
			"Scenario request method":           methods,
			"Scenario expect outcome":           outcomes,
			"Scenario client auth":              auths,
			"Scenario expect exit":              {"0", "nonzero", "1 to 255"},
			"Scenario save header":              headers,
			"Scenario ipmi level":               privileges,
			"Scenario ipmi expect login":        {"refused"},
			"Scenario redfishtool args options": options,
			"Scenario expect.at operators":      testOps,
			"Tool output":                       outputs,
			"Tool run auth":                     auths,
		},
	}
}

func TestRoostSchema(t *testing.T) {
	out, err := tagdump.Dump(schemaLayout())
	if err != nil {
		t.Fatal(err)
	}
	if err := tagdump.Golden(schemaGolden, out, *update); err != nil {
		t.Error(err)
	}
}

func TestSchemaKinds(t *testing.T) {
	var want []string
	for _, r := range schemaRoots() {
		// The rule files are decoded, and their kind checked, by the rules package.
		if r.Kind != "SanitizerRules" {
			want = append(want, r.Kind)
		}
	}
	slices.Sort(want)
	got, err := tagdump.KindsIn(".")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the code decodes the kinds %v, the roots hold %v", got, want)
	}
	if len(got) != 4 {
		t.Errorf("%d kinds found, want the 4 of the roost", len(got))
	}
}
