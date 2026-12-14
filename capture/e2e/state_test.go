// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/exit"
)

// stateResume is the case that needs the testhooks build: a run that recorded states killed, then resumed.
var stateResume func(*testing.T)

// States and the unit are recorded by a run or after it, and the ones a first run recorded are the capture's for good: a
// resume keeps them, and refuses a flag that names them.
func TestStates(t *testing.T) {
	t.Run("T-MODEL-315", func(t *testing.T) {
		t.Run("recorded by a run", statesRecorded)
		t.Run("a unit recorded by a run", unitRecorded)
		t.Run("recorded after the fact", tagACapture)
		t.Run("a unit recorded after the fact", tagAUnit)
		t.Run("kept on resume", func(t *testing.T) {
			if stateResume == nil {
				t.Skip("only a build with -tags testhooks can kill a run")
			}
			stateResume(t)
		})
	})
}

func statesRecorded(t *testing.T) {
	t.Run("states are recorded, in the order given", func(t *testing.T) {
		withCredentials(t)
		_, got := unreachable(t, "--state", "psu2-pulled,fan3-failed")
		if want := []string{"psu2-pulled", "fan3-failed"}; !reflect.DeepEqual(got.States, want) {
			t.Errorf("capture.json records states %v, want %v", got.States, want)
		}
	})
	t.Run("no flag gives no states member", func(t *testing.T) {
		withCredentials(t)
		out := filepath.Join(t.TempDir(), "out")
		if got := command(t, cliArgs(t, "https://"+refusingAddr(t), "plat", "--out", out)...); got.code != 3 {
			t.Fatalf("exit %d, want 3 (stderr %q)", got.code, got.stderr)
		}
		data, err := os.ReadFile(filepath.Join(out, "capture.json"))
		if err != nil || strings.Contains(string(data), `"states"`) {
			t.Errorf("capture.json (%v) holds a states member, want none", err)
		}
	})
	for _, bad := range []string{"Bad_Id", "psu2-pulled,,fan3", "a,a", "-a", "a-", "a--b", strings.Repeat("a", 65),
		"a,b,c,d,e,f,g,h,i"} {
		t.Run("a bad value is a usage error: "+bad, func(t *testing.T) {
			withCredentials(t)
			out := filepath.Join(t.TempDir(), "out")
			got := command(t, cliArgs(t, "https://"+refusingAddr(t), "plat", "--out", out, "--state", bad)...)
			if got.code != 2 || strings.Contains(got.stderr, bad) {
				t.Errorf("exit %d, stderr %q; want a usage error that does not quote the value", got.code, got.stderr)
			}
			if _, err := os.Stat(out); err == nil {
				t.Error("a refused run left an output")
			}
		})
	}
	t.Run("eight states of the longest ids are taken", func(t *testing.T) {
		withCredentials(t)
		var states []string
		for _, c := range "abcdefgh" {
			states = append(states, strings.Repeat(string(c), 64))
		}
		if _, got := unreachable(t, "--state", strings.Join(states, ",")); !reflect.DeepEqual(got.States, states) {
			t.Errorf("capture.json records %d states, want %d", len(got.States), len(states))
		}
	})
}

func unitRecorded(t *testing.T) {
	t.Run("the unit is recorded beside the states", func(t *testing.T) {
		withCredentials(t)
		_, got := unreachable(t, "--unit", "rack-4-slot-2", "--state", "psu2-pulled")
		if got.Unit != "rack-4-slot-2" || !reflect.DeepEqual(got.States, []string{"psu2-pulled"}) {
			t.Errorf("capture.json records unit %q and states %v, want rack-4-slot-2 and psu2-pulled", got.Unit, got.States)
		}
	})
	t.Run("no flag gives no unit member", func(t *testing.T) {
		withCredentials(t)
		out := filepath.Join(t.TempDir(), "out")
		if got := command(t, cliArgs(t, "https://"+refusingAddr(t), "plat", "--out", out, "--state", "a")...); got.code != 3 {
			t.Fatalf("exit %d, want 3 (stderr %q)", got.code, got.stderr)
		}
		data, err := os.ReadFile(filepath.Join(out, "capture.json"))
		if err != nil || strings.Contains(string(data), `"unit"`) {
			t.Errorf("capture.json (%v) holds a unit member, want none", err)
		}
	})
	t.Run("the longest label is taken", func(t *testing.T) {
		withCredentials(t)
		label := "u" + strings.Repeat("a", 31)
		if _, got := unreachable(t, "--unit", label); got.Unit != label {
			t.Errorf("capture.json records unit %q, want %q", got.Unit, label)
		}
	})
	for _, bad := range []string{"Bad_Id", "1unit", "u 1", "u.1", strings.Repeat("a", 33)} {
		t.Run("a bad value is a usage error: "+bad, func(t *testing.T) {
			withCredentials(t)
			out := filepath.Join(t.TempDir(), "out")
			got := command(t, cliArgs(t, "https://"+refusingAddr(t), "plat", "--out", out, "--unit", bad)...)
			if got.code != 2 || strings.Contains(got.stderr, bad) {
				t.Errorf("exit %d, stderr %q; want a usage error that does not quote the value", got.code, got.stderr)
			}
			if _, err := os.Stat(out); err == nil {
				t.Error("a refused run left an output")
			}
		})
	}
}

