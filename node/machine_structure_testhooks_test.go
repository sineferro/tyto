// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"weak"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

// madeOf is a platform with something of all that a structure tells: a riser with a switch and a card on it, two power supplies
// that share a source, a choice, an input, and a drive that nothing carries.
const madeOf = `apiVersion: roost/v1
kind: Hardware
sku: synth
computers:
  host: {}
components:
  bmc: {kind: bmc, firmware: [image]}
  riser: {kind: riser}
  switch1: {kind: switch, board: riser}
  card1: {kind: card, class: wide, board: riser, firmware: [fw, boot],
    choices: {mode: {values: [Smart, Plain], realisedBy: none}, link: {values: ["on", "off"], realisedBy: host-reset}}}
  drive1: {kind: drive}
  psu1: {kind: psu}
  psu2: {kind: psu}
links:
  switch1: {width: 16}
  card1: {width: 16}
  drive1: {width: 4}
power:
  sources: {feed-b: {}, feed-a: {external: true}, feed-c: {}}
  graph: {feed-a: [psu2, psu1], feed-b: [psu1]}
signals:
  card1.temp0: {from: "40", kind: temperature}
  card1.load0: {from: "5", input: true}
  host.draw0: {from: "on(host.power, 900, 60)"}
wiring:
  bmc: {power: host, flash: [bmc, card1]}
firmwareRules:
  bmc.image: {realisedBy: controller-reset}
  card.fw: {realisedBy: none}
  card.boot: {realisedBy: none}
statechart:
  host:
    regions: [power, boot-progress]
    parentEvents: {ac-loss: propagate, ac-restore: propagate, standby: propagate, host-reset: propagate,
      dc-cycle: propagate, ac-cycle: propagate}
  card1: {parent: host, regions: [power], parentEvents: {ac-loss: propagate, power-on: propagate, power-off: propagate}}
  psu1: {regions: [power], parentEvents: {ac-loss: propagate, ac-restore: power-on}}
`

const wantStructure = `{"computers":[{"computer":"host"}],
"controllers":[{"controller":"bmc","component":"bmc","computer":"host"}],
"components":[{"component":"bmc","kind":"bmc","firmware":["image"]},
{"component":"card1","kind":"card","class":"wide","board":"riser","parent":"host","firmware":["boot","fw"],
"choices":[{"choice":"link","values":["on","off"]},{"choice":"mode","values":["Smart","Plain"]}]},
{"component":"drive1","kind":"drive"},{"component":"psu1","kind":"psu"},{"component":"psu2","kind":"psu"},
{"component":"riser","kind":"riser"},{"component":"switch1","kind":"switch","board":"riser"}],
"links":[{"component":"card1","width":16},{"component":"drive1","width":4},{"component":"switch1","width":16}],
"power":[{"source":"feed-a","external":true,"feeds":["psu1","psu2"]},{"source":"feed-b","external":false,"feeds":["psu1"]},
{"source":"feed-c","external":false,"feeds":[]}],
"signals":[{"signal":"card1.load0","owner":"card1","input":true},{"signal":"card1.temp0","owner":"card1","kind":"temperature"},
{"signal":"host.draw0","owner":"host"}]}`

const wantPCI = `[{"computer":"host","functions":[
{"address":"0000:40:01.0","root":"0000:40","bus":"41","class":"060400","id":"aaaa:0001","behind":["0000:41:00.0"]},
{"address":"0000:41:00.0","component":"switch1","parent":"0000:40:01.0","bus":"42","class":"060400","id":"aaaa:0002",
"behind":["0000:42:00.0","0000:42:01.0"]},
{"address":"0000:42:00.0","component":"switch1","parent":"0000:41:00.0","bus":"43","class":"060400","id":"aaaa:0002",
"behind":["0000:43:00.0"]},
{"address":"0000:42:01.0","component":"switch1","parent":"0000:41:00.0","bus":"44","class":"060400","id":"aaaa:0002",
"behind":["0000:44:00.0"]},
{"address":"0000:43:00.0","component":"card1","parent":"0000:42:00.0","class":"030200","id":"bbbb:0002"},
{"address":"0000:44:00.0","component":"drive1","parent":"0000:42:01.0","class":"088000","id":"bbbb:0003"}]}]`

const (
	modelAt      = "/redfish/v1/Chassis/Self#/Model"
	firstLevel   = "platforms/levels/controllers/bmc/L1.yaml"
	madeHardware = "platforms/levels/hardware.yaml"
)

