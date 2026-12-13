// SPDX-License-Identifier: BSD-3-Clause

package rules_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/yamlread"
)

// partsOf is the values the set's parts collect from v, the member of a resource of type typ.
func partsOf(t *testing.T, s *rules.Set, typ, member, v string) []string {
	t.Helper()
	var out []string
	for _, o := range s.Parts(typ, member, v) {
		if o.Class != identity.Name || !o.Shaped {
			t.Errorf("a part collected %+v, want a name drawn in its own shape", o)
		}
		out = append(out, o.Value)
	}
	return out
}

func TestParts(t *testing.T) {
	const m = "MKRQ7X"
	suffix, token := `-([A-Z]{2}[0-9]{3})$`, `(?:^|[^A-Za-z0-9])([A-Z]{2}[0-9]{4})(?:[^A-Za-z0-9]|$)`
	file := fileHead + "parts:\n  - {type: Gadget, property: Label, pattern: '" + suffix + "'}\n" +
		"  - {type: Widget, pattern: '" + token + "'}\n"
	t.Run("T-SAN-271", func(t *testing.T) {
		for _, src := range []rules.Source{rules.Bundled, rules.Roost} {
			f, err := rules.Parse("acme", []byte(file), src)
			if err != nil {
				t.Fatalf("source %v: %v", src, err)
			}
			s := setOf(t, f)
			for _, c := range []struct {
				name, typ, member, v string
				want                 []string
			}{
				{"the group of a part of a type and a member", "Gadget", "Label", "G-1-AB123", []string{"AB123"}},
				{"a member without regard to case", "Gadget", "label", "G-1-AB123", []string{"AB123"}},
				{"a member the part does not name", "Gadget", "Name", "G-1-AB123", nil},
				{"a type the part does not name", "Gizmo", "Label", "G-1-AB123", nil},
				{"a type without regard to case is another type", "gadget", "Label", "G-1-AB123", nil},
				{"a value the pattern does not match", "Gadget", "Label", "G-1-AB1234", nil},
				{"a part with no member, in any member", "Widget", "Anything", "pkg-AB1234-v2", []string{"AB1234"}},
				{"a part with no member, in the whole value", "Widget", "", "AB1234", []string{"AB1234"}},
				{"every match of a value", "Widget", "x", "AB1234, CD5678", []string{"AB1234", "CD5678"}},
				{"a match inside a word", "Widget", "x", "xAB1234", nil},
			} {
				t.Run(c.name, func(t *testing.T) {
					if got := partsOf(t, s, c.typ, c.member, c.v); !slices.Equal(got, c.want) {
						t.Errorf("collected %q, want %q", got, c.want)
					}
				})
			}
		}
		t.Run("a group that matches nothing, or nothing of a byte, collects nothing", func(t *testing.T) {
			f := shipped(t, "acme", fileHead+"parts:\n  - {type: T, pattern: '(x)?y'}\n  - {type: T, pattern: 'a(x*)b'}\n")
			if got := partsOf(t, setOf(t, f), "T", "m", "y ab"); got != nil {
				t.Errorf("collected %q", got)
			}
		})
		t.Run("a part base also gives is reported, as a rule is, and one it does not is not", func(t *testing.T) {
			base, err := rules.Embedded("base")
			if err != nil {
				t.Fatal(err)
			}
			twin := shipped(t, "twin", fileHead+"parts:\n  - {type: ComputerSystem, property: model, "+
				"pattern: '-([A-Za-z]{2}[0-9]{3})$'}\n")
			if got := setOf(t, base, twin).Covered(); !slices.Equal(got, []string{"twin"}) {
				t.Errorf("covered %q, want the file that repeats a part of base", got)
			}
			other := shipped(t, "other", fileHead+
				"parts:\n  - {type: ComputerSystem, property: Model, pattern: '-([A-Z]{2}[0-9]{3})$'}\n"+
				"  - {type: Gadget, property: Model, pattern: '-([A-Za-z]{2}[0-9]{3})$'}\n")
			if got := setOf(t, base, other).Covered(); len(got) != 0 {
				t.Errorf("covered %q, want none: no part of the file is base's", got)
			}
		})
		t.Run("a file's parts reach a set built of it with others", func(t *testing.T) {
			base, err := rules.Embedded("base")
			if err != nil {
				t.Fatal(err)
			}
			f := shipped(t, "acme", file)
			if got := partsOf(t, setOf(t, base, f), "Gadget", "Label", "G-1-AB123"); !slices.Equal(got, []string{"AB123"}) {
				t.Errorf("collected %q", got)
			}
			if got := partsOf(t, setOf(t, base), "Gadget", "Label", "G-1-AB123"); got != nil {
				t.Errorf("base alone collected %q", got)
			}
		})
		t.Run("a pattern compiling to 2000 instructions is read, one to over that is refused", func(t *testing.T) {
			// This compiles to exactly 2000 instructions, and the next to 2001.
			at := fileHead + "parts:\n  - {type: T, pattern: '(a{1000}b{996})'}\n"
			over := fileHead + "parts:\n  - {type: T, pattern: '(a{1000}b{997})'}\n"
			if _, err := rules.Parse("acme", []byte(at), rules.Bundled); err != nil {
				t.Errorf("a pattern of 2000 instructions: %v", err)
			}
			_, err := rules.Parse("acme", []byte(over), rules.Roost)
			wordsOf(t, err, rules.ErrBound, "acme", m)
		})
		t.Run("a token past byte 4096 and every match of a part are collected", func(t *testing.T) {
			s := setOf(t, shipped(t, "acme", fileHead+"parts:\n  - {type: T, pattern: '(x)$'}\n  - {type: U, pattern: '(x)'}\n"))
			if got := partsOf(t, s, "T", "m", strings.Repeat("y", 10000)+"x"); !slices.Equal(got, []string{"x"}) {
				t.Errorf("a token past byte 4096 collected %q", got)
			}
			if got := partsOf(t, s, "U", "m", strings.Repeat("x", 17)); len(got) != 17 {
				t.Errorf("collected %d matches of 17", len(got))
			}
			if got := partsOf(t, s, "T", "m", strings.Repeat("y", 10000)); got != nil {
				t.Errorf("a string with no token collected %q", got)
			}
		})
		many := func(n int) string {
			return fileHead + "parts:\n" + strings.Repeat("  - {type: T, pattern: '(x)'}\n", n)
		}
		for name, c := range map[string]struct {
			text string
			want error
		}{
			"no type":                 {fileHead + "parts:\n  - {pattern: '(x)'}\n", rules.ErrValue},
			"a type with a space":     {fileHead + "parts:\n  - {type: 'a b', pattern: '(x)'}\n", rules.ErrValue},
			"a type with a dash":      {fileHead + "parts:\n  - {type: a-b, pattern: '(x)'}\n", rules.ErrValue},
			"a property with a space": {fileHead + "parts:\n  - {type: T, property: 'a b', pattern: '(x)'}\n", rules.ErrValue},
			"no pattern":              {fileHead + "parts:\n  - {type: T}\n", rules.ErrPattern},
			"a pattern that is none":  {fileHead + "parts:\n  - {type: T, pattern: '(' }\n", rules.ErrPattern},
			"no group":                {fileHead + "parts:\n  - {type: T, pattern: x}\n", rules.ErrPattern},
			"two groups":              {fileHead + "parts:\n  - {type: T, pattern: '(x)(y)'}\n", rules.ErrPattern},
			"a group that is not capturing counts for none": {fileHead + "parts:\n  - {type: T, pattern: '(?:x)'}\n",
				rules.ErrPattern},
			"a pattern too long": {fileHead + "parts:\n  - {type: T, pattern: '(" + strings.Repeat("x", 511) + ")'}\n",
				rules.ErrBound},
			"65 parts":          {many(65), rules.ErrBound},
			"a field of a rule": {fileHead + "parts:\n  - {type: T, pattern: '(x)', class: name}\n", yamlread.ErrUnknownField},
		} {
			for _, src := range []rules.Source{rules.Bundled, rules.Roost} {
				t.Run(fmt.Sprintf("refused from source %d: %s", src, name), func(t *testing.T) {
					_, err := rules.Parse("acme", []byte(c.text), src)
					wordsOf(t, err, c.want, "acme", m)
				})
			}
		}
		t.Run("64 parts, and a pattern of 512 bytes, are read", func(t *testing.T) {
			long := fileHead + "parts:\n  - {type: T, pattern: '(" + strings.Repeat("x", 510) + ")'}\n"
			for _, text := range []string{many(64), long} {
				if _, err := rules.Parse("acme", []byte(text), rules.Bundled); err != nil {
					t.Errorf("read: %v", err)
				}
			}
		})
		t.Run("a refusal quotes neither the pattern nor the type", func(t *testing.T) {
			_, err := rules.Parse("acme", []byte(fileHead+"parts:\n  - {type: "+m+", pattern: '("+m+")('}\n"), rules.Bundled)
			wordsOf(t, err, rules.ErrPattern, "acme", m)
		})
	})
}

