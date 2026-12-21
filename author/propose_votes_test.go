// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/wire"
)

func TestFamilyAnswerParts(t *testing.T) {
	t.Run("T-ROOST-128", func(t *testing.T) {
		t.Run("a header redacted in some captures takes the form the others show only at the length redacted",
			func(t *testing.T) {
				answer := func(cache string) answerShape {
					return answerShape{status: 401, heads: headsOf([]wire.Header{{Name: "Cache-Control", Value: cache},
						{Name: "Date", Value: "yesterday"}}, 0)}
				}
				for _, c := range []struct {
					name    string
					caches  []string
					want    string
					settled bool
				}{
					{"redacted at the form's length", []string{"private", "<redacted:7>", "private"}, "private", true},
					{"redacted at another length", []string{"private", "<redacted:9>"}, "", false},
					{"the others differ", []string{"private", "no-cache", "<redacted:7>"}, "", false},
					{"redacted in every capture", []string{"<redacted:7>", "<redacted:7>"}, "", false},
				} {
					var as []answerShape
					for _, v := range c.caches {
						as = append(as, answer(v))
					}
					got, fa := resolved(as)
					for i, a := range got {
						if h := a.heads[0]; h.value != c.want || h.whole != c.settled || h.redacted != -1 {
							t.Errorf("%s: capture %d's header %+v, want %q, whole %v", c.name, i, h, c.want, c.settled)
						}
					}
					if len(fa.notes) != 1 || !strings.HasPrefix(fa.notes[0], "Cache-Control is redacted in 1 of") &&
						!strings.HasPrefix(fa.notes[0], "Cache-Control is redacted in 2 of 2") ||
						strings.Contains(fa.notes[0], "which is proposed") != c.settled {
						t.Errorf("%s: judgements %v, want the redaction counted, said settled %v", c.name, fa.notes, c.settled)
					}
				}
				if got, fa := resolved([]answerShape{answer("private"), answer("no-cache")}); len(fa.notes) != 0 ||
					got[0].heads[0].value != "private" || got[1].heads[0].value != "no-cache" {
					t.Errorf("headers with no redaction: %+v, %v, want them as they are", got, fa.notes)
				}
			})
		t.Run("the default is the form most images show; of several as many, the one that sends no header twice",
			func(t *testing.T) {
				for _, c := range []struct {
					name    string
					votes   map[string]int
					repeats map[string]bool
					want    string
				}{
					{"most images", map[string]int{"a": 2, "b": 1}, map[string]bool{"a": true}, "a"},
					{"a tie, one repeating", map[string]int{"a": 1, "b": 1}, map[string]bool{"a": true}, "b"},
					{"a tie, none repeating", map[string]int{"a": 1, "b": 1}, nil, ""},
					{"a tie, both repeating", map[string]int{"a": 1, "b": 1}, map[string]bool{"a": true, "b": true}, ""},
					{"a tie of three, two repeating", map[string]int{"a": 1, "b": 1, "c": 1},
						map[string]bool{"a": true, "b": true}, "c"},
					{"none", nil, nil, ""},
				} {
					got, why := defaultOf(c.votes, c.repeats, "the answer")
					if got != c.want || (why == "") != (c.want != "") {
						t.Errorf("%s: %q, %q, want %q", c.name, got, why, c.want)
					}
				}
			})
	})
}
