// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/redfish"
	"github.com/sineferro/roost/sanitize"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/ingest/importer"
	"go.yaml.in/yaml/v3"
)

func TestDeclaredDefects(t *testing.T) {
	t.Run("T-ROOST-019", func(t *testing.T) {
		const dup, text = "/redfish/v1/Oem/Dup", `{"Name":"first","Name":"second"}`
		dir := authortest.Roost(t, "plain", "cap")
		if _, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
			t.Fatal(err)
		}
		was := verifyReport
		t.Cleanup(func() { verifyReport = was })
		verifyReport = func(sanitize.Output) error { return nil }
		grow(t, dir, "cap", dup, text)
		set := filepath.Join(dir, "platforms/scaf/controllers/bmc/L1.yaml")
		t.Run("a body strict JSON refuses that no set declares is a gap, and a scaffold declares it", func(t *testing.T) {
			all, err := Find(Request{Roost: dir, Capture: "cap"})
			if err != nil || !slices.ContainsFunc(all[0].Gaps, func(g Gap) bool {
				return g.Class == Defect && g.Pointer == dup
			}) {
				t.Errorf("Find = %+v, %v; want the body listed a defect", all, err)
			}
			if _, err = Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: "first"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "platforms/first/controllers/bmc/L1.yaml"))
			if err != nil || !strings.Contains(string(data), "path: \""+dup+"\"\n        breaks: duplicate-name\n") {
				t.Errorf("the set written holds %q, %v; want the body declared", data, err)
			}
		})
		data, err := os.ReadFile(set)
		if err != nil {
			t.Fatal(err)
		}
		declared := strings.Replace(string(data), "  - sanitized: cap\n",
			"  - sanitized: cap\n    defects:\n      - path: "+dup+"\n        breaks: duplicate-name\n", 1)
		if declared == string(data) {
			t.Fatal("the set has no capture entry to declare the defect in")
		}
		write(t, dir, "platforms/scaf/controllers/bmc/L1.yaml", declared)
		t.Run("each set naming the capture is listed and proposed the declaration, counting the answers it covers",
			func(t *testing.T) {
				us := []importer.Undeclared{{At: dup, Breaks: redfish.DuplicateName, Answers: 3}}
				sets := bound{names: []held{{file: "a.yaml", index: 1}, {file: "b.yaml", index: 4}}}
				var l lister
				l.defects(us, sets)
				want := []Gap{{Defect, "a.yaml", dup, 3}, {Defect, "b.yaml", dup, 3}}
				if !slices.Equal(l.gaps, want) {
					t.Fatalf("gaps %+v, want %+v", l.gaps, want)
				}
				p := &proposer{o: &opened{rep: importer.Report{Undeclared: us}, sets: sets},
					docs: map[string]*yaml.Node{"a.yaml": nil, "b.yaml": nil}}
				for _, g := range l.gaps {
					p.defect(g)
				}
				var got []string
				for _, f := range p.out {
					got = append(got, f.File+" "+f.At)
				}
				if want := []string{"a.yaml /captures/1/defects", "b.yaml /captures/4/defects"}; !slices.Equal(got, want) {
					t.Errorf("proposed at %v, want %v", got, want)
				}
			})
		t.Run("one a set of the roost declares is read as the node reads it", func(t *testing.T) {
			if _, err := Find(Request{Roost: dir, Capture: "cap"}); err != nil {
				t.Errorf("Find = %v, want the declared defect taken", err)
			}
		})
		t.Run("a scaffold declares it in its own entry, and leaves its body out of the machine", func(t *testing.T) {
			if _, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: "other"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			got, _ := os.ReadFile(filepath.Join(dir, "platforms/other/controllers/bmc/L1.yaml"))
			if !strings.Contains(string(got), "duplicate-name") {
				t.Errorf("the set does not declare the defect:\n%s", got)
			}
			if _, err := Scaffold(t.Context(),
				Request{Roost: dir, Capture: "cap", Platform: "third", Machine: "mach"}); err != nil {
				t.Fatalf("Scaffold with a machine = %v", err)
			}
			if got, _ := os.ReadFile(filepath.Join(dir, "machines/mach.yaml")); strings.Contains(string(got), "Oem/Dup") {
				t.Error("the machine holds the body strict JSON refuses")
			}
		})
		t.Run("a body at a path no set can declare refuses a scaffold, which writes nothing", func(t *testing.T) {
			dir := authortest.Roost(t, "plain", "cap")
			grow(t, dir, "cap", "/redfish/v1/Oem/Dup/", text)
			if _, err := Scaffold(t.Context(),
				Request{Roost: dir, Capture: "cap", Platform: "scaf"}); !errors.Is(err, importer.ErrStrict) {
				t.Errorf("Scaffold = %v, want %v", err, importer.ErrStrict)
			}
			if _, err := os.Stat(filepath.Join(dir, "platforms/scaf")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a refused scaffold left its tree: %v", err)
			}
		})
		t.Run("a capture with a body at a path no set can declare is judged, not placed", func(t *testing.T) {
			model := machines.Replace("machines/plain.yaml", "      Name: System\n", "      Name: System\n      Model: S1\n")
			off := machines.Replace("machines/plain.yaml", "SerialNumber: PLAIN-SYS-0001\n      PowerState: \"On\"",
				"SerialNumber: PLAIN-SYS-0001\n      PowerState: \"Off\"")
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, machines.Crafted(t, model), "plain", "first")
			if _, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "first", Platform: "scaf"}); err != nil {
				t.Fatal(err)
			}
			authortest.CaptureOf(t, dir, machines.Crafted(t, model, off), "plain", "cap")
			grow(t, dir, "cap", "/redfish/v1/Oem/Dup/", text)
			all, err := Propose(Request{Roost: dir, Capture: "cap"})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"a body the capture breaks is at a path no set can declare as it stands: declare it by hand"}
			i := slices.IndexFunc(all[0].Fragments, func(f Fragment) bool { return f.Class == Untagged })
			if i < 0 || all[0].Fragments[i].Value != nil || !slices.Equal(all[0].Fragments[i].Judgements, want) {
				t.Errorf("proposed %+v, want the capture judged %q", all[0].Fragments, want)
			}
		})
		t.Run("a relay's level is drawn from its manager kept in its slashed form alone", func(t *testing.T) {
			bmcStyled := func(path string) machines.Change {
				return machines.Replace("machines/relay.yaml", "    path: "+path+"\n    style: relay\n",
					"    path: "+path+"\n    style: bmc\n")
			}
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, machines.Crafted(t, bmcStyled("/redfish/v1/Managers/Board_0"),
				bmcStyled("/redfish/v1/UpdateService/FirmwareInventory/Board_0")), "relay", "cap")
			rule := "  relays: {satellite: {role: satmgr, pointer: /FirmwareVersion, pattern: '^SAT-(?P<version>L[0-9]+)$'}}\n"
			fam, err := os.ReadFile(filepath.Join(dir, "families/relayed.yaml"))
			if err != nil || !strings.Contains(string(fam), rule) {
				t.Fatalf("the family holds no relay rule: %v", err)
			}
			write(t, dir, "families/relayed.yaml", strings.Replace(string(fam), rule, "", 1))
			grow(t, dir, "cap", "/redfish/v1/Managers/Sat_9/", `{"FirmwareVersion":"SAT-L1"}`,
				[2]string{"ETag", `"0123456789"`}, [2]string{"Pragma", "no-cache"})
			all, err := Propose(Request{Roost: dir, Capture: "cap"})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, f := range all[0].Fragments {
				if f.Class == Unkeyed && f.Value != nil {
					got = append(got, f.At+" "+strings.TrimSpace(string(Emit(f.Value))))
				}
			}
			want := []string{"/roles/satellite \"/redfish/v1/Managers/Sat_9\"", "/key/relays/satellite role: satellite\n" +
				"pointer: \"/FirmwareVersion\"\npattern: \"" + `(?P<version>[A-Za-z0-9][A-Za-z0-9._-]{0,63})` + "\""}
			if !slices.Equal(got, want) {
				t.Errorf("proposed %q, want %q", got, want)
			}
		})
		t.Run("a relay whose one answer is a declared defect answered, as a start counts it", func(t *testing.T) {
			const dup, text = "/redfish/v1/Systems/Board_0/Oem/Dup", `{"Name":"first","Name":"second"}`
			dir := authortest.Empty(t)
			authortest.Capture(t, dir, "relay", "cap", "early")
			if _, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
				t.Fatal(err)
			}
			was := verifyReport
			t.Cleanup(func() { verifyReport = was })
			verifyReport = func(sanitize.Output) error { return nil }
			grow(t, dir, "cap", dup, text, [2]string{"ETag", `"0123456789"`}, [2]string{"Pragma", "no-cache"})
			data, err := os.ReadFile(filepath.Join(dir, "platforms/scaf/controllers/bmc/L1.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			set := string(data)
			declared := strings.Replace(set, "  - sanitized: cap\n",
				"  - sanitized: cap\n    defects:\n      - path: "+dup+"\n        breaks: duplicate-name\n", 1)
			if declared == set {
				t.Fatal("the set has no capture entry to declare the defect in")
			}
			write(t, dir, "platforms/scaf/controllers/bmc/L1.yaml", declared)
			if _, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: "other"}); !errors.Is(err, ErrKey) {
				t.Errorf("Scaffold = %v, want %v: the relay answered, at a level the family's key cannot read", err, ErrKey)
			}
		})
	})
}
