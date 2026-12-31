// SPDX-License-Identifier: BSD-3-Clause

package graph

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/api/gqlguard"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

// largest is a machine larger than any platform so far: 3000 keys, 5000 places of Redfish, 500 sensors of IPMI, and
// 400 PCI functions, and 2000 numbers of its hardware.
func largest() Machine {
	m := all()
	s := operator.Structure{Computers: m.Structure.Computers, Controllers: m.Structure.Controllers}
	state := []bodies.MachineValue{{Key: "host.power", Value: text("on")}}
	feeds := []string{}
	var functions []operator.PCIFunction
	for i := range 200 {
		part := fmt.Sprintf("part%03d", i)
		feeds = append(feeds, part)
		c := operator.StructureComponent{Component: part, Kind: "card", Board: fmt.Sprintf("part%03d", i/10), Parent: "host",
			Firmware: []string{"boot", "fw"}}
		s.Components = append(s.Components, c)
		s.Links = append(s.Links, operator.StructureLink{Component: part, Width: 16})
		for j := range 5 {
			id := fmt.Sprintf("%s.temperature%d", part, j)
			s.Signals = append(s.Signals, operator.StructureSignal{Signal: id, Owner: part, Kind: "temperature"})
			state = append(state, bodies.MachineValue{Key: "q:" + id, Value: text("41.5")})
		}
		for j := range 10 {
			key := fmt.Sprintf("%s.firmware%d.active", part, j)
			state = append(state, bodies.MachineValue{Key: key, Value: text("1.2.3.4-5")})
		}
		for j := range 2 {
			functions = append(functions, operator.PCIFunction{Address: fmt.Sprintf("0000:%02x:00.%d", i, j), Component: part,
				Root: "0000:00", Class: "030200", ID: "aaaa:0001"})
		}
	}
	s.Power = []operator.StructureSource{{Source: "feed-a", External: true, Feeds: feeds}, {Source: "feed-b", Feeds: feeds}}
	p := operator.MachinePresentation{PCI: []operator.PCILayout{{Computer: "host", Functions: functions}}}
	owner := map[string]string{"host.power": "host"}
	for i := range 5000 {
		key := state[1+i%(len(state)-1)].Key
		at := strings.Index(key, "part")
		owner[key] = key[at : at+7]
		p.Redfish = append(p.Redfish, operator.RedfishPlace{Controller: "bmc", Key: key, Owner: owner[key],
			Path:    fmt.Sprintf("/redfish/v1/Chassis/Baseboard_%d/Sensors/Baseboard_%d_Temperature_%d", i%200, i%200, i),
			Pointer: "/Oem/Synthetic/Reading"})
		if i%10 == 0 {
			p.IPMI = append(p.IPMI, operator.IPMISensor{Controller: "bmc", Sensor: i % 255, Name: "Part Temp", Key: key,
				Owner: owner[key]})
		}
	}
	m.Structure, m.State = s, state
	m.Owner = func(key string) string { return owner[key] }
	m.Presentation = func() operator.MachinePresentation { return p }
	var numbers []operator.MachineNumber
	for i := range 2000 {
		at := fmt.Sprintf("/redfish/v1/Chassis/Baseboard_%d/Devices/Device_%d", i%200, i)
		numbers = append(numbers, operator.MachineNumber{Name: "serial", Owner: "node", OwnerKind: "machine",
			Value: fmt.Sprintf("SN-%08d", i+i%2), Baseline: text(fmt.Sprintf("SN-%08d", i)),
			Keys:   []string{"q:" + at + "#/SerialNumber"},
			Places: []operator.NumberPlace{{Path: at, Pointer: "/SerialNumber", Name: "serial"}}})
	}
	m.Numbers = func() []operator.MachineNumber { return numbers }
	return m
}

func copies(n int, one string) (all string) {
	for i := range n {
		all += fmt.Sprintf("z%d: %s ", i, one)
	}
	return all
}

// dearest are questions about the largest machine that ask for almost as much as they may, each dear in another way.
var dearest = map[string]string{
	"every key":            "{machine {" + copies(4, "state {key value validity owner {__typename}}") + "}}",
	"every place":          "{machine {" + copies(2, "redfish {path pointer key}") + "}}",
	"places by many names": "{machine {redfish {" + copies(4, "path") + "}}}",
	"what places show": "{machine {redfish {path pointer key state {key value} signal {signal kind} " +
		"owner {... on Component {kind}} controller {controller}}}}",
	"names of types": "{machine {" + copies(5, "redfish {...T}") + "}} fragment T on RedfishPlace {" +
		copies(4, "__typename") + "}",
	"all of it at once": "{machine {computers {computer} controllers {controller} components {component kind board {component} " +
		"parent {__typename} firmware} links {component {component} width} power {source feeds {component}} " +
		"signals {signal kind} state {key value validity} functions {address id component {component}} " +
		"redfish {path pointer key} ipmi {sensor name key}}}",
	"round by round": "{machine {redfish {...T owner {...U} state {...V redfish {...T}}}}} fragment T on RedfishPlace {" +
		"key} fragment V on StateValue {" + copies(6, "__typename") + "} fragment U on Component {" +
		copies(5, "__typename") + "}",
	"every number": "{machine {" + copies(2, "numbers {name value baseline replaced keys owner {__typename} "+
		"places {path name}}") + "}}",
	"nulls": "{machine {" + copies(9, "state {validity}") + "}}",
	"round and round": "{machine {power {feeds {fedBy {source} functions {id} link {width} " +
		"state {key value} signals {signal}}} redfish {path}}}",
}

// Such a machine can be asked for everything of one sort at once, and the limits stop little more than that.
func TestTheLargestMachineCanBeAsked(t *testing.T) {
	m := largest()
	for name, question := range dearest {
		if _, err := Ask(t.Context(), m, question, "", nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, question := range map[string]string{
		"more keys than may be visited": "{machine {" + copies(11, "state {validity}") + "}}",
		"long texts by more names":      "{machine {redfish {" + copies(6, "path") + "}}}",
		"names of types by more names": strings.Replace(dearest["names of types"], "Place {",
			"Place {a: __typename b: __typename ", 1),
	} {
		if data, err := Ask(t.Context(), m, question, "", nil); data != nil || !errors.Is(err, gqlguard.ErrMuch) {
			t.Errorf("%s: %d bytes and %v", name, len(data), err)
		}
	}
}

func BenchmarkDearest(b *testing.B) {
	m := largest()
	for name, question := range dearest {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Ask(b.Context(), m, question, "", nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