// A run with no roost file collects what the shipped base's parts find: the configuration suffix a system's model
// ends in, and the build token an image name holds.
func TestBaseParts(t *testing.T) {
	base, err := rules.Embedded("base")
	if err != nil {
		t.Fatal(err)
	}
	alone := setOf(t, base)
	other := setOf(t, base, shipped(t, "acme", props("{property: Gate, action: replace, class: name}")))
	const model, inventory = "ComputerSystem", "SoftwareInventory"
	t.Run("T-SAN-272", func(t *testing.T) {
		for _, c := range []struct {
			name, typ, member, v string
			want                 []string
		}{
			{"a model's suffix", model, "Model", "RVM-K7Q-LB-QX123", []string{"QX123"}},
			{"a model's suffix in lower case letters", model, "Model", "rvm-k7q-lb-qx123", []string{"qx123"}},
			{"a model with no suffix", model, "Model", "RVM-K7Q-LB", nil},
			{"a model whose last part is not two letters and three digits", model, "Model", "RVM-K7Q-L123", nil},
			{"a model whose suffix is longer", model, "Model", "RVM-QX1234", nil},
			{"a model whose suffix is not at its end", model, "Model", "RVM-QX123 ", nil},
			{"a model whose suffix has no dash", model, "Model", "RVMQX123", nil},
			{"the member without regard to case", model, "model", "RVM-QX123", []string{"QX123"}},
			{"a member that is not the model", model, "PartNumber", "RVM-QX123", nil},
			{"a model of another type", "Chassis", "Model", "RVM-QX123", nil},
			{"a model of a type in another case", "computersystem", "Model", "RVM-QX123", nil},
			{"an image name's token", inventory, "ImageName", "bios-rvx99-QA12345B67-v2.4a.pkg", []string{"QA12345B67"}},
			{"a token in any member", inventory, "Description", "built QA12345B67", []string{"QA12345B67"}},
			{"a token whole", inventory, "ImageName", "QA12345B67", []string{"QA12345B67"}},
			{"two tokens with two bytes between", inventory, "ImageName", "QA12345B67, CD98765E43",
				[]string{"QA12345B67", "CD98765E43"}},
			{"two tokens that share their one separator", inventory, "ImageName", "QA12345B67-CD98765E43",
				[]string{"QA12345B67"}},
			{"an image name with no token", inventory, "ImageName", "bmc-rvq77-v1.2.3.pkg", nil},
			{"a token inside a word", inventory, "ImageName", "xQA12345B67", nil},
			{"a token followed by a word byte", inventory, "ImageName", "QA12345B67x", nil},
			{"a token of another shape", inventory, "ImageName", "QA12345B6", nil},
			{"a token of another type", "Chassis", "ImageName", "QA12345B67", nil},
		} {
			t.Run(c.name, func(t *testing.T) {
				for _, s := range []*rules.Set{alone, other} {
					if got := partsOf(t, s, c.typ, c.member, c.v); !slices.Equal(got, c.want) {
						t.Errorf("collected %q, want %q", got, c.want)
					}
				}
			})
		}
	})
}
