// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/lanvalue"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// judging is a family's code that judges every value alike and has the machine do nothing.
type judging Verdict

func (judging) Act(string, []Property, machine.Instant) machine.Act      { return nil }
func (judging) Shown(string, []byte, machine.Instant) []Property         { return nil }
func (judging) Action(string, []Property, machine.Instant) ActionOutcome { return ActionOutcome{} }
func (j judging) Check(string, Property, machine.Instant) Verdict        { return Verdict(j) }
func (judging) Sole(string, []Property) (sole, other string)             { return "", "" }

func (judging) Form(string, string, []Property, machine.Instant) ActionOutcome {
	return ActionOutcome{}
}

func addressAt(path string, settable bool) []LANParameter {
	return []LANParameter{{Key: "address", Number: ipmi.LANAddress, Stated: true, Data: lanvalue.Default(ipmi.LANAddress),
		At: []Place{{path, "/Address"}}, Settable: settable}}
}

// A Set of a bound place that the family's code refuses is a value that is not taken, and one that the machine refuses is the
// state's. Where the writes of a resource land in its settings object, its own places cannot be set.
func TestLANByPatch(t *testing.T) {
	src := tree{boundsPath: {Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}},
		Body: []byte(`{"Address":"192.0.2.1"}`)}}
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	with := func(v Verdict, settings map[string]string, settable bool) (*Sim, error) {
		return New(src, testErrs, machinetest.New(clk, nil), clk, WithBootTime("bmc", 0),
			WithWrites(Writes{Forms: writeForms(), Behaviour: judging(v), Settings: settings,
				Properties: map[Place]WriteRule{{boundsPath, "/Address"}: {Class: WriteBound}}}),
			WithSessions(Sessions{Seed: []byte("lan"), Profile: logRules}),
			WithIPMI(IPMISettings{LANParameters: addressAt(boundsPath, settable)}))
	}
	for v, want := range map[Verdict]error{Passed: ipmitable.ErrState, NotInList: ipmitable.ErrField} {
		s, err := with(v, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		i := s.IPMITable(t.Context(), func() error { return nil })
		if err := i.SetLANParameter(ipmi.LANAddress, []byte{192, 0, 2, 2}); !errors.Is(err, want) {
			t.Errorf("under the verdict %d: %v, want %v", v, err, want)
		}
	}
	staged := map[string]string{boundsPath: boundsPath + "/Settings"}
	for settable, want := range map[bool]error{true: ErrLANSettable, false: nil} {
		if _, err := with(Passed, staged, settable); !errors.Is(err, want) {
			t.Errorf("with a settings object, settable %v: %v, want %v", settable, err, want)
		}
	}
}

// portSim is a controller of one interface, whose writes are ruled as rules, its parameters placed there, and whether each is
// settable. A row shows the power at each of rows.
func portSim(body string, rules map[string]WriteClass, b Behaviour, rows []string, params ...LANParameter) (*Sim, error) {
	src := tree{boundsPath: {Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}}, Body: []byte(body)}}
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	places := map[Place]WriteRule{}
	for pointer, class := range rules {
		places[Place{boundsPath, pointer}] = WriteRule{Class: class}
	}
	return New(src, testErrs, machinetest.New(clk, nil), clk, WithBootTime("bmc", 0),
		WithWrites(Writes{Forms: writeForms(), Behaviour: b, Properties: places}),
		WithBinding(Binding{At: func(string) (out []BoundProperty) {
			for _, pointer := range rows {
				out = append(out, BoundProperty{Pointer: pointer, Key: "power", Kind: Text})
			}
			return out
		}}), WithSessions(Sessions{Seed: []byte("lan"), Profile: logRules}), WithIPMI(IPMISettings{LANParameters: params}))
}

func settableAt(pointers ...string) LANParameter {
	p := LANParameter{Key: "address", Number: ipmi.LANAddress, Stated: true, Data: lanvalue.Default(ipmi.LANAddress),
		Settable: true}
	if len(pointers) == 2 {
		p.Key, p.Number, p.Data = "vlan", ipmi.LANVLAN, lanvalue.Default(ipmi.LANVLAN)
	}
	for _, pointer := range pointers {
		p.At = append(p.At, Place{boundsPath, pointer})
	}
	return p
}

