// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"cmp"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

// row is a number as a reader of the presentation has it: what has it, its name, its value and what of it is not as at first.
func row(x operator.MachineNumber) string {
	out := x.OwnerKind + " " + x.Owner + " " + x.Name + " " + x.Value
	switch {
	case x.Baseline == nil:
		out += " of no baseline"
	case *x.Baseline != x.Value:
		out += " was " + *x.Baseline
	}
	if x.Replaced {
		out += " replaced"
	}
	if x.Waiting {
		out += " waiting"
	}
	return out
}

func rowsShown(t *testing.T, n *Node) []string {
	t.Helper()
	var out []string
	for _, x := range machineShown(t, n).Numbers {
		out = append(out, row(x))
	}
	slices.Sort(out)
	return out
}

func wantRows(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s: the numbers are\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// asIdentity requires the presentation to have the numbers that machine/identity gives, by the names that it has for them. A
// resource may write one in another case.
func asIdentity(t *testing.T, what string, n *Node) {
	t.Helper()
	got := nodeapi.Numbers{Parts: map[string]map[string]string{}, Resources: map[string]map[string]string{}}
	for _, x := range machineShown(t, n).Numbers {
		if x.OwnerKind == operator.OwnedByPart {
			put(got.Parts, x.Owner, x.Name, x.Value)
			continue
		}
		if !slices.ContainsFunc(x.Places, func(p operator.NumberPlace) bool { return p.Name != "" }) {
			t.Errorf("%s: %+v is at no place that has a name for it", what, x)
		}
		for i, p := range x.Places {
			if i > 0 && x.Places[i-1] == p {
				t.Errorf("%s: %+v is there twice", what, p)
			}
			if p.Name != "" {
				put(got.Resources, p.Path, p.Name, strings.ToUpper(x.Value))
			}
			if p.Name != "" && x.Waiting {
				if got.Waiting == nil {
					got.Waiting = map[string]map[string][]string{x.Owner: {}}
				}
				got.Waiting[x.Owner][p.Path] = []string{p.Name}
			}
		}
	}
	want := toldNumbers(t, n)
	for _, named := range want.Resources {
		for name, text := range named {
			named[name] = strings.ToUpper(text)
		}
	}
	if want.Parts == nil {
		want.Parts = map[string]map[string]string{}
	}
	if want.Resources == nil {
		want.Resources = map[string]map[string]string{}
	}
	if len(want.Parts)+len(want.Resources) == 0 || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: the presentation has the numbers\n%+v\nand the identity\n%+v", what, got, want)
	}
}

// madeAnew are the digests of n's machine as if they were asked for first now, and what they are of.
func madeAnew(n *Node) (digests [2]string, structure operator.Structure) {
	mo := n.modelNow()
	structure = structureOf(mo.pl)
	return [2]string{digestOf(structure), digestOf(n.presentationOf(mo))}, structure
}

const (
	bmcMACWas = "02:00:5E:00:00:08"
	chsPart   = "machine node part-number CHS-100"
	crdPart   = "machine node part-number CRD-300"
	chsSerial = "part chassis serial SYN-CHS-0001"
	nic1Row   = "computer host mac 02:00:5E:00:10:01"
	nic2Row   = "computer host mac 02:00:5E:00:10:02"
	sysSerial = "computer host serial SYN-SYS-0001"
	sysUUID   = "computer host uuid " + unitUUID
	noSerial  = "controller bmc serial N/A"
)

