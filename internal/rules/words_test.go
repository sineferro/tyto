// SPDX-License-Identifier: BSD-3-Clause

package rules_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/yamlread"
)

func TestFixedWords(t *testing.T) {
	const m = "MKRQ7X"
	const head = "apiVersion: tyto/v1\nkind: SanitizerRules\nrevision: 1\n"
	t.Run("T-SAN-270", func(t *testing.T) {
		parse := map[string]struct {
			text string
			want error
		}{
			"unknown field": {props("{property: " + m + ", action: keep, " + m + ": " + m + "}"), yamlread.ErrUnknownField},
			"a version":     {"apiVersion: " + m + "\nkind: " + m + "\nrevision: 1\nproperties: []\n", yamlread.ErrVersion},
			"a kind":        {tweak("SanitizerRules", m), yamlread.ErrKind},
			"a key twice":   {head + m + ": " + m + "\n" + m + ": " + m + "\n", yamlread.ErrDuplicate},
			"an anchor":     {props("&" + m + " {property: " + m + ", action: keep}"), yamlread.ErrAnchor},
			"a tag":         {props("!" + m + " {property: " + m + ", action: keep}"), yamlread.ErrTag},
			"syntax":        {m + ": [" + m + "\n", yamlread.ErrSyntax},
			"a wrong type":  {tweak("revision: 1", "revision: "+m), yamlread.ErrType},
			"an action":     {props("{property: " + m + ", action: " + m + "}"), rules.ErrAction},
			"a class":       {props("{property: " + m + ", action: replace, class: " + m + "}"), rules.ErrClass},
			"an option":     {props("{property: " + m + ", action: replace, class: name, prefix: " + m + "}"), rules.ErrOption},
			"a value":       {props("{property: \"" + m + " " + m + "\", action: keep}"), rules.ErrValue},
			"a header":      {props(keepA) + "credentialHeaders: [\"" + m + " " + m + "\"]\n", rules.ErrValue},
			"a bound":       {props("{property: " + strings.Repeat(m, 30) + ", action: keep}"), rules.ErrBound},
		}
		for name, c := range parse {
			t.Run(name, func(t *testing.T) {
				_, err := rules.Parse("acme", []byte(c.text), rules.Bundled)
				wordsOf(t, err, c.want, "acme", m)
			})
		}
		t.Run("a roost file's refused action and field", func(t *testing.T) {
			_, err := rules.Parse("acme", []byte(props("{property: "+m+", action: keep}")), rules.Roost)
			wordsOf(t, err, rules.ErrAction, "acme", m)
			_, err = rules.Parse("acme", []byte(props("{property: "+m+", action: keep, members: ["+m+"]}")), rules.Roost)
			wordsOf(t, err, yamlread.ErrUnknownField, "acme", m)
		})
		t.Run("a name", func(t *testing.T) {
			_, err := rules.Parse(m, []byte(props(keepA)), rules.Bundled)
			wordsOf(t, err, rules.ErrName, "", m)
		})
		t.Run("a set", func(t *testing.T) {
			first := shipped(t, "first", props("{property: "+m+", action: replace, class: serial}"))
			dead := shipped(t, "acme", props("{property: "+m+", action: replace, class: name}"))
			_, err := rules.New(first, dead)
			wordsOf(t, err, rules.ErrDead, "acme", m)
			twice := shipped(t, "acme", props("{property: "+m+", action: keep}", "{property: "+m+", action: review}"))
			_, err = rules.New(twice)
			wordsOf(t, err, rules.ErrConflict, "acme", m)
		})
	})
}

// wordsOf holds err to be of kind want, to name the file and never to quote the marker.
func wordsOf(t *testing.T, err, want error, file, marker string) {
	t.Helper()
	switch {
	case !errors.Is(err, want):
		t.Errorf("error %v, want %v", err, want)
	case strings.Contains(err.Error(), marker):
		t.Errorf("the error quotes the content: %v", err)
	case file != "" && !strings.Contains(err.Error(), "file "+file+" "):
		t.Errorf("the error does not name the file: %v", err)
	}
}
