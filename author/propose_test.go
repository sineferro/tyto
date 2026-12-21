// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/wire"
)

func TestFamilyReadParts(t *testing.T) {
	t.Run("T-ROOST-129", func(t *testing.T) {
		// stated is the node of a value Base.1.4. a family states from the source given.
		stated := func(t *testing.T, from string) *yaml.Node {
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte("{value: Base.1.4., from: "+from+"}"), &doc); err != nil {
				t.Fatal(err)
			}
			return doc.Content[0]
		}
		t.Run("a stated guess is proposed again, and never a value stated surely",
			func(t *testing.T) {
				for _, c := range []struct {
					name, from, value string
					at, want          string
				}{
					{"a guess the captures show", "provisional", "Base.1.4.", "/p/from", "capture"},
					{"a guess the captures do not show", "emulated", "Base.1.5.", "/p", "Base.1.5."},
					{"a value stated from a capture", "capture", "Base.1.5.", "/p", ""},
					{"a value stated by hand", "manual", "Base.1.5.", "/p", ""},
				} {
					got := restated(Fragment{At: "/p", Value: valued(c.value)}, stated(t, c.from))
					v, _ := got.Value.(Map)
					switch {
					case c.want == "" && (got.Value != nil || len(got.Judgements) != 1 ||
						!strings.HasSuffix(got.Judgements[0], "settle it by hand")):
						t.Errorf("%s: %+v, want it judged and not proposed", c.name, got)
					case c.want == "capture" && (got.At != c.at || got.Value != "capture" || !got.Replace):
						t.Errorf("%s: %+v, want its from replaced", c.name, got)
					case c.want == "Base.1.5." && (got.At != c.at || len(v) != 2 || v[0].Val != c.want || !got.Replace):
						t.Errorf("%s: %+v, want the value replaced whole", c.name, got)
					}
				}
			})
		t.Run("a value and its from are one place to the captures of a run", func(t *testing.T) {
			flip := restated(Fragment{File: "families/f.yaml", At: "/p", Value: valued("Base.1.4.")},
				stated(t, "provisional"))
			whole := restated(Fragment{File: "families/f.yaml", At: "/p", Value: valued("Base.1.5.")},
				stated(t, "provisional"))
			for _, c := range []struct {
				name          string
				first, second Fragment
				want          string
			}{
				{"a from, then the value", flip, whole, "another capture of the run proposes another value"},
				{"the value, then a from", whole, flip, "another capture of the run proposes another value"},
				{"a from twice", flip, flip, "another capture of the run proposes it:"},
			} {
				p := &proposer{reads: &reads{}}
				first, second := c.first, c.second
				p.once(&first)
				p.record(first)
				p.once(&second)
				if first.Value == nil || second.Value != nil || len(second.Judgements) != 2 ||
					!strings.HasPrefix(second.Judgements[1], c.want) {
					t.Errorf("%s: %+v then %+v, want the second judged %q", c.name, first, second, c.want)
				}
			}
		})
		t.Run("an id of no registry agrees with no other, so it is in no envelope, and keeps its body's ids",
			func(t *testing.T) {
				for _, b := range []errBody{{code: "?", ids: []string{"?"}},
					{code: "Base.1.4.0.GeneralError", ids: []string{"?"}}, {code: "?", ids: []string{"Base.1.4.GeneralError"}}} {
					if v, _, needs := envelopeOver([]errBody{b}); v != nil || len(needs) != 1 {
						t.Errorf("%+v: envelope %v, want none", b, v)
					}
				}
				one := errBody{code: "Base.1.4.0.InternalError", ids: []string{"Base.1.4.InternalError"}}
				if v, _, _ := envelopeOver([]errBody{one}); v == nil {
					t.Error("a code and id of one message proposed no envelope, so the test shows nothing")
				}
				ids, other := ownRegistry([]errBody{{code: "?", ids: []string{"Base.1.4.A", "Lead.1.0.B"}}})
				if len(ids) != 2 || other != 0 {
					t.Errorf("ids %v, %d left out; want both kept under a code of no registry", ids, other)
				}
			})
		t.Run("a body with no form is a form of its own, never an empty body's", func(t *testing.T) {
			answer := func(body string) string {
				return answerShapeOf(importer.Resource{Status: 401, Body: []byte(body),
					Headers: []importer.Header{{Name: "Content-Type", Value: "text/html"}}}).key()
			}
			if answer("") == answer("<html>no</html>") || answer("<html>no</html>") != answer("<html>other</html>") {
				t.Error("an empty body and one with no form share a key, or two with no form do not")
			}
		})
		t.Run("an image whose name is no token is judged, and one that is gets a new entry", func(t *testing.T) {
			const family = "families/f.yaml"
			p := &proposer{family: family, docs: map[string]*yaml.Node{family: nil}}
			for _, c := range []struct {
				img   importer.Image
				entry bool
			}{
				{importer.Image{Line: "ALPHA", Channel: "STD", Version: "L3"}, true},
				{importer.Image{Line: "ALPHA", Channel: "STD", Version: "L3 lab"}, false},
				{importer.Image{Line: "ALPHA/lab", Version: "L3"}, false},
			} {
				f := p.imageAt(Gap{Class: AnswerForm, Count: 1}, c.img, []Member{{"errors/code", valued("x")}}, nil)[0]
				if (f.Value != nil) != c.entry || f.At != "/images" || !c.entry && len(f.Judgements) != 1 {
					t.Errorf("%+v: %+v, want an entry %v", c.img, f, c.entry)
				}
			}
		})
		t.Run("an answer's heads and a body's ids are held to a bound", func(t *testing.T) {
			var hs []importer.Header
			var infos []string
			for i := range maxHead + 2 {
				hs = append(hs, importer.Header{Name: fmt.Sprintf("X-H%d", i), Value: "1"})
				infos = append(infos, `{"MessageId":"Base.1.4.A"}`)
			}
			a := answerShapeOf(importer.Resource{Status: 401, Headers: hs})
			if len(a.heads) != maxHead || !slices.ContainsFunc(a.notes, func(n string) bool {
				return strings.HasPrefix(n, fmt.Sprintf("the answer has over %d headers", maxHead))
			}) {
				t.Errorf("%d heads, judgements %v; want %d, the cut judged", len(a.heads), a.notes, maxHead)
			}
			b, _ := errBodyOf(importer.Resource{Body: []byte(`{"error":{"code":"Base.1.4.0.A","@Message.ExtendedInfo":[` +
				strings.Join(infos, ",") + `]}}`)})
			if len(b.ids) != maxIDs {
				t.Errorf("%d ids kept, want %d", len(b.ids), maxIDs)
			}
		})
		t.Run("a header stated twice keeps each value in turn, and each header kept is named", func(t *testing.T) {
			hs := headsOf([]wire.Header{{Name: "X-A", Value: "lab"}, {Name: "X-A", Value: "lab"}, {Name: "Date", Value: "x"}}, 0)
			got, notes, _ := stating(hs, [][]string{{"X-A", "1"}, {"Date", "lab"}, {"X-A", "2"}}, false, 0)
			want := List{List{"X-A", "1"}, List{"X-A", "2"}, List{"Date", "lab"}}
			if fmt.Sprint(got) != fmt.Sprint(want) || !slices.Contains(notes,
				"no form tyto knows the shape of, so kept as the family states them: X-A, X-A, Date") {
				t.Errorf("stating = %v, %v; want %v, each kept named", got, notes, want)
			}
		})
	})
}