// Each number of the hardware is there from the start on, once, with what has it, and what became of it since is beside its
// baseline. None of that is in the structure or in a digest.
func TestMachineNumbers(t *testing.T) {
	t.Parallel()
	r := partedRun(t)
	n := r.n
	digests, structure := madeAnew(n)
	if read := digestsRead(t, n); read != digests {
		t.Fatalf("the digests read are %v, want %v", read, digests)
	}
	rest := []string{chsPart, crdPart, chsSerial, nic1Row, nic2Row, sysSerial, sysUUID}
	is := func(what string, frozen bool, replaced []string, own ...string) {
		t.Helper()
		wantRows(t, what, rowsShown(t, n), slices.Concat(rest, own)...)
		p := machineShown(t, n)
		if p.Baseline.Frozen != frozen || !slices.Equal(p.Baseline.Replaced, replaced) {
			t.Errorf("%s: the baseline is %+v, want %t and %v", what, p.Baseline, frozen, replaced)
		}
		if state := adminRead[bodies.MachineState](t, n, "machine"); p.Seq != state.Seq || p.Life != state.Life {
			t.Errorf("%s: the presentation is of %d in life %d, want %d in %d", what, p.Seq, p.Life, state.Seq, state.Life)
		}
		asIdentity(t, what, n)
		now, made := madeAnew(n)
		if read := digestsRead(t, n); now != digests || read != digests || !reflect.DeepEqual(made, structure) {
			t.Errorf("%s: the digests are %v, and read as %v, want %v and the same structure", what, now, read, digests)
		}
	}
	act := func(name, body string) {
		t.Helper()
		adminWant(t, n, 204, "POST", "/admin/v1/machine/"+name, body)
	}
	const card, mac, setUp, given = "part card1 serial ", "controller bmc mac ", "02:00:5E:00:40:01", "02:00:5E:00:40:02"
	is("at first", false, nil, noSerial, card+"SYN-CRD-0001", mac+bmcMACWas)
	i := slices.IndexFunc(machineShown(t, n).Numbers, func(x operator.MachineNumber) bool { return x.Value == bmcMACWas })
	sameJSON(t, "the BMC's address", machineShown(t, n).Numbers[i], `{"name":"mac","owner":"bmc","ownerKind":"controller",`+
		`"value":"`+bmcMACWas+`","baseline":"`+bmcMACWas+`","keys":["q:`+nodetest.TheOnlyLAN+`#/MACAddress","q:`+
		nodetest.TheOnlyLAN+`#/PermanentMACAddress"],"places":[{"path":"`+nodetest.TheOnlyLAN+
		`","pointer":"/MACAddress","name":"mac"},{"path":"`+nodetest.TheOnlyLAN+`","pointer":"/PermanentMACAddress"}]}`)

	patched(t, r, ofResource(nodetest.TheOnlyLAN, "mac", setUp))
	is("set up", false, nil, noSerial, card+"SYN-CRD-0001", mac+setUp)
	act("baseline", `{}`)
	is("settled", true, nil, noSerial, card+"SYN-CRD-0001", mac+setUp)
	patched(t, r, ofResource(nodetest.TheOnlyLAN, "mac", given))
	is("given another", true, nil, noSerial, card+"SYN-CRD-0001", mac+given+" was "+setUp)
	act("replace", `{"component":"card1","serial":"SYN-CRD-0009"}`)
	const other = card + "SYN-CRD-0009 was SYN-CRD-0001 replaced"
	is("the card swapped", true, []string{"card1"}, noSerial, other, mac+given+" was "+setUp)

	act("replace", theBMC)
	boots(t, n)
	drawn := nodetest.ShownText(t, r, nodetest.TheOnlyLAN, "/MACAddress")
	swapped := []string{noSerial + " replaced", other, mac + drawn + " was " + setUp + " replaced"}
	is("the BMC swapped", true, []string{"bmc", "card1"}, swapped...)
	act("remove", theBMC)
	is("the BMC out", true, []string{"bmc", "card1"}, swapped...)
	act("reseat", theBMC)
	boots(t, n)

	other2 := partedRun(t)
	adminWant(t, other2.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, n))
	n = other2.n
	is("restored in another run", true, []string{"bmc", "card1"}, swapped...)
	n = r.n

	act("baseline", `{"again":true}`)
	is("taken as the first", true, nil, noSerial, card+"SYN-CRD-0009", mac+drawn)
}