// A place may be set where the store can hold what a Set keeps of it: that value, or the whole of the outermost array that it
// is in, without white space. What was set then is in the store, which the controller takes back.
func TestLANSettable(t *testing.T) {
	const address = `{"Address":"192.0.2.1"`
	deep := func(arrays int) string {
		return `{"List":[` + address + `,"Deep":` + strings.Repeat("[", arrays) + strings.Repeat("]", arrays) + `}]}`
	}
	long := func(size int) string {
		array := `[` + address + `,"Note":""}]`
		return `{"List":` + strings.Replace(array, `""`, `"`+strings.Repeat("a", size-len(array))+`"`, 1) + `}`
	}
	list := map[string]WriteClass{"/List": WriteStored}
	plain := map[string]WriteClass{"/Port/Address": WriteStored}
	const port, first = `{"Port":` + address + `}}`, "/List/0/Address"
	for _, c := range []struct {
		name, body string
		rules      map[string]WriteClass
		rows       []string
		at         []string
		kept       string // what a Set of 192.0.2.2, or of VLAN 43, stores, "" where the place is not settable
	}{
		{"an array as deep as a write may be", deep(5), list, nil, []string{first},
			"/List=" + `[{"Address":"192.0.2.2","Deep":[[[[[]]]]]}]`},
		{"a deeper one", deep(6), list, nil, []string{first}, ""},
		{"an array past the most bytes", long(maxValue + 1), list, nil, []string{first}, ""},
		{"a short array in white space", `{"List":[` + strings.Repeat(" \n", maxValue) + address + " } ]}", list, nil,
			[]string{first}, "/List=" + `[{"Address":"192.0.2.2"}]`},
		{"an array in an array", `{"List":[{"Inner":[` + address + `}]}]}`, list, nil, []string{"/List/0/Inner/0/Address"},
			"/List=" + `[{"Inner":[{"Address":"192.0.2.2"}]}]`},
		{"a VLAN in an array", `{"List":[{"Id":7,"On":false}]}`, list, nil, []string{"/List/0/Id", "/List/0/On"},
			"/List=" + `[{"Id":43,"On":true}]`},
		{"a null whose allowable values are listed", `{"Port":{"Address":null,"Address@Redfish.AllowableValues":["192.0.2.2"]}}`,
			plain, nil, []string{"/Port/Address"}, `/Port/Address="192.0.2.2"`},
		{"a row at another place", port, plain, []string{"/Port/Addr"}, []string{"/Port/Address"}, `/Port/Address="192.0.2.2"`},
		{"a row at it", port, plain, []string{"/Port/Address"}, []string{"/Port/Address"}, ""},
		{"a row above it", port, plain, []string{"/Port"}, []string{"/Port/Address"}, ""},
		{"a row below it", `{"Port":{"Address":null}}`, plain, []string{"/Port/Address/Text"}, []string{"/Port/Address"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := settableAt(c.at...)
			s, err := portSim(c.body, c.rules, nil, c.rows, p)
			if c.kept == "" {
				if !errors.Is(err, ErrLANSettable) {
					t.Errorf("the place: %v, want %v", err, ErrLANSettable)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			i := s.IPMITable(t.Context(), func() error { return nil })
			data := map[uint8][]byte{ipmi.LANAddress: {192, 0, 2, 2}, ipmi.LANVLAN: {43, 0x80}}[p.Number]
			if err := i.SetLANParameter(p.Number, data); err != nil {
				t.Errorf("the Set: %v", err)
			}
			d := s.Save()
			if len(d.Store) != 1 || d.Store[0].Pointer+"="+string(d.Store[0].Value) != c.kept {
				t.Errorf("the store holds %s, want %s", d.Store, c.kept)
			}
			if _, err := s.Prepare(d); err != nil {
				t.Errorf("the controller takes not back what was set: %v", err)
			}
		})
	}
}

// A place that the machine takes may be set under a row that shows it.
func TestLANBoundUnderRow(t *testing.T) {
	if _, err := portSim(`{"Address":"192.0.2.1"}`, map[string]WriteClass{"/Address": WriteBound}, nil, []string{"/Address"},
		settableAt("/Address")); err != nil {
		t.Error(err)
	}
}

// showing is a family's code that shows a value in an array.
type showing struct {
	judging
	value string
}

func (s showing) Shown(string, []byte, machine.Instant) []Property {
	return []Property{{Pointer: "/List/0/Deep", Value: json.RawMessage(s.value)}}
}

// What the family shows in an array may leave it one that no PATCH could give, which no Set then stores.
func TestLANUnstorable(t *testing.T) {
	for value, want := range map[string]error{`[]`: nil, strings.Repeat("[", 6) + strings.Repeat("]", 6): ipmitable.ErrState} {
		s, err := portSim(`{"List":[{"Address":"192.0.2.1","Deep":[]}]}`, map[string]WriteClass{"/List": WriteStored},
			showing{value: value}, nil, settableAt("/List/0/Address"))
		if err != nil {
			t.Fatal(err)
		}
		i := s.IPMITable(t.Context(), func() error { return nil })
		if err := i.SetLANParameter(ipmi.LANAddress, []byte{192, 0, 2, 2}); !errors.Is(err, want) {
			t.Errorf("a Set beside %s: %v, want %v", value, err, want)
		}
		if stored := len(s.Save().Store); stored != map[bool]int{true: 1}[want == nil] {
			t.Errorf("a Set beside %s stores %d values", value, stored)
		}
	}
}

// counting is a family's code that counts the writes it has the machine do.
type counting struct {
	judging
	acts *int
}

func (c counting) Act(string, []Property, machine.Instant) machine.Act { *c.acts++; return nil }

// A Set of a place whose member is left out, as the machine's value cannot be read for now, goes to the machine as a PATCH does.
func TestLANOmitted(t *testing.T) {
	src := tree{boundsPath: {Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}},
		Body: []byte(`{"Address":"192.0.2.1"}`)}}
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	unread := map[statekey.Key]machine.Value{"address": {Text: "192.0.2.1", Validity: machine.Unpowered}}
	acts := 0
	s, err := New(src, testErrs, machinetest.New(clk, unread), clk, WithBootTime("bmc", 0),
		WithWrites(Writes{Forms: writeForms(), Behaviour: counting{judging(Passed), &acts},
			Properties: map[Place]WriteRule{{boundsPath, "/Address"}: {Class: WriteBound}}}),
		WithBinding(Binding{At: func(string) []BoundProperty {
			return []BoundProperty{{Pointer: "/Address", Key: "address", Kind: Text,
				Invalid: profile.Invalid{Reading: profile.Omitted}}}
		}}),
		WithSessions(Sessions{Seed: []byte("lan"), Profile: logRules}),
		WithIPMI(IPMISettings{LANParameters: addressAt(boundsPath, true)}))
	if err != nil {
		t.Fatal(err)
	}
	if body := string(s.foundAt(boundsPath, Live(s.m.View()))); body != "{}" {
		t.Fatalf("the resource is %s, want its member left out", body)
	}
	i := s.IPMITable(t.Context(), func() error { return nil })
	if err := i.SetLANParameter(ipmi.LANAddress, []byte{192, 0, 2, 2}); !errors.Is(err, ipmitable.ErrState) || acts != 1 {
		t.Errorf("the Set: %v after %d acts, want the machine's refusal, %v", err, acts, ipmitable.ErrState)
	}
}