// madeRig is the levels machine on that platform, with changes made to it. Its first level alone has a PCI layout, and a place
// that shows the riser's part number.
func madeRig(t *testing.T, changes ...machines.Change) rig {
	t.Helper()
	return levelRig(t, "levels", append([]machines.Change{machines.Remove(madeHardware), machines.Write(madeHardware, madeOf),
		machines.Write("platforms/levels/pci/host/one.yaml", bridgedPCI),
		machines.Replace(firstLevel, "stated:\n", "stated:\n  - {at: \""+modelAt+"\", source: \"q:riser.part-number\"}\n")},
		changes...)...)
}

func machineMade(t *testing.T, n *Node) operator.MachineStructure {
	t.Helper()
	return adminRead[operator.MachineStructure](t, n, "machine/structure")
}

func machineShown(t *testing.T, n *Node) operator.MachinePresentation {
	t.Helper()
	return adminRead[operator.MachinePresentation](t, n, "machine/presentation")
}

// digestsRead are the digests of the structure and of the presentation, which every read that has them agrees on.
func digestsRead(t *testing.T, n *Node) [2]string {
	t.Helper()
	s, _ := machineHolds(t, n)
	m, p := machineMade(t, n), machineShown(t, n)
	c := adminRead[bodies.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", s.Seq))
	is := [2]string{s.StructureDigest, s.PresentationDigest}
	for _, other := range [][2]string{{m.StructureDigest, m.PresentationDigest}, {p.StructureDigest, p.PresentationDigest},
		{c.StructureDigest, c.PresentationDigest}} {
		if other != is || len(is[0]) != 64 || len(is[1]) != 64 || is[0] == is[1] {
			t.Fatalf("the reads give the digests %v and %v, want two, the same in each", is, other)
		}
	}
	return is
}

// texts are the values of a state by key, or in brackets why one cannot be read.
func texts(state []bodies.MachineValue) map[string]string {
	held := map[string]string{}
	for _, v := range state {
		if held[v.Key] = "(" + v.Validity + ")"; v.Value != nil {
			held[v.Key] = *v.Value
		}
	}
	return held
}

// sameJSON requires got to be the document want.
func sameJSON(t *testing.T, what string, got any, want string) {
	t.Helper()
	b, err := json.Marshal(got)
	testkit.Must(t, err)
	if want = strings.ReplaceAll(want, "\n", ""); string(b) != want {
		t.Errorf("%s is\n%s\nwant\n%s", what, b, want)
	}
}

func TestMachineStructure(t *testing.T) {
	t.Parallel()
	t.Run("the structure is what the platform's files say, with the state of the read beside it", func(t *testing.T) {
		n := modelServed(t, madeRig(t)).n
		got := machineMade(t, n)
		sameJSON(t, "the structure", got.Structure, wantStructure)
		sameJSON(t, "the layout", machineShown(t, n).PCI, wantPCI)
		state, held := machineHolds(t, n)
		if held["host.power"] != "on" || !reflect.DeepEqual(got.MachineState, state) {
			t.Errorf("the state beside the structure is %+v, want %+v", got.MachineState, state)
		}
		if c := adminRead[bodies.MachineChanges](t, n, "machine/changes"); got.Seed == "" || got.Seed != c.Seed {
			t.Errorf("the seed is %q, want that of the changes, %q", got.Seed, c.Seed)
		}
	})
	t.Run("a controller that another reaches names it", func(t *testing.T) {
		m := machines.Named(t, "relay")
		n := servedMachine(t, m, bundleStep{Bundle: m.Bundles(t)[0]}, epoch).r.n
		sameJSON(t, "the controllers", machineMade(t, n).Structure.Controllers,
			`[{"controller":"bmc","component":"bmc","computer":"host"},`+
				`{"controller":"satellite","component":"relayctl","computer":"host","from":"bmc"}]`)
	})
	t.Run("what befalls the machine is in its state and leaves both digests alone, and following it gives the state",
		func(t *testing.T) {
			n := modelServed(t, madeRig(t)).n
			was, first := digestsRead(t, n), machineMade(t, n)
			seq, followed := first.Seq, texts(first.State)
			for _, c := range []struct {
				act, body string
				told      map[string]string
			}{
				{"machine/firmware", `{"component":"card1","firmware":"fw","slot":"active","version":"9.9"}`,
					map[string]string{"card1.fw.active": "9.9"}},
				{"machine/choose", `{"component":"card1","choice":"mode","slot":"active","value":"Plain"}`,
					map[string]string{"card1.mode.active": "Plain"}},
				{"machine/input", `{"signal":"card1.load0","value":"7"}`, map[string]string{"i:card1.load0": "7"}},
				{"machine/link", `{"component":"drive1","width":1}`, map[string]string{"drive1.link-width": "1"}},
				{"machine/link", `{"component":"switch1","width":0}`,
					map[string]string{"switch1.link-width": "0", "card1.link-width": "0", "drive1.link-width": "0"}},
				{"machine/remove", `{"component":"riser"}`,
					map[string]string{"f:riser.absent": "", "f:card1.absent": "riser", "q:card1.temp0": "(absent)"}},
				{"machine/ac-loss", feedA, map[string]string{"node.power": "ac-off", "psu1.power": "off", "host.power": "off"}},
			} {
				before := maps.Clone(followed)
				adminWant(t, n, 204, "POST", "/admin/v1/"+c.act, c.body)
				got := adminRead[bodies.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", seq))
				for _, x := range got.Changes {
					if delete(followed, x.Key); !x.Gone {
						maps.Copy(followed, texts([]bodies.MachineValue{x.MachineValue}))
					}
				}
				now := machineMade(t, n)
				if seq = got.Seq; !got.Whole || seq != now.Seq || !maps.Equal(followed, texts(now.State)) {
					t.Errorf("%s: the changes to %d give %v, a read at %d %v", c.act, seq, followed, now.Seq, texts(now.State))
				}
				for key, text := range c.told {
					if is, ok := followed[key]; !ok || is != text || before[key] == text && text != "" {
						t.Errorf("%s: %s was %q and is %q, there %t; want it to become %q", c.act, key, before[key], is, ok, text)
					}
				}
				if is := digestsRead(t, n); is != was {
					t.Errorf("%s: the digests are %v, were %v", c.act, is, was)
				}
			}
			sameJSON(t, "the structure after it all", machineMade(t, n).Structure, wantStructure)
		})
	t.Run("two units of one kind have the digests alike, and not their numbers", func(t *testing.T) {
		var was [2]string
		var serial, seed string
		for i, r := range replicasOf(t, levelRig(t, "counted"), "lab") {
			got := machineMade(t, r.n)
			is, own := digestsRead(t, r.n), texts(got.State)["q:card1.serial"]
			if i > 0 && (is != was || own == serial) {
				t.Errorf("the units have the digests %v and %v and the serials %q and %q", was, is, serial, own)
			}
			was, serial = is, own
		}
		for _, with := range []string{"one", "two"} {
			cfg := levelRig(t, "counted")
			cfg.Seed = []byte(with)
			n := modelServed(t, cfg).n
			got := machineMade(t, n)
			if is := digestsRead(t, n); is != was || got.Seed == seed {
				t.Errorf("with the seed %s the digests are %v, want %v", got.Seed, is, was)
			}
			seed = got.Seed
		}
	})
	t.Run("another description of the hardware has another digest, and one that adds a place another presentation",
		func(t *testing.T) {
			is := func(changes ...machines.Change) [2]string {
				return digestsRead(t, modelServed(t, madeRig(t, changes...)).n)
			}
			was := is()
			for _, c := range []struct {
				what   string
				change machines.Change
				// other says which of the digests is to be another
				other [2]bool
			}{
				{"a wider link",
					machines.Replace(madeHardware, "drive1: {width: 4}", "drive1: {width: 8}"), [2]bool{true, false}},
				{"another feed of a part",
					machines.Replace(madeHardware, "feed-b: [psu1]", "feed-b: [psu2]"), [2]bool{true, false}},
				{"a function of an unknown part",
					machines.Replace("platforms/levels/pci/host/one.yaml", "part: drive1,", ""), [2]bool{false, true}},
				{"a place less", machines.Replace(firstLevel, "  - {at: \""+modelAt+"\", source: \"q:riser.part-number\"}\n", ""),
					[2]bool{false, true}},
			} {
				got := is(c.change)
				if other := [2]bool{got[0] != was[0], got[1] != was[1]}; other != c.other {
					t.Errorf("%s: another structure and presentation are %v, want %v", c.what, other, c.other)
				}
			}
		})
	t.Run("firmware that takes effect gives another presentation of the structure, and its return the first",
		func(t *testing.T) {
			n := modelServed(t, madeRig(t)).n
			was, first := digestsRead(t, n), machineShown(t, n)
			image := func(level string) {
				adminWant(t, n, 204, "POST", "/admin/v1/machine/firmware",
					`{"component":"bmc","firmware":"image","slot":"pending","version":"IMG-ALPHA-STD-`+level+`.bin"}`)
			}
			boot := func() {
				adminWant(t, n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			}
			image("L2")
			if is := digestsRead(t, n); is != was {
				t.Errorf("an image that waits gives the digests %v, want %v", is, was)
			}
			seq := machineMade(t, n).Seq
			boot()
			told := adminRead[bodies.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", seq))
			second := machineShown(t, n)
			if told.StructureDigest != was[0] || told.PresentationDigest == was[1] || told.Life == first.Life ||
				told.PresentationDigest != second.PresentationDigest {
				t.Errorf("the changes give the digests %s and %s of life %d, want the structure's, another and a new life",
					told.StructureDigest, told.PresentationDigest, told.Life)
			}
			shows := func(p operator.MachinePresentation) bool {
				return slices.ContainsFunc(p.Redfish,
					func(x operator.RedfishPlace) bool { return x.Path+"#"+x.Pointer == modelAt })
			}
			if len(second.PCI) != 0 || shows(second) || !shows(first) {
				t.Errorf("the second firmware has %d layouts, and shows the place %t, the first %t; want none, false, true",
					len(second.PCI), shows(second), shows(first))
			}
			sameJSON(t, "the structure", machineMade(t, n).Structure, wantStructure)
			image("L1")
			boot()
			if is := digestsRead(t, n); is != was {
				t.Errorf("the first firmware gives the digests %v, want %v again", is, was)
			}
		})
	t.Run("the node holds no answer", func(t *testing.T) {
		n := modelServed(t, madeRig(t)).n
		part := func() weak.Pointer[operator.StructureComponent] {
			return weak.Make(&n.machineStructure().Structure.Components[0])
		}()
		place := func() weak.Pointer[operator.RedfishPlace] { return weak.Make(&n.machinePresentation().Redfish[0]) }()
		runtime.GC()
		if part.Value() != nil || place.Value() != nil {
			t.Errorf("the node holds the structure: %t, the presentation: %t", part.Value() != nil, place.Value() != nil)
		}
		runtime.KeepAlive(n)
	})
	t.Run("each answer is of one instant while acts and moves go on", func(t *testing.T) {
		n := modelServed(t, madeRig(t)).n
		start := machineMade(t, n)
		first := machineShown(t, n)
		done := make(chan struct{})
		var acts, reads sync.WaitGroup
		acts.Go(func() {
			for range 40 {
				adminWant(t, n, 204, "POST", "/admin/v1/machine/remove", `{"component":"riser"}`)
				adminWant(t, n, 204, "POST", "/admin/v1/machine/reseat", `{"component":"riser"}`)
			}
		})
		acts.Go(func() {
			for i := range 10 {
				adminWant(t, n, 204, "POST", "/admin/v1/level", fmt.Sprintf(`{"bundle":"b%d"}`, 2-i%2))
			}
		})
		var mu sync.Mutex
		at := map[[2]uint64]map[string]string{}
		for range 4 {
			reads.Go(func() {
				for last := false; !last; {
					select {
					case <-done:
						last = true // one read at least is after the first act
					default:
					}
					s, p := n.machineStructure(), n.machinePresentation() // not over HTTP, for many reads at each instant
					held := texts(s.State)
					_, riser := held["f:riser.absent"]
					_, card := held["f:card1.absent"]
					one := (s.Life-start.Life)%2 == 0
					if card != riser || riser != (held["switch1.link-width"] == "0") ||
						(riser && one) != (held["drive1.link-width"] == "0") {
						t.Errorf("at %d of life %d the riser is out %t, the card %t, the switch at %s and the drive at %s",
							s.Seq, s.Life, riser, card, held["switch1.link-width"], held["drive1.link-width"])
					}
					if (s.PresentationDigest == first.PresentationDigest) != one || s.StructureDigest != start.StructureDigest {
						t.Errorf("life %d has the digests %s and %s", s.Life, s.StructureDigest, s.PresentationDigest)
					}
					if one := (p.Life-start.Life)%2 == 0; (p.PresentationDigest == first.PresentationDigest) != one ||
						(len(p.PCI) == 1) != one {
						t.Errorf("life %d has the presentation %s with %d layouts", p.Life, p.PresentationDigest, len(p.PCI))
					}
					mu.Lock()
					id := [2]uint64{uint64(s.Life), s.Seq}
					if was, ok := at[id]; ok && !maps.Equal(was, held) {
						t.Errorf("two reads at %d of life %d differ", s.Seq, s.Life)
					}
					at[id] = held
					mu.Unlock()
				}
			})
		}
		acts.Wait()
		close(done)
		reads.Wait()
		if len(at) < 2 {
			t.Errorf("the reads saw %d instants, want several", len(at))
		}
	})
}

func TestMachinePresentation(t *testing.T) {
	t.Parallel()
	// rows are what of p a client reads at the places given: the controller, the key and its owner.
	rows := func(p operator.MachinePresentation, places ...string) (out []string) {
		for _, r := range p.Redfish {
			if at := r.Path + "#" + r.Pointer; slices.Contains(places, at) {
				out = append(out, strings.TrimPrefix(at, "/redfish/v1/")+" "+r.Controller+" "+r.Key+" "+cmp.Or(r.Owner, "-"))
			}
		}
		return out
	}
	read := func(t *testing.T, name string) operator.MachinePresentation {
		m := machines.Named(t, name)
		return machineShown(t, servedMachine(t, m, bundleStep{Bundle: m.Bundles(t)[0]}, epoch).r.n)
	}
	want := func(t *testing.T, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("the places are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	const v1 = "/redfish/v1/"
	t.Run("a place leads to its key and to the part, one of a part's presence to what takes it away", func(t *testing.T) {
		p := read(t, "counted")
		want(t, rows(p, v1+"Systems/1#/PowerState", v1+"Chassis/1/Sensors/CardTemp#/Reading",
			v1+"Chassis/1/PCIeDevices/Card1#/SerialNumber", v1+"Chassis/1/PCIeDevices/Card1#/Status/State"),
			"Chassis/1/PCIeDevices/Card1#/SerialNumber bmc q:card1.serial card1",
			"Chassis/1/PCIeDevices/Card1#/Status/State bmc f:card1.absent card1",
			"Chassis/1/PCIeDevices/Card1#/Status/State bmc f:card1.dark card1",
			"Chassis/1/Sensors/CardTemp#/Reading bmc q:card1.temp0 card1",
			"Systems/1#/PowerState bmc host.power host")
		sameJSON(t, "the sensors", p.IPMI, `[
{"controller":"bmc","sensor":48,"name":"Card Temp","key":"q:card1.temp0","owner":"card1"},
{"controller":"bmc","sensor":49,"name":"Inlet Temp","key":"q:chassis.inlet0","owner":"chassis"},
{"controller":"bmc","sensor":64,"name":"Card","key":"f:card1.absent","owner":"card1"},
{"controller":"bmc","sensor":64,"name":"Card","key":"f:card1.dark","owner":"card1"},
{"controller":"bmc","sensor":65,"name":"Host Power","key":"host.power","owner":"host"}]`)
	})
	t.Run("a choice is where its controller takes it, what is staged with what it stands for meanwhile", func(t *testing.T) {
		want(t, rows(read(t, "card"), v1+"Systems/1/Settings#/Oem/Synthetic/Mode", v1+"Systems/1/Settings#/Oem/Synthetic/Link",
			v1+"Systems/1#/Oem/Synthetic/Mode"),
			"Systems/1#/Oem/Synthetic/Mode bmc card.mode.active card",
			"Systems/1/Settings#/Oem/Synthetic/Link bmc card.link.active card",
			"Systems/1/Settings#/Oem/Synthetic/Mode bmc card.mode.active card",
			"Systems/1/Settings#/Oem/Synthetic/Mode bmc card.mode.pending card")
	})
	t.Run("a relayed controller's places are its own, and one whose firmware runs has none", func(t *testing.T) {
		m := machines.Named(t, "relay")
		n := servedMachine(t, m, bundleStep{Bundle: m.Bundles(t)[0]}, epoch).r.n
		want(t, rows(machineShown(t, n), v1+"UpdateService/FirmwareInventory/Board_0#/Version", v1+"Systems/1#/PowerState"),
			"Systems/1#/PowerState bmc host.power host",
			"UpdateService/FirmwareInventory/Board_0#/Version satellite relayctl.fw.active relayctl")
		behind := (&Node{behind: &emulatedBMC{id: "satellite"}}).presentationOf(n.model)
		if len(behind.Redfish) == 0 || slices.ContainsFunc(behind.Redfish,
			func(x operator.RedfishPlace) bool { return x.Controller != "bmc" }) {
			t.Errorf("with the relayed one's firmware running the places are %+v, want the bmc's", behind.Redfish)
		}
		m = machines.Named(t, "counted")
		n = servedMachine(t, m, bundleStep{Bundle: m.Bundles(t)[0]}, epoch).r.n
		if p := (&Node{bmc: &emulatedBMC{id: "bmc"}}).presentationOf(n.model); len(p.Redfish)+len(p.IPMI) != 0 {
			t.Errorf("with the bmc's firmware running it shows %d places and %d sensors", len(p.Redfish), len(p.IPMI))
		}
	})
}

// The answers hold what the document says, all of it and no more, and nothing of the computer that runs the node.
func TestMachineStructureAnswers(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../docs/reference/operator-api.json")
	testkit.Must(t, err)
	var doc map[string]any
	testkit.Must(t, json.Unmarshal(raw, &doc))
	below := func(v any, names ...string) any {
		for _, name := range names {
			v, _ = v.(map[string]any)[name]
		}
		return v
	}
	// documented is the answer of n at path, which it requires to be as the document says.
	documented := func(t *testing.T, n *Node, path string) string {
		t.Helper()
		text := adminOf(t, n, "GET", "/admin/v1/"+path)
		var answer any
		testkit.Must(t, json.Unmarshal([]byte(text), &answer))
		schema := below(doc, "paths", "/admin/v1/"+path, "get", "responses", "200", "content", "application/json", "schema")
		if schema == nil {
			t.Fatalf("the document has no answer of %s", path)
		}
		if at := unlike(doc, schema, answer); at != "" {
			t.Errorf("%s is not as the document says at %s", path, at)
		}
		return text
	}
	bare := modelServed(t, levelRig(t, "levels")).n // which has no link, signal, layout or sensor to list
	documented(t, bare, "machine/structure")
	documented(t, bare, "machine/presentation")
	cfg := madeRig(t)
	n := modelServed(t, cfg).n
	adminWant(t, n, 204, "POST", "/admin/v1/machine/remove", `{"component":"riser"}`)
	for _, path := range []string{"machine", "machine/changes", "machine/structure", "machine/presentation"} {
		text := documented(t, n, path)
		if !strings.Contains(text, "card1") {
			t.Errorf("%s tells nothing of the card", path)
		}
		for what, private := range map[string]string{"the token": cfg.AdminToken, "the roost's directory": cfg.Roost,
			"a directory of the test": os.TempDir(), "the API's address": n.AdminAddr().String()} {
			if private == "" || strings.Contains(text, private) {
				t.Errorf("%s holds %s, or there is none", path, what)
			}
		}
	}
}

// unlike is the place in v that is not as schema of doc says, "" for none.
func unlike(doc map[string]any, schema, v any) string {
	s, _ := schema.(map[string]any)
	if ref, ok := s["$ref"].(string); ok {
		all, _ := doc["components"].(map[string]any)["schemas"].(map[string]any)
		return unlike(doc, all[strings.TrimPrefix(ref, "#/components/schemas/")], v)
	}
	kinds, listed := s["type"].([]any)
	if !listed {
		kinds = []any{s["type"]}
	}
	kind := map[reflect.Kind]string{reflect.String: "string", reflect.Bool: "boolean", reflect.Float64: "integer",
		reflect.Slice: "array", reflect.Map: "object"}[reflect.ValueOf(v).Kind()]
	if !slices.Contains(kinds, any(kind)) {
		return "/ (a " + kind + ")"
	}
	switch v := v.(type) {
	case []any:
		for i, x := range v {
			if at := unlike(doc, s["items"], x); at != "" {
				return fmt.Sprintf("/%d%s", i, at)
			}
		}
	case map[string]any:
		props, _ := s["properties"].(map[string]any)
		need, _ := s["required"].([]any)
		for _, name := range need {
			if _, ok := v[name.(string)]; !ok {
				return fmt.Sprintf("/%v (left out)", name)
			}
		}
		for name, x := range v {
			if props[name] == nil {
				return "/" + name + " (not listed)"
			}
			if at := unlike(doc, props[name], x); at != "" {
				return "/" + name + at
			}
		}
	}
	return ""
}
