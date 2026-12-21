// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/machines"
)

// Which captures are read over a family does not hang on the capture named or the waivers the run was given: each is read
// as it verifies with its own, and one that cannot be is judged.
func TestFamilyVoters(t *testing.T) {
	t.Run("T-ROOST-130", func(t *testing.T) {
		dir := authortest.Empty(t)
		authortest.Probed(t, dir, "", "plain", "cap")
		authortest.Probed(t, dir, machines.Crafted(t, machines.Replace("machines/plain.yaml", "{code: Base.1.4.0.,",
			"{code: Base.1.5.0.,")), "plain", "two")
		given := filepath.Join(t.TempDir(), "given.jsonl")
		if err := os.WriteFile(given, []byte("\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		was := verifyReport
		t.Cleanup(func() { verifyReport = was })
		verifyReport = func(_ sanitize.Env, flags map[string]string) error {
			if filepath.Base(flags["in"]) == "two" && flags["waivers"] != given {
				return errors.New("a finding the roost's waivers do not waive")
			}
			return nil
		}
		code := func(t *testing.T, p Proposals) Fragment {
			t.Helper()
			i := slices.IndexFunc(p.Fragments, func(f Fragment) bool { return f.At == "/defaults/errors/code" })
			if i < 0 {
				t.Fatalf("%s: no code proposed in %+v", p.Capture, p.Fragments)
			}
			return p.Fragments[i]
		}
		run := func(t *testing.T, capture string) []Proposals {
			t.Helper()
			all, err := Propose(Request{Roost: dir, Capture: capture, Waivers: given})
			if err != nil {
				t.Fatalf("Propose of %q = %v", capture, err)
			}
			return all
		}
		want := code(t, run(t, "cap")[0])
		if want.Value == nil || !slices.ContainsFunc(want.Judgements, func(j string) bool {
			return strings.HasPrefix(j, "1 captures of the roost do not verify alone")
		}) {
			t.Fatalf("proposed %+v, want the code of the capture that verifies alone, the other judged", want)
		}
		got := code(t, run(t, "two")[0])
		if fmt.Sprint(got.Value) != fmt.Sprint(want.Value) || !slices.Equal(got.Judgements, want.Judgements) {
			t.Errorf("for two: %+v, want what is proposed for cap: %+v", got, want)
		}
		all := run(t, "")
		if got := code(t, all[0]); fmt.Sprint(got.Value) != fmt.Sprint(want.Value) {
			t.Errorf("over every capture, for cap: %+v, want %+v", got, want)
		}
		if got := code(t, all[1]); got.Value != nil || !slices.ContainsFunc(got.Judgements, func(j string) bool {
			return strings.HasPrefix(j, "another capture of the run proposes it:")
		}) {
			t.Errorf("over every capture, for two: %+v, want cap's value, proposed once", got)
		}
	})
}