// A complete capture is tagged after the fact, with what a run given the flag would have recorded, and nothing else of it
// changes.
func tagACapture(t *testing.T) {
	withCredentials(t)
	b := serve(t, nil)
	out := filepath.Join(t.TempDir(), "out")
	if got := command(t, fileArgs(t, rawArgs(b.Addr(), out), true)...); got.code != 0 {
		t.Fatalf("exit %d, want 0 (stderr %q)", got.code, got.stderr)
	}
	before, files := captured(t, out), treeOf(t, out)
	tag := func(in, states string) error {
		return capture.Tag(map[string]string{"in": in, "state": states})
	}
	t.Run("a complete capture records the states, and its other members and files are as they were", func(t *testing.T) {
		if err := tag(out, "psu2-pulled,fan3-failed"); err != nil {
			t.Fatalf("Tag = %v", err)
		}
		got := captured(t, out)
		if want := []string{"psu2-pulled", "fan3-failed"}; !reflect.DeepEqual(got.States, want) {
			t.Errorf("capture.json records states %v, want %v", got.States, want)
		}
		got.States = nil
		if !reflect.DeepEqual(got, before) {
			t.Errorf("capture.json differs beyond its states:\n%+v\nwas\n%+v", got, before)
		}
		after := treeOf(t, out)
		delete(after, "capture.json")
		delete(files, "capture.json")
		if !reflect.DeepEqual(after, files) {
			t.Error("a file of the capture other than capture.json changed")
		}
	})
	t.Run("tagging again replaces the states", func(t *testing.T) {
		if err := tag(out, "fan3-failed"); err != nil {
			t.Fatalf("Tag = %v", err)
		}
		if got := captured(t, out).States; !reflect.DeepEqual(got, []string{"fan3-failed"}) {
			t.Errorf("capture.json records states %v, want fan3-failed alone", got)
		}
	})
	t.Run("a temporary file a killed tag left does not stop the next", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(out, ".capture.json.tmp"), []byte("cut"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := tag(out, "fan3-failed"); err != nil {
			t.Fatalf("Tag = %v", err)
		}
		if _, err := os.Stat(filepath.Join(out, ".capture.json.tmp")); !os.IsNotExist(err) {
			t.Errorf("the temporary file is still there (%v)", err)
		}
	})
	for name, c := range map[string]struct{ in, states string }{
		"a bad id":                       {out, "Bad_Id"},
		"no state":                       {out, ""},
		"a directory that is no capture": {t.TempDir(), "fan3-failed"},
		"no directory":                   {filepath.Join(t.TempDir(), "none"), "fan3-failed"},
	} {
		t.Run(name+" is a usage error, and changes nothing", func(t *testing.T) {
			was := treeOf(t, out)
			if err := tag(c.in, c.states); exit.Code(err) != 2 {
				t.Errorf("Tag = %v (exit %d), want a usage error", err, exit.Code(err))
			}
			if !reflect.DeepEqual(treeOf(t, out), was) {
				t.Error("a refused tag changed the capture")
			}
		})
	}
	t.Run("a capture that stopped before it was complete is refused, and changes nothing", func(t *testing.T) {
		stopped := filepath.Join(t.TempDir(), "out")
		if got := command(t, cliArgs(t, "https://"+refusingAddr(t), "plat", "--out", stopped)...); got.code != 3 {
			t.Fatalf("exit %d, want 3 (stderr %q)", got.code, got.stderr)
		}
		was := treeOf(t, stopped)
		if err := tag(stopped, "fan3-failed"); exit.Code(err) != 2 {
			t.Errorf("Tag = %v (exit %d), want a usage error", err, exit.Code(err))
		}
		if !reflect.DeepEqual(treeOf(t, stopped), was) {
			t.Error("a refused tag changed the capture")
		}
	})
}

