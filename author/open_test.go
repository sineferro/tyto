// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/sanitize"
	"github.com/sineferro/tyto/author/authortest"
)

// verifiedWith records the waivers file each capture's report is verified with, none as "", by capture directory name.
func verifiedWith(t *testing.T) map[string]string {
	t.Helper()
	got := map[string]string{}
	was := verifyReport
	t.Cleanup(func() { verifyReport = was })
	verifyReport = func(o sanitize.Output) error {
		got[filepath.Base(o.In)] = o.Waivers
		return nil
	}
	return got
}

func TestRoostWaivers(t *testing.T) {
	t.Run("T-ROOST-063", func(t *testing.T) {
		dir := authortest.Roost(t, "plain", "cap")
		authortest.Capture(t, dir, "plain", "two")
		own := filepath.Join(dir, "waivers", "cap.jsonl")
		if err := os.MkdirAll(filepath.Dir(own), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(own, []byte("\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		given := filepath.Join(t.TempDir(), "given.jsonl")
		if err := os.WriteFile(given, []byte("\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Run("each capture is verified with the waivers the roost holds for it, none where none", func(t *testing.T) {
			got := verifiedWith(t)
			if _, err := Find(Request{Roost: dir}); err != nil {
				t.Fatalf("Find = %v", err)
			}
			if got["cap"] != own || got["two"] != "" || len(got) != 2 {
				t.Errorf("verified with %v, want cap with %s and two with none", got, own)
			}
		})
		t.Run("a scaffold reads the capture's waivers as gaps does", func(t *testing.T) {
			got := verifiedWith(t)
			if _, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			if got["cap"] != own {
				t.Errorf("verified with %v, want %s", got, own)
			}
		})
		t.Run("waivers given are taken in place of the roost's", func(t *testing.T) {
			got := verifiedWith(t)
			if _, err := Find(Request{Roost: dir, Capture: "cap", Waivers: given}); err != nil {
				t.Fatalf("Find = %v", err)
			}
			if got["cap"] != given {
				t.Errorf("verified with %v, want %s", got, given)
			}
		})
		t.Run("a roost's waivers that are no regular file are refused", func(t *testing.T) {
			for _, place := range []func(string) error{
				func(at string) error { return os.Symlink(given, at) },
				func(at string) error { return os.Mkdir(at, 0o750) },
			} {
				verifiedWith(t)
				at := filepath.Join(dir, "waivers", "two.jsonl")
				if err := place(at); err != nil {
					t.Fatal(err)
				}
				if _, err := Find(Request{Roost: dir, Capture: "two"}); !errors.Is(err, ErrLists) {
					t.Errorf("Find = %v, want %v", err, ErrLists)
				}
				if err := os.Remove(at); err != nil {
					t.Fatal(err)
				}
			}
		})
	})
}

// A run verifies each capture it reads once, whether it is proposed for or read beside one for its relays' names.
func TestVerifiedOnce(t *testing.T) {
	dir := authortest.Roost(t, "relay", "cap")
	authortest.Capture(t, dir, "relay", "other")
	authortest.Capture(t, dir, "plain", "zeta")
	family := filepath.Join(dir, "families/relayed.yaml")
	data, err := os.ReadFile(family)
	if err != nil {
		t.Fatal(err)
	}
	uncut := strings.Replace(string(data), "^SAT-(?P<version>L[0-9]", "^SAT-(?P<version>X[0-9]", 1)
	if uncut == string(data) {
		t.Fatal("the family has no relay pattern to make uncut")
	}
	if err := os.WriteFile(family, []byte(uncut), 0o600); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	was := verifyReport
	t.Cleanup(func() { verifyReport = was })
	verifyReport = func(o sanitize.Output) error {
		got[filepath.Base(o.In)]++
		return was(o)
	}
	for _, c := range []struct {
		capture string
		want    map[string]int
	}{
		{"", map[string]int{"cap": 1, "other": 1, "zeta": 1}},
		{"cap", map[string]int{"cap": 1, "other": 1, "zeta": 1}},
	} {
		clear(got)
		all, err := Propose(Request{Roost: dir, Capture: c.capture})
		if err != nil || !strings.Contains(all[0].Text(), "/key/relays/satellite/pattern") {
			t.Fatalf("Propose = %+v, %v, want the relay's pattern proposed", all, err)
		}
		if !maps.Equal(got, c.want) {
			t.Errorf("Propose of %q verified %v, want %v", c.capture, got, c.want)
		}
	}
}

func TestSetsRead(t *testing.T) {
	t.Run("T-ROOST-024", func(t *testing.T) {
		dir := authortest.Roost(t, "plain", "cap")
		write(t, dir, "platforms/x/controllers/bmc/L1.yaml", "apiVersion: tyto/v1\nkind: ControllerSet\nbogus: [\n")
		if _, err := Find(Request{Roost: dir, Capture: "cap"}); !errors.Is(err, ErrSets) {
			t.Errorf("Find with a set that does not read = %v, want %v", err, ErrSets)
		}
	})
	t.Run("T-ROOST-025", func(t *testing.T) {
		for _, c := range []struct {
			name string
			err  error
			want error
		}{
			{"a verify finding", &exit.Error{Kind: exit.Findings}, ErrFinding},
			{"a verify that cannot read its input", &exit.Error{Kind: exit.Usage}, ErrReport},
			{"a verify that fails itself", &exit.Error{Kind: exit.Internal}, ErrVerify},
			{"an error that is none of the sanitizer's", errors.New("x"), ErrVerify},
		} {
			t.Run(c.name, func(t *testing.T) {
				if got := verdict(c.err); got != c.want {
					t.Errorf("verdict = %v, want %v", got, c.want)
				}
			})
		}
		if verdict(nil) != nil {
			t.Error("a verify that passes is refused")
		}
	})
}
