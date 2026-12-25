// SPDX-License-Identifier: BSD-3-Clause

package scenario

import (
	"testing"

	"github.com/sineferro/roost/format/machinefile"
	"github.com/sineferro/roost/format/scenariofile"
)

// A text the check of a roost puts its parameters in is the text a run of the scenario puts them in, whatever kind each
// is, and a text with a name no parameter gives, or a list in it, is one the check does not resolve.
func TestSubstituteIsTheEngines(t *testing.T) {
	with := map[string]scenariofile.Param{"s": {Scalar: "abc"}, "n": {Scalar: machinefile.Number("1.50")}, "t": {Scalar: true},
		"f": {Scalar: false}, "z": {}, "l": {IsList: true, List: []string{"x"}}, "q": {Scalar: `a"b\c`}}
	for _, text := range []string{"{s}", "b{n}", "x-{t}-{f}-{z}", "{s}{s}", "plain", "{q}", "", "{n}{n}x"} {
		want, wantOK := (&play{with: with}).text(text)
		got, ok := scenariofile.Substitute(text, with)
		if got != want || ok != wantOK || !ok {
			t.Errorf("Substitute(%q) = %q, %v; a run puts in %q, %v", text, got, ok, want, wantOK)
		}
	}
	for _, text := range []string{"{missing}", "{s}{missing}", "{root}", "{$saved}", "{l}", "a{l}"} {
		if got, ok := scenariofile.Substitute(text, with); ok {
			t.Errorf("Substitute(%q) = %q, want it left unresolved", text, got)
		}
	}
}