// The numbers are those of machine/identity on machines of every sort, and at another bundle.
func TestMachineNumbersOfOthers(t *testing.T) {
	t.Parallel()
	t.Run("a card of two ports, whose numbers its rows and others show", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "integrity", secondPort()...))
		asIdentity(t, "at first", r.n)
		patched(t, r, ofResource(nicPort, "mac", "02:00:5E:00:50:01"))
		asIdentity(t, "given an address", r.n)
	})
	t.Run("a relayed controller has its own", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "relay", boardNIC()...))
		asIdentity(t, "at first", r.n)
		if got := rowsShown(t, r.n); !slices.ContainsFunc(got, func(x string) bool {
			return strings.HasSuffix(x, " mac "+firstAt) && strings.HasPrefix(x, "controller ") && !strings.Contains(x, " bmc ")
		}) {
			t.Errorf("none of %v is the relayed controller's", got)
		}
	})
	t.Run("the first address given back in another notation is not another", func(t *testing.T) {
		r := partedRun(t)
		adminWant(t, r.n, 204, "POST", baselineAt, `{}`)
		for _, mac := range []string{"02:00:5e:00:40:01", strings.ToLower(bmcMACWas)} {
			patched(t, r, ofResource(nodetest.TheOnlyLAN, "mac", mac))
		}
		if got := rowsShown(t, r.n); !slices.Contains(got, "controller bmc mac "+bmcMACWas) {
			t.Errorf("the numbers are %v", got)
		}
	})
	t.Run("one that two places show by rows of their own is one, and an empty one is none", func(t *testing.T) {
		const now, first = bmcNIC + "#/MACAddress", bmcNIC + "#/PermanentMACAddress"
		r := modelServed(t, levelRig(t, "counted", append(boarded(), machines.Replace(countedFile, "SerialNumber: N/A",
			"SerialNumber: SYN-SYS-0001"), machines.Replace(countedFile, "PartNumber: CHS-100", `PartNumber: ""`),
			machines.Replace(countedSet, "stated:\n", `stated:
  - {at: "`+now+`", source: "q:`+now+`"}
  - {at: "`+first+`", source: "q:`+first+`"}
`))...))
		none := strings.TrimSuffix(chsPart, "CHS-100")
		if got := rowsShown(t, r.n); !slices.Contains(got, sysSerial) || slices.ContainsFunc(got, func(x string) bool {
			return strings.HasPrefix(x, "controller bmc serial") || strings.HasPrefix(x, none+" ")
		}) {
			t.Errorf("the numbers are %v", got)
		}
		asIdentity(t, "at first", r.n)
	})
	t.Run("another bundle has the numbers and the baseline of before", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "levels", carded()...))
		const was = "part card1 serial SYN-CRD-0001"
		for _, at := range []string{"b1", "b2", "b1"} {
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+at+`"}`)
			asIdentity(t, at, r.n)
			if got := rowsShown(t, r.n); !slices.Contains(got, was) {
				t.Errorf("%s has %v", at, got)
			}
		}
		adminWant(t, r.n, 204, "POST", baselineAt, `{}`)
		patched(t, r, `{"parts":{"card1":{"serial":"SYN-CRD-0002"}}}`)
		for _, at := range []string{"b2", "b1"} {
			before, _ := madeAnew(r.n)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+at+`"}`)
			asIdentity(t, at+" with another", r.n)
			if got := rowsShown(t, r.n); !slices.Contains(got, "part card1 serial SYN-CRD-0002 was SYN-CRD-0001") {
				t.Errorf("%s has %v", at, got)
			}
			if after, _ := madeAnew(r.n); after[0] != before[0] {
				t.Errorf("%s has another structure", at)
			}
		}
	})
	t.Run("what is stated for the start is the baseline, and in no digest", func(t *testing.T) {
		stated, _ := boardGiven()
		cfg := levelRig(t, "counted", boarded()...)
		nodes, err := cfg.Bind(t, Replicas{Count: 1, Stated: given{1: stated}}, clock.NewDriven(epoch))
		testkit.Must(t, err)
		nodetest.Serving(t, nodes[0])
		plain := modelServed(t, levelRig(t, "counted", boarded()...)).n
		asIdentity(t, "stated", nodes[0])
		got := rowsShown(t, nodes[0])
		if slices.Equal(got, rowsShown(t, plain)) || slices.ContainsFunc(got, func(x string) bool {
			return strings.Contains(x, " was ")
		}) {
			t.Errorf("the numbers are %v", got)
		}
		if a, b := digestsRead(t, nodes[0]), digestsRead(t, plain); a != b {
			t.Errorf("the digests are %v, and of one with the capture's numbers %v", a, b)
		}
	})
	t.Run("an address that a client wrote over it is not the hardware's", func(t *testing.T) {
		at := nodetest.TheOnlyLAN
		r := modelServed(t, levelRig(t, "counted", settable()...))
		if got := r.Fetch(t, "PATCH", at, `{"MACAddress":"02:00:5E:00:70:01"}`); got.Status/100 != 2 {
			t.Fatalf("a client's PATCH = %d", got.Status)
		}
		shows(t, "set by a client", r, map[string]string{at + "#/MACAddress": "02:00:5E:00:70:01"})
		if got := rowsShown(t, r.n); !slices.Contains(got, "controller bmc mac "+bmcMACWas) {
			t.Errorf("the numbers are %v", got)
		}
	})
}

// A number that a firmware has of its own is not there, and one that it gets from its next start on says so until then.
func TestMachineNumbersOfFirmware(t *testing.T) {
	t.Parallel()
	cfg, p := emuRig(t, true, emuManager()...)
	cfg.GraphQL = true
	e, _ := emuUp(t, cfg, p)
	digests, _ := madeAnew(e.n)
	of := func(waits bool) {
		t.Helper()
		asIdentity(t, fmt.Sprint("waiting: ", waits), e.n)
		got := answerTo(t, e.n, `{machine {numbers {value waiting}}}`).Data.Machine["numbers"].([]any)
		if !slices.ContainsFunc(got, func(x any) bool {
			return maps.Equal(x.(map[string]any), map[string]any{"value": cmp.Or(map[bool]string{true: nextAt}[waits], firstAt),
				"waiting": waits})
		}) {
			t.Errorf("waiting %t: the answer has %v", waits, got)
		}
		if now, _ := madeAnew(e.n); now != digests {
			t.Errorf("waiting %t: the digests are %v, want %v", waits, now, digests)
		}
	}
	of(false)
	adminWant(t, e.n, 200, "PATCH", identityAt, ofResource(emuNIC, "mac", nextAt))
	of(true)
	adminWant(t, e.n, 200, "PATCH", identityAt, ofResource(emuNIC, "mac", firstAt))
	of(false)
}