// A unit is tagged on its own or beside states, and each leaves the other as it was.
func tagAUnit(t *testing.T) {
	withCredentials(t)
	b := serve(t, nil)
	out := filepath.Join(t.TempDir(), "out")
	if got := command(t, fileArgs(t, rawArgs(b.Addr(), out, "--state", "psu2-pulled"), true)...); got.code != 0 {
		t.Fatalf("exit %d, want 0 (stderr %q)", got.code, got.stderr)
	}
	tag := func(in string, set map[string]string) error {
		set["in"] = in
		return capture.Tag(set)
	}
	before := captured(t, out)
	t.Run("a unit alone is recorded, and the states and the rest are as they were", func(t *testing.T) {
		if err := tag(out, map[string]string{"unit": "u1"}); err != nil {
			t.Fatalf("Tag = %v", err)
		}
		got := captured(t, out)
		if got.Unit != "u1" {
			t.Errorf("capture.json records unit %q, want u1", got.Unit)
		}
		got.Unit = ""
		if !reflect.DeepEqual(got, before) {
			t.Errorf("capture.json differs beyond its unit:\n%+v\nwas\n%+v", got, before)
		}
	})
	t.Run("tagging again replaces the unit", func(t *testing.T) {
		if err := tag(out, map[string]string{"unit": "u2"}); err != nil {
			t.Fatalf("Tag = %v", err)
		}
		if got := captured(t, out).Unit; got != "u2" {
			t.Errorf("capture.json records unit %q, want u2", got)
		}
	})
	t.Run("states alone leave the unit as it was", func(t *testing.T) {
		if err := tag(out, map[string]string{"state": "fan3-failed"}); err != nil {
			t.Fatalf("Tag = %v", err)
		}
		if got := captured(t, out); got.Unit != "u2" || !reflect.DeepEqual(got.States, []string{"fan3-failed"}) {
			t.Errorf("capture.json records unit %q and states %v, want u2 and fan3-failed", got.Unit, got.States)
		}
	})
	t.Run("both are recorded together", func(t *testing.T) {
		if err := tag(out, map[string]string{"unit": "u3", "state": "psu2-pulled"}); err != nil {
			t.Fatalf("Tag = %v", err)
		}
		if got := captured(t, out); got.Unit != "u3" || !reflect.DeepEqual(got.States, []string{"psu2-pulled"}) {
			t.Errorf("capture.json records unit %q and states %v, want u3 and psu2-pulled", got.Unit, got.States)
		}
	})
	// The words are each refusal's own: the no-flag refusal names every flag, so a flag's name alone tells nothing.
	for name, c := range map[string]struct {
		set   map[string]string
		words string
	}{
		"no flag":                        {map[string]string{}, "--state, --unit or --family is required"},
		"a bad unit":                     {map[string]string{"unit": "Bad_Id"}, "--unit is a"},
		"a unit over 32":                 {map[string]string{"unit": strings.Repeat("a", 33)}, "--unit is a"},
		"a good unit beside a bad state": {map[string]string{"unit": "u9", "state": "Bad_Id"}, "--state is at"},
		"a bad unit beside a good state": {map[string]string{"unit": "Bad_Id", "state": "fan3-failed"}, "--unit is a"},
	} {
		t.Run(name+" is a usage error that names the flag, and changes nothing", func(t *testing.T) {
			was := treeOf(t, out)
			err := tag(out, maps.Clone(c.set))
			if exit.Code(err) != 2 || err == nil || !strings.Contains(err.Error(), c.words) {
				t.Errorf("Tag = %v (exit %d), want a usage error that says %q", err, exit.Code(err), c.words)
			}
			for _, v := range c.set {
				if err != nil && strings.Contains(err.Error(), v) {
					t.Errorf("Tag = %v quotes a value it was given", err)
				}
			}
			if !reflect.DeepEqual(treeOf(t, out), was) {
				t.Error("a refused tag changed the capture")
			}
		})
	}
	t.Run("a capture that stopped before it was complete is refused for a unit", func(t *testing.T) {
		stopped := filepath.Join(t.TempDir(), "out")
		if got := command(t, cliArgs(t, "https://"+refusingAddr(t), "plat", "--out", stopped)...); got.code != 3 {
			t.Fatalf("exit %d, want 3 (stderr %q)", got.code, got.stderr)
		}
		was := treeOf(t, stopped)
		if err := tag(stopped, map[string]string{"unit": "u1"}); exit.Code(err) != 2 {
			t.Errorf("Tag = %v (exit %d), want a usage error", err, exit.Code(err))
		}
		if !reflect.DeepEqual(treeOf(t, stopped), was) {
			t.Error("a refused tag changed the capture")
		}
	})
}