// A Set of a place in a resource that the family drops for now has nothing to hold it.
func TestLANDropped(t *testing.T) {
	src := tree{boundsPath: {Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}},
		Body: []byte(`{"Address":"192.0.2.1","Power":"On"}`)}}
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	for validity, want := range map[machine.Validity]error{machine.Valid: nil, machine.Unpowered: ipmitable.ErrGone} {
		power := machine.Value{Text: "On", Validity: validity}
		s, err := New(src, testErrs, machinetest.New(clk, map[statekey.Key]machine.Value{"power": power}), clk,
			WithBootTime("bmc", 0),
			WithWrites(Writes{Forms: writeForms(),
				Properties: map[Place]WriteRule{{boundsPath, "/Address"}: {Class: WriteStored}}}),
			WithBinding(Binding{Drops: true, At: func(string) []BoundProperty {
				return []BoundProperty{{Pointer: "/Power", Key: "power", Kind: Text,
					Invalid: profile.Invalid{Resource: profile.Dropped}}}
			}}),
			WithSessions(Sessions{Seed: []byte("lan"), Profile: logRules}),
			WithIPMI(IPMISettings{LANParameters: addressAt(boundsPath, true)}))
		if err != nil {
			t.Fatal(err)
		}
		i := s.IPMITable(t.Context(), func() error { return nil })
		if err := i.SetLANParameter(ipmi.LANAddress, []byte{192, 0, 2, 2}); !errors.Is(err, want) {
			t.Errorf("by a row that is %v: %v, want %v", validity, err, want)
		}
	}
}

