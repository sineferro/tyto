// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/machines"
)

func write(t *testing.T, dir, rel, body string) {
	t.Helper()
	at := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(at), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// grow adds to the capture name of the roost at dir a read of target answered 200 with text as its JSON body, as a BMC that
// breaks strict JSON answers.
func grow(t *testing.T, dir, name, target, text string, headers ...[2]string) {
	t.Helper()
	at := filepath.Join(dir, roost.SanitizedDir, name)
	raw, err := os.ReadFile(filepath.Join(at, "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var last map[string]any
	seq := 0.0
	for line := range strings.Lines(string(raw)) {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		seq = max(seq, r["seq"].(float64))
		if r["phase"] == "crawl" && r["method"] == "GET" && r["status"] == 200.0 && r["body"] != nil {
			last = r
		}
	}
	u, err := url.Parse(last["url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	u.Path, u.RawPath, u.RawQuery = target, "", ""
	file := filepath.Join(filepath.Dir(last["body"].(map[string]any)["file"].(string)), "grown.json")
	sum := sha256.Sum256([]byte(text))
	last["seq"], last["url"] = seq+1, u.String()
	last["body"] = map[string]any{"file": file, "len": len(text), "sha256": hex.EncodeToString(sum[:])}
	last["respHeaders"] = append([][2]string{{"Content-Type", "application/json"}, {"Content-Length", strconv.Itoa(len(text))}},
		headers...)
	line, err := json.Marshal(last)
	if err != nil {
		t.Fatal(err)
	}
	for p, data := range map[string][]byte{file: []byte(text), "requests.jsonl": append(raw, append(line, '\n')...)} {
		if err := os.WriteFile(filepath.Join(at, p), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeclaredDefects(t *testing.T) {
	t.Run("T-ROOST-019", func(t *testing.T) {
		const dup, text = "/redfish/v1/Oem/Dup", `{"Name":"first","Name":"second"}`
		dir := authortest.Roost(t, "plain", "cap")
		if _, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
			t.Fatal(err)
		}
		was := verifyReport
		t.Cleanup(func() { verifyReport = was })
		verifyReport = func(sanitize.Env, map[string]string) error { return nil }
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
			verifyReport = func(sanitize.Env, map[string]string) error { return nil }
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

// droppedCases holds that a proposal says what it leaves rather than dropping it; it runs under the proposal forms'
// case.
func droppedCases(t *testing.T) {
	t.Run("a measure whose place a proposal cannot print is judged, not dropped", func(t *testing.T) {
		p := &proposer{o: &opened{sets: bound{names: []held{{file: "a.yaml"}}}}, rs: []generate.Resource{},
			qs: map[string]*generate.Quantity{}, docs: map[string]*yaml.Node{}}
		p.quantity(Gap{Class: Quantity, File: "a.yaml", Pointer: shown("/redfish/v1/Chassis/1#/Oem/A (B)"), Count: 1})
		if len(p.out) != 1 || p.out[0].Value != nil || len(p.out[0].Judgements) != 1 {
			t.Errorf("proposed %+v, want the measure judged", p.out)
		}
	})
	t.Run("gaps past the bound on a listing are said to be left, and count", func(t *testing.T) {
		dir := authortest.Roost(t, "plain", "cap")
		was := maxGaps
		t.Cleanup(func() { maxGaps = was })
		maxGaps = 1
		all, err := Propose(Request{Roost: dir, Capture: "cap"})
		if err != nil || len(all) != 1 || all[0].More == 0 ||
			!strings.Contains(all[0].Text(), fmt.Sprintf("\n# more: cap %d gaps past the bound", all[0].More)) {
			t.Errorf("Propose = %+v, %v; want the gaps past the bound said", all, err)
		}
		maxGaps = was
		if all, err := Propose(Request{Roost: dir, Capture: "cap"}); err != nil || all[0].More != 0 ||
			strings.Contains(all[0].Text(), "# more:") {
			t.Errorf("Propose = %+v, %v; want nothing said past a bound not reached", all, err)
		}
	})
}

func TestProbes(t *testing.T) {
	t.Run("T-ROOST-020", func(t *testing.T) {
		dir := authortest.Roost(t, "plain", "cap")
		o, err := open(Request{Roost: dir, Capture: "cap"}, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer o.close()
		base, _ := o.table.Select(profile.Key{Family: "plain"})
		answer := func(status int, form importer.BodyClass, c answerer.ID, hs ...string) importer.Probe {
			a := &importer.Resource{Status: status, Form: form, Controller: c}
			for _, h := range hs {
				a.Headers = append(a.Headers, importer.Header{Name: h, Value: "x"})
			}
			return importer.Probe{Answer: a}
		}
		with := func(id capdir.ProbeID, p importer.Probe) importer.Probe { p.ID = id; return p }
		stated := base
		stated.Errors.NotFound = profile.Value[profile.Form]{V: base.Errors.NotFound.V, From: profile.Manual}
		stated.Sessions.Unauthorized = profile.Value[profile.Answer]{V: profile.Answer{Status: 401,
			Headers: [][]string{{"Content-Type", "x"}, {"Date", "x"}}}, From: profile.Manual}
		for _, c := range []struct {
			name string
			p    profile.Profile
			in   importer.Probe
			want string
		}{
			{"a not-found answer of a form the family does not state", base,
				with(capdir.ProbeUnknownPath, answer(404, importer.FormRedfish, "")), "answer-form /defaults/errors/notFound"},
			{"the same of a relayed controller is the relay's", base,
				with(capdir.ProbeUnknownPath, answer(404, importer.FormHTML, "satellite")),
				"answer-form /defaults/relays/satellite/errors/notFound"},
			{"a not-found answer the family states", stated,
				with(capdir.ProbeUnknownPath, answer(404, importer.FormRedfish, "")), ""},
			{"a not-found answer of a form no family states", base,
				with(capdir.ProbeUnknownPath, answer(404, importer.FormOther, "")), ""},
			{"an answer that is no not-found one", base,
				with(capdir.ProbeUnknownPath, answer(200, importer.FormRedfish, "")), ""},
			{"an unauthorised answer the family does not state", base,
				with(capdir.ProbeNoCredentials, answer(401, importer.FormRedfish, "", "Content-Type", "Date")),
				"answer-form /defaults/sessions/unauthorized"},
			{"an unauthorised answer whose headers are in another order", stated,
				with(capdir.ProbeNoCredentials, answer(401, importer.FormRedfish, "", "Date", "Content-Type")),
				"header-order /defaults/sessions/unauthorized/headers"},
			{"an unauthorised answer in the order the family states", stated,
				with(capdir.ProbeNoCredentials, answer(401, importer.FormRedfish, "", "Content-Type", "Date")), ""},
			{"a credentials probe that was not refused", base,
				with(capdir.ProbeNoCredentials, answer(200, importer.FormRedfish, "")), ""},
			{"a probe with no answer", base, importer.Probe{ID: capdir.ProbeUnknownPath}, ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				var l lister
				l.probes([]importer.Probe{c.in}, c.p, "families/plain.yaml")
				var got []string
				for _, g := range l.gaps {
					got = append(got, g.Class+" "+g.Pointer)
				}
				if want := slices.DeleteFunc([]string{c.want}, func(s string) bool { return s == "" }); !slices.Equal(got, want) {
					t.Errorf("gaps %v, want %v", got, want)
				}
			})
		}
	})
}

func TestMachineBounds(t *testing.T) {
	t.Run("T-ROOST-021", func(t *testing.T) {
		dir := authortest.Roost(t, "relay", "cap")
		calls := 0
		was := decodeBody
		t.Cleanup(func() { decodeBody = was })
		decodeBody = func(b []byte) (Map, bool) { calls++; return was(b) }
		scaffold := func(platform string) error {
			calls = 0
			_, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: platform, Machine: platform})
			return err
		}
		if err := scaffold("all"); err != nil {
			t.Fatal(err)
		}
		all := calls
		wasMax := maxMachineBytes
		t.Cleanup(func() { maxMachineBytes = wasMax })
		maxMachineBytes = 6000
		if err := scaffold("some"); !errors.Is(err, ErrBounds) {
			t.Fatalf("Scaffold = %v, want %v", err, ErrBounds)
		}
		if calls >= all/2 {
			t.Errorf("the machine file was built from %d of %d bodies before the bound refused it", calls, all)
		}
		maxMachineBytes = 5
		if err := scaffold("none"); !errors.Is(err, ErrBounds) || calls != 0 {
			t.Errorf("a body over the bound was decoded: Scaffold = %v after %d decodes", err, calls)
		}
		maxMachineBytes = wasMax
		write(t, dir, "machines/there.yaml", "kept\n")
		if err := scaffold("there"); !errors.Is(err, ErrExists) || calls != 0 {
			t.Errorf("a machine file that is there: Scaffold = %v after %d decodes, want %v before any", err, calls, ErrExists)
		}
	})
}

func TestMachineStyles(t *testing.T) {
	t.Run("T-ROOST-022", func(t *testing.T) {
		readable := func(t *testing.T, style Map, body Map) error {
			t.Helper()
			doc := Map{{"apiVersion", "tyto/v1"}, {"kind", "Machine"}, {"family", "plain"}, {"platform", "p"},
				{"styles", Map{{"bmc", style}}},
				{"resources", List{Map{{"path", "/redfish/v1"}, {"style", "bmc"}, {"body", body}}}}}
			_, err := roost.ReadMachine(Emit(doc))
			return err
		}
		hs := func(kv ...string) []importer.Header {
			var out []importer.Header
			for i := 0; i < len(kv); i += 2 {
				out = append(out, importer.Header{Name: kv[i], Value: kv[i+1]})
			}
			return out
		}
		for _, c := range []struct {
			name string
			in   []importer.Header
			want string // a part of the style's text, or "!" and a part it lacks
		}{
			{"an upper case quoted ETag", hs("ETag", `"ABCDEF"`), "upper: true"},
			{"a weak quoted ETag", hs("ETag", `W/"abcd"`), "weak: true"},
			{"a weak ETag that is not quoted is left out", hs("ETag", "W/abcd", "Date", "d"), "!ETag"},
			{"an ETag that is no hex form is left out", hs("ETag", "zzz"), "!ETag"},
			{"a header the style fills", hs("Content-Length", "12", "Allow", "GET", "Date", "d"), "${length}"},
			{"a header that holds a fill is left out", hs("X-Odd", "${path}"), "!X-Odd"},
			{"a header of a name or value past the bound is left out", hs("X-Long", strings.Repeat("v", maxShort+1)), "!X-Long"},
			{"a short header is kept as written", hs("X-Short", "v"), "X-Short"},
			{"a content type is kept", hs("Content-Type", "application/json"), "contentType: application/json"},
			{"of two ETags the first draws the style", hs("ETag", `"ab"`, "ETag", `"CDEF"`), "digits: 2"},
			{"an ETag after one left out is left out too", hs("ETag", "zzz", "ETag", `"ab"`), "!ETag"},
			{"of two content types the first is kept", hs("Content-Type", "application/json", "content-type", "text/html"),
				"!text/html"},
		} {
			t.Run(c.name, func(t *testing.T) {
				style := styleOf(c.in)
				text := string(Emit(style))
				absent, lacks := strings.CutPrefix(c.want, "!")
				if lacks == strings.Contains(text, absent) || !lacks && !strings.Contains(text, c.want) {
					t.Errorf("the style is\n%s\nwant %s", text, c.want)
				}
				if err := readable(t, style, Map{{"Id", "1"}}); err != nil {
					t.Errorf("the machine reader refuses the style: %v", err)
				}
			})
		}
		t.Run("a body nested as deep as a body may be is written as the machine reader reads it", func(t *testing.T) {
			deep := func(n int) string { return strings.Repeat(`{"a":`, n) + "1" + strings.Repeat("}", n) }
			body, ok := object([]byte(deep(40)))
			if !ok {
				t.Fatal("a body of 40 levels is refused")
			}
			if err := readable(t, styleOf(nil), body); err != nil {
				t.Errorf("the machine reader refuses a body of 40 levels: %v", err)
			}
			if _, ok := object([]byte(deep(maxDepth + 1))); ok {
				t.Errorf("a body nested past %d levels is taken", maxDepth)
			}
			if body, ok := object([]byte(deep(maxDepth))); !ok || readable(t, styleOf(nil), body) != nil {
				t.Errorf("the deepest body the writer takes is refused by the machine reader")
			}
		})
		t.Run("a body that gives a name twice is no object, as the machine reader would refuse it", func(t *testing.T) {
			if _, ok := object([]byte(`{"a": 1, "b": {"c": 1, "c": 2}}`)); ok {
				t.Error("a body that gives a name twice is taken")
			}
		})
	})
}

func TestSignalNames(t *testing.T) {
	t.Run("T-ROOST-023", func(t *testing.T) {
		dir := authortest.Roost(t, "relay", "cap")
		o, err := open(Request{Roost: dir, Capture: "cap"}, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer o.close()
		var rs []generate.Resource
		for _, r := range o.store.Resources() {
			rs = append(rs, generate.Resource{Path: r.Path, Body: r.Body, Controller: string(cmp.Or(r.Controller, answerer.BMC))})
			if r.Path == "/redfish/v1/Chassis/1/Sensors/Inlet" {
				for _, tail := range []string{"_", "__", "___"} {
					rs = append(rs, generate.Resource{Path: r.Path + tail, Body: r.Body, Controller: string(answerer.BMC)})
				}
			}
		}
		var names []string
		for _, s := range signalsOf(rs, o.table.Rules["relayed"].Aliases) {
			if strings.Contains(s.id, "sensors-inlet") {
				names = append(names, s.id)
			}
		}
		want := []string{"chassis.chassis-1-sensors-inlet-reading", "chassis.chassis-1-sensors-inlet-reading-2",
			"chassis.chassis-1-sensors-inlet-reading-3", "chassis.chassis-1-sensors-inlet-reading-4"}
		slices.Sort(names)
		if !slices.Equal(names, want) {
			t.Errorf("signals named %v, want %v", names, want)
		}
	})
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

// FuzzStyle holds what a style is made of: whatever headers a BMC answers with, the same twice included, the machine
// reader takes the style written.
func FuzzStyle(f *testing.F) {
	for _, s := range [][4]string{{"ETag", `"ABCDEF"`, "Date", "d"}, {"ETag", `W/"ab"`, "Allow", "GET"},
		{"ETag", "W/ab", "X", "v"}, {"Allow", "GET", "X", "${path}"}, {"Content-Type", "application/json", "Content-Length", "1"},
		{"", "", "Date", "d"},
		{"ETag", "", "Date", "d"}, {"ETag", `"ab"`, "ETag", `"cd"`}, {"ETag", "zz", "etag", `"ab"`},
		{"Content-Type", "application/json", "content-type", "text/html"}} {
		f.Add(s[0], s[1], s[2], s[3])
	}
	f.Fuzz(func(t *testing.T, name, value, name2, value2 string) {
		hs := []importer.Header{{Name: name, Value: value}, {Name: name2, Value: value2}}
		doc := Map{{"apiVersion", "tyto/v1"}, {"kind", "Machine"}, {"family", "plain"}, {"platform", "p"},
			{"styles", Map{{"bmc", styleOf(hs)}}},
			{"resources", List{Map{{"path", "/redfish/v1"}, {"style", "bmc"}, {"body", Map{{"Id", "1"}}}}}}}
		if _, err := roost.ReadMachine(Emit(doc)); err != nil && !bad(name, value) && !bad(name2, value2) {
			t.Fatalf("the machine reader refuses the style: %v", err)
		}
	})
}

// bad says whether a header is one the machine reader may refuse whatever the writer does, which is a name that is no
// header's: the writer does not check what a header is called.
func bad(name, value string) bool {
	return name == "" || strings.ContainsAny(name, " :\r\n\x00") || strings.ContainsAny(value, "\r\n\x00")
}