// A family is tagged after the fact, so that a capture that records none, or the wrong one, is read as its unit's: the
// tag holds it to a family's name alone, since it has no roost to find the family in.
func TestTagFamily(t *testing.T) {
	t.Run("T-CAP-273", func(t *testing.T) {
		withCredentials(t)
		b := serve(t, nil)
		out := filepath.Join(t.TempDir(), "out")
		args := rawArgs(b.Addr(), out, "--family", "dmtf", "--state", "psu2-pulled", "--unit", "u1")
		if got := command(t, fileArgs(t, args, true)...); got.code != 0 {
			t.Fatalf("exit %d, want 0 (stderr %q)", got.code, got.stderr)
		}
		before, files := captured(t, out), treeOf(t, out)
		tag := func(set map[string]string) error {
			set["in"] = out
			return capture.Tag(set)
		}
		t.Run("a family alone replaces the one recorded, and the states, the unit and the rest are as they were",
			func(t *testing.T) {
				if err := tag(map[string]string{"family": "Lab.unit_2-a"}); err != nil {
					t.Fatalf("Tag = %v", err)
				}
				got := captured(t, out)
				if got.Family != "Lab.unit_2-a" {
					t.Errorf("capture.json records family %q, want Lab.unit_2-a", got.Family)
				}
				got.Family = before.Family
				if !reflect.DeepEqual(got, before) {
					t.Errorf("capture.json differs beyond its family:\n%+v\nwas\n%+v", got, before)
				}
				after := treeOf(t, out)
				delete(after, "capture.json")
				delete(files, "capture.json")
				if !reflect.DeepEqual(after, files) {
					t.Error("a file of the capture other than capture.json changed")
				}
			})
		t.Run("states and a unit leave the family as it was", func(t *testing.T) {
			if err := tag(map[string]string{"state": "fan3-failed", "unit": "u2"}); err != nil {
				t.Fatalf("Tag = %v", err)
			}
			if got := captured(t, out); got.Family != "Lab.unit_2-a" || got.Unit != "u2" {
				t.Errorf("capture.json records family %q and unit %q, want Lab.unit_2-a and u2", got.Family, got.Unit)
			}
		})
		// The longest name a family file may have is taken, so the tag refuses nothing a roost could hold.
		longest := "f" + strings.Repeat("a", 127)
		t.Run("the longest family name is taken", func(t *testing.T) {
			if err := tag(map[string]string{"family": longest}); err != nil {
				t.Fatalf("Tag = %v", err)
			}
			if got := captured(t, out).Family; got != longest {
				t.Errorf("capture.json records family %q, want the longest name", got)
			}
		})
		for _, bad := range []string{"-lead", ".hidden", "_lead", "a b", "a/b", "../up", "f\xff", longest + "a"} {
			t.Run("a family that is no family's name is a usage error, and changes nothing: "+bad, func(t *testing.T) {
				was := treeOf(t, out)
				err := tag(map[string]string{"family": bad, "state": "psu2-pulled"})
				if exit.Code(err) != 2 || err == nil || !strings.Contains(err.Error(), "--family is") ||
					strings.Contains(err.Error(), bad) {
					t.Errorf("Tag = %v (exit %d), want a usage error that names --family and does not quote it", err,
						exit.Code(err))
				}
				if !reflect.DeepEqual(treeOf(t, out), was) {
					t.Error("a refused tag changed the capture")
				}
			})
		}
	})
}