// The interface of a default is the first that the manager lists, and neither it nor a stated place is a captured failure.
func TestLANInterface(t *testing.T) {
	const manager, list = "/redfish/v1/Managers/1", "/redfish/v1/Managers/1/EthernetInterfaces"
	port := func(status int, address string) Resource {
		return Resource{Status: status, Body: []byte(`{"IPv4Addresses":[{"Address":"` + address + `"}]}`)}
	}
	for status, want := range map[int][]byte{200: {192, 0, 2, 1}, 500: make([]byte, 4)} {
		src := tree{manager: {Status: 200, Body: []byte(`{"EthernetInterfaces":{"@odata.id":"` + list + `"}}`)},
			list: {Status: 200, Body: []byte(`{"Members":[{"@odata.id":"` + list + `/b"},{"@odata.id":"` + list +
				`/a"}]}`)},
			list + "/b": port(status, "192.0.2.1"), list + "/a": port(200, "192.0.2.9")}
		clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
		with := func(p LANParameter) (*Sim, error) {
			return New(src, testErrs, machinetest.New(clk, nil), clk, WithBootTime("bmc", 0),
				WithWrites(Writes{Forms: writeForms(), Manager: manager}),
				WithSessions(Sessions{Seed: []byte("lan"), Profile: logRules}),
				WithIPMI(IPMISettings{LANParameters: []LANParameter{p}}))
		}
		address := LANParameter{Key: "address", Number: ipmi.LANAddress, Data: lanvalue.Default(ipmi.LANAddress)}
		s, err := with(address)
		if err != nil {
			t.Fatal(err)
		}
		got := s.IPMITable(t.Context(), func() error { return nil }).LANParameters()[ipmi.LANAddress].Data
		if !bytes.Equal(got, want) {
			t.Errorf("a first interface of status %d: the address is %v, want %v", status, got, want)
		}
		address.Stated, address.At = true, []Place{{list + "/b", "/IPv4Addresses/0/Address"}}
		if _, err := with(address); errors.Is(err, ErrLANPlace) != (status != 200) {
			t.Errorf("a place stated in an interface of status %d: %v", status, err)
		}
	}
}

// A restore ends the IPMI sessions as turning IPMI over LAN off does, whichever way the controller came to be off.
func TestRestoreEndsSessionsOfSwitchedOff(t *testing.T) {
	at := Place{boundsPath, "/Enabled"}
	place := func(on string) []StoredValue { return []StoredValue{{Place: at, Value: []byte(on)}} }
	for _, c := range []struct {
		name         string
		taken, now   string // the switch in the snapshot, and when it is restored
		wantOn       bool
		wantEnded    uint64
		wantEndedNow uint64
	}{
		{"switched off by the snapshot", "false", "true", false, 2, 1},
		{"switched on both before and after", "true", "true", true, 0, 0},
		{"switched on by the snapshot", "true", "false", true, 1, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := tree{boundsPath: {Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}},
				Body: []byte(`{"Enabled":true}`)}}
			clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
			s, err := New(src, testErrs, machinetest.New(clk, nil), clk, WithBootTime("bmc", 0),
				WithWrites(Writes{Forms: writeForms(), Behaviour: judging(Passed),
					Properties: map[Place]WriteRule{at: {Class: WriteStored}}}),
				WithSessions(Sessions{Seed: []byte("lan"), Profile: logRules}), WithIPMI(IPMISettings{LAN: at}))
			if err != nil {
				t.Fatal(err)
			}
			set := func(on string) {
				s.wmu.Lock()
				defer s.wmu.Unlock()
				s.put(place(on))
			}
			set(c.taken)
			d := s.Save()
			set(c.now)
			if _, ended := s.IPMILAN(); ended != c.wantEndedNow {
				t.Fatalf("setting the switch to %s ended %d times, want %d", c.now, ended, c.wantEndedNow)
			}
			p, err := s.Prepare(d)
			if err != nil {
				t.Fatal(err)
			}
			s.Commit(p)
			if on, ended := s.IPMILAN(); on != c.wantOn || ended != c.wantEnded {
				t.Errorf("after the restore IPMI over LAN is %t and the sessions have ended %d times, want %t and %d",
					on, ended, c.wantOn, c.wantEnded)
			}
		})
	}
}
