// SPDX-License-Identifier: BSD-3-Clause

package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/graph-gophers/graphql-go/ast"
	"github.com/sineferro/libhootl/api/gqlguard"
	"github.com/sineferro/libhootl/testing/update"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

func text(s string) *string { return &s }

// all is a machine with something of every type of the schema, and of every edge.
func all() Machine {
	return Machine{
		Moment: operator.Moment{Life: 2, Seq: 7, Now: time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)},
		Structure: operator.Structure{
			Computers: []operator.StructureComputer{{Computer: "dpu"}, {Computer: "host"}},
			Controllers: []operator.StructureController{{Controller: "bmc", Computer: "host", Component: "chip1"},
				{Controller: "satellite", Computer: "host", From: "bmc"}},
			Components: []operator.StructureComponent{
				{Component: "card1", Kind: "card", Class: "wide", Board: "riser", Parent: "host",
					Firmware: []string{"boot", "fw"},
					Choices: []operator.StructureChoice{{Choice: "link", Values: []string{"on", "off"}},
						{Choice: "mode", Values: []string{"Smart", "Plain"}}}},
				{Component: "chip1", Kind: "chip", Board: "card1", Parent: "card1"},
				{Component: "psu1", Kind: "psu"},
				{Component: "riser", Kind: "riser"}},
			Links: []operator.StructureLink{{Component: "card1", Width: 16}, {Component: "chip1", Width: 4}},
			Power: []operator.StructureSource{{Source: "feed-a", External: true, Feeds: []string{"psu1"}},
				{Source: "rail", Feeds: []string{"card1", "psu1"}}, {Source: "spare", Feeds: []string{}}},
			Signals: []operator.StructureSignal{{Signal: "card1.load0", Owner: "card1", Input: true},
				{Signal: "card1.temp0", Owner: "card1", Kind: "temperature"},
				{Signal: "host.draw0", Owner: "host", Kind: "power"}},
		},
		State: []bodies.MachineValue{{Key: "card1.link-width", Value: text("16")}, {Key: "f:chip1.absent", Value: text("")},
			{Key: "host.power", Value: text("on")}, {Key: "i:card1.load0", Value: text("7")},
			{Key: "node.power", Value: text("main")},
			{Key: "q:/a/place", Value: text("1")}, {Key: "q:/redfish/v1/Managers/1#/MACAddress", Value: text("02:01")},
			{Key: "q:card1.serial", Value: text("S2")}, {Key: "q:card1.load0", Value: text("7")},
			{Key: "q:card1.temp0", Validity: "unpowered"}, {Key: "q:host.draw0", Value: text("900")}},
		Owner: func(key string) string {
			for _, name := range []string{"card1", "chip1", "host", "node"} {
				if strings.HasPrefix(strings.TrimLeft(key, "fiq:"), name+".") {
					return name
				}
			}
			return ""
		},
		Digests: func() (string, string) { return "ab", "cd" },
		Baseline: func() operator.MachineBaseline {
			return operator.MachineBaseline{Frozen: true, Replaced: []string{"card1"}}
		},
		Numbers: func() []operator.MachineNumber {
			return []operator.MachineNumber{
				{Name: "mac", Owner: "bmc", OwnerKind: "controller", Value: "02:01", Baseline: text("02:00"), Waiting: true,
					Keys: []string{"q:/redfish/v1/Managers/1#/MACAddress", "q:/redfish/v1/Managers/1#/PermanentMACAddress"},
					Places: []operator.NumberPlace{{Path: "/redfish/v1/Managers/1", Pointer: "/MACAddress", Name: "mac"},
						{Path: "/redfish/v1/Managers/1", Pointer: "/PermanentMACAddress"}}},
				{Name: "serial", Owner: "card1", OwnerKind: "part", Value: "S2", Baseline: text("S1"), Replaced: true,
					Keys:   []string{"q:card1.serial"},
					Places: []operator.NumberPlace{{Path: "/redfish/v1/Chassis/1", Pointer: "/SerialNumber", Name: "serial"}}},
				{Name: "part-number", Owner: "card1", OwnerKind: "part", Value: "P", Replaced: true,
					Keys: []string{"q:card1.part-number"}},
				{Name: "uuid", Owner: "host", OwnerKind: "computer", Value: "u", Baseline: text("u"),
					Keys: []string{"q:/redfish/v1/Systems/1#/UUID"}},
				{Name: "serial", Owner: "node", OwnerKind: "machine", Value: "N/A", Baseline: text(""),
					Keys: []string{"q:/redfish/v1/Chassis/2#/SerialNumber"}}}
		},
		Alarms: func() []bodies.Alarm {
			return []bodies.Alarm{
				{Name: "hot", AlarmRule: bodies.AlarmRule{When: bodies.AlarmCause{Past: "card{i}.temp0.{limit*}"}, For: "30s",
					Health: &bodies.AlarmHealth{Of: "card{i}", Is: "critical"}, Log: []bodies.AlarmLog{{In: "sel"}, {In: "own"}}},
					Of: "platform", Changed: true},
				{Name: "out", AlarmRule: bodies.AlarmRule{When: bodies.AlarmCause{Key: "{c*}.power", Is: "off"},
					Enabled: new(false)}, Of: "operator"}}
		},
		AlarmParts: func(alarm int) []bodies.AlarmPart {
			at := time.Date(2026, 3, 4, 11, 0, 0, 5e8, time.UTC)
			return [][]bodies.AlarmPart{
				{{Key: "l:card1.temp0.upper-critical", Owner: "card1", Stands: true, Since: &at, Value: text("95")},
					{Key: "l:card1.temp0.upper-fatal", Owner: "card1", Due: &at}},
				{{Key: "host.power", Owner: "host"}, {Key: "node.power", Owner: "node"}}}[alarm]
		},
		AlarmWorsens: func(alarm int, key string) string {
			return map[string]string{"l:card1.temp0.upper-critical": "card1", "l:card1.temp0.upper-fatal": "host"}[key]
		},
		AlarmSets: func(alarm int, key string) []operator.AlarmPlace {
			if alarm != 0 {
				return nil
			}
			return []operator.AlarmPlace{{Path: "/redfish/v1/Chassis/1", Pointer: "/Hot", To: "true"},
				{Path: "/redfish/v1/Chassis/1", Pointer: "/By", To: `"` + key + `"`}}
		},
		AlarmLog: func() []operator.AlarmEntry {
			entry := func(id, alarm, key string, says *string) operator.AlarmEntry {
				return operator.AlarmEntry{Controller: "bmc", Path: "/log/" + id, Alarm: alarm, Key: key,
					At: time.Date(2026, 3, 4, 13, 0, 0, 0, time.UTC), Severity: "Critical", Message: says}
			}
			return []operator.AlarmEntry{entry("1", "hot", "l:card1.temp0.upper-critical", text("hot")),
				entry("2", "gone", "host.power", text("of an alarm that is there no more")),
				entry("3", "out", "host.power", nil), entry("4", "hot", "l:card1.temp0.upper-critical", text("hotter"))}
		},
		Presentation: func() operator.MachinePresentation {
			return operator.MachinePresentation{
				PCI: []operator.PCILayout{
					{Computer: "dpu", Functions: []operator.PCIFunction{
						{Address: "0000:00:01.0", Root: "0000:00", Class: "020000", ID: "aaaa:0003"}}},
					{Computer: "host", Functions: []operator.PCIFunction{
						{Address: "0000:00:01.0", Root: "0000:00", Bus: "01", Class: "060400", ID: "aaaa:0001",
							Behind: []string{"0000:01:00.0"}},
						{Address: "0000:01:00.0", Component: "card1", Parent: "0000:00:01.0", Class: "030200",
							ID: "aaaa:0002"}}}},
				Redfish: []operator.RedfishPlace{
					{Controller: "bmc", Path: "/redfish/v1/Chassis/1", Pointer: "/Reading", Key: "q:card1.temp0", Owner: "card1"},
					{Controller: "bmc", Path: "/redfish/v1/Chassis/1", Pointer: "/State", Key: "f:card1.absent", Owner: "card1"},
					{Controller: "bmc", Path: "/redfish/v1/Systems/1", Pointer: "/PowerState", Key: "host.power", Owner: "host"},
					{Controller: "satellite", Path: "/redfish/v1/Chassis/2", Pointer: "/AC", Key: "node.power", Owner: "node"},
					{Controller: "satellite", Path: "/redfish/v1/Chassis/2", Pointer: "/Status", Key: "q:/a/place"}},
				IPMI: []operator.IPMISensor{
					{Controller: "bmc", Sensor: 0, Key: "host.power", Owner: "host"},
					{Controller: "bmc", Sensor: 1, LUN: 2, Name: "Card Temp", Key: "q:card1.temp0", Owner: "card1"},
					{Controller: "bmc", Sensor: 3, Key: "node.power", Owner: "node"}},
			}
		},
	}
}

func ask(t testing.TB, m Machine, question string) map[string]any {
	t.Helper()
	data, err := Ask(context.Background(), m, question, "", nil)
	var answer struct{ Machine map[string]any }
	if err != nil || json.Unmarshal(data, &answer) != nil {
		t.Fatalf("%.300s: %.200s, %v %v", question, data, err, mistakes(err))
	}
	return answer.Machine
}

func mistakes(err error) []gqlguard.Mistake {
	all, _ := errors.AsType[gqlguard.Mistakes](err)
	return all
}

func typeOf(name string) ast.NamedType {
	return parsed().AST().Types[name]
}

func leads(f *ast.FieldDefinition) string { return strings.Trim(f.Type.String(), "[]!") }

func scalar(name string) bool { _, is := typeOf(name).(*ast.ScalarTypeDefinition); return is }

// called is what tells one of a type from the others, and there is how all of the type are asked for.
var called = map[string]string{"Computer": "computer", "Component": "component", "Controller": "controller",
	"Choice": "choice component {component}", "Link": "component {component}", "Source": "source", "Signal": "signal",
	"PCIFunction": "address computer {computer}", "StateValue": "key", "RedfishPlace": "path pointer key",
	"IPMISensor": "sensor lun key", "Machine": "structureDigest", "HardwareNumber": "name value keys",
	"NumberPlace": "path pointer number {keys}", "Alarm": "name", "AlarmPart": "key alarm {name}",
	"AlarmPlace": "path pointer part {key}", "AlarmEntry": "path"}

var there = map[string]string{"Computer": "computers", "Component": "components", "Controller": "controllers",
	"Choice": "components {choices", "Link": "links", "Source": "power", "Signal": "signals", "PCIFunction": "functions",
	"StateValue": "state", "RedfishPlace": "redfish", "IPMISensor": "ipmi", "HardwareNumber": "numbers",
	"NumberPlace": "numbers {places", "Alarm": "alarms", "AlarmPart": "alarms {parts", "AlarmPlace": "alarms {parts {redfish",
	"AlarmEntry": "alarms {parts {log"}

// back has for each field that leads to another part the one that leads back, or the two that do together.
var back = [][2]string{
	{"Computer.controllers", "Controller.computer"}, {"Computer.children", "Component.parent"},
	{"Computer.signals", "Signal.owner"}, {"Computer.functions", "PCIFunction.computer"},
	{"Computer.numbers", "HardwareNumber.owner"}, {"Component.numbers", "HardwareNumber.owner"},
	{"Controller.numbers", "HardwareNumber.owner"}, {"Controller.component", "Component.controllers"},
	{"HardwareNumber.state", "StateValue.number"}, {"HardwareNumber.places", "NumberPlace.number"},
	{"Computer.redfish", "RedfishPlace.owner"}, {"Computer.ipmi", "IPMISensor.owner"}, {"Computer.state", "StateValue.owner"},
	{"Controller.relays", "Controller.from"}, {"Controller.redfish", "RedfishPlace.controller"},
	{"Controller.ipmi", "IPMISensor.controller"},
	{"Component.carries", "Component.board"}, {"Component.children", "Component.parent"},
	{"Component.choices", "Choice.component"}, {"Component.link", "Link.component"}, {"Component.fedBy", "Source.feeds"},
	{"Component.signals", "Signal.owner"}, {"Component.functions", "PCIFunction.component"},
	{"Component.redfish", "RedfishPlace.owner"}, {"Component.ipmi", "IPMISensor.owner"}, {"Component.state", "StateValue.owner"},
	{"Signal.state", "StateValue.signal"}, {"Signal.redfish", "RedfishPlace.signal"}, {"Signal.ipmi", "IPMISensor.signal"},
	{"PCIFunction.behind", "PCIFunction.parent"},
	{"StateValue.redfish", "RedfishPlace.state"}, {"StateValue.ipmi", "IPMISensor.state"},
	{"Component.alarms", "AlarmPart.owner or AlarmPart.worsens"}, {"Computer.alarms", "AlarmPart.owner or AlarmPart.worsens"},
	{"Signal.alarms", "AlarmPart.signal"},
	{"Alarm.parts", "AlarmPart.alarm"}, {"AlarmPart.redfish", "AlarmPlace.part"}, {"AlarmPart.log", "AlarmEntry.part"},
}

// edges is every pair that a field joins, each part by its type and what it is called.
func edges(t *testing.T, field string) (pairs [][2]string) {
	t.Helper()
	of, name, _ := strings.Cut(field, ".")
	to := leads(typeOf(of).(*ast.ObjectTypeDefinition).Fields.Get(name))
	ask1 := "__typename " + called[to]
	if u, is := typeOf(to).(*ast.Union); is {
		ask1 = "__typename"
		for _, one := range u.UnionMemberTypes {
			ask1 += " ... on " + one.Name + " {" + called[one.Name] + "}"
		}
	}
	way := there[of]
	question := "{machine {" + way + " {me: __typename " + called[of] + " to: " + name + " {" + ask1 + "}}}}" +
		strings.Repeat("}", strings.Count(way, "{"))
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, one := range v {
				walk(one)
			}
		case map[string]any:
			if v["me"] == nil {
				for _, one := range v {
					walk(one)
				}
				return
			}
			tos, is := v["to"].([]any)
			if !is && v["to"] != nil {
				tos = []any{v["to"]}
			}
			v["__typename"] = v["me"]
			delete(v, "me")
			delete(v, "to")
			for _, one := range tos {
				pairs = append(pairs, [2]string{fmt.Sprint(v), fmt.Sprint(one)})
			}
		}
	}
	walk(ask(t, all(), question))
	return pairs
}

func TestEveryEdgeLeadsBack(t *testing.T) {
	for _, pair := range back {
		of, _, _ := strings.Cut(pair[0], ".")
		var from []string
		for _, e := range edges(t, pair[0]) {
			from = append(from, e[0]+" > "+e[1])
		}
		var to []string
		for field := range strings.SplitSeq(pair[1], " or ") {
			for _, e := range edges(t, field) {
				if strings.Contains(e[1], "__typename:"+of+" ") || strings.Contains(e[1], "__typename:"+of+"]") {
					to = append(to, e[1]+" > "+e[0])
				}
			}
		}
		slices.Sort(from)
		slices.Sort(to)
		to = slices.Compact(to) // each once, also where both lead back
		if len(from) == 0 || !slices.Equal(from, to) {
			t.Errorf("%s leads to\n%s\nand %s from\n%s", pair[0], strings.Join(from, "\n"), pair[1], strings.Join(to, "\n"))
		}
	}
	got := ask(t, all(), `{machine {state(keys: ["node.power"]) {owner {__typename ... on Machine {structureDigest}}}}}`)
	if fmt.Sprint(got) != "map[state:[map[owner:map[__typename:Machine structureDigest:ab]]]]" {
		t.Errorf("a key of the whole node leads to %v", got)
	}
}

func TestEveryFieldThatLeadsOnIsTried(t *testing.T) {
	for name, of := range parsed().AST().Types {
		object, is := of.(*ast.ObjectTypeDefinition)
		if !is || strings.HasPrefix(name, "__") || name == "Query" || name == "Machine" {
			continue
		}
		for _, f := range object.Fields {
			field := name + "." + f.Name
			if !scalar(leads(f)) && !slices.ContainsFunc(back, func(p [2]string) bool {
				return p[0] == field || slices.Contains(strings.Split(p[1], " or "), field)
			}) {
				t.Errorf("nothing leads back from %s", field)
			}
		}
	}
}

// everything asks for every field, as far as depth.
func everything(of string, depth int) string {
	var b strings.Builder
	switch t := typeOf(of).(type) {
	case *ast.Union:
		b.WriteString("__typename ")
	case *ast.ObjectTypeDefinition:
		for _, f := range t.Fields {
			switch {
			case slices.ContainsFunc([]*ast.InputValueDefinition(f.Arguments), func(a *ast.InputValueDefinition) bool {
				return strings.HasSuffix(a.Type.String(), "!")
			}):
			case scalar(leads(f)):
				b.WriteString(f.Name + " ")
			case depth > 1:
				b.WriteString(f.Name + " {" + everything(leads(f), depth-1) + "} ")
			}
		}
	}
	return b.String()
}

// Every scalar field of every type is what its row says.
func TestTheFieldsAreThoseOfTheRows(t *testing.T) {
	for question, want := range map[string]string{
		`component(name: "card1") {component kind class firmware choices {choice values} link {width}}`: `{"component": {
			"component": "card1", "kind": "card", "class": "wide", "firmware": ["boot", "fw"], "link": {"width": 16},
			"choices": [{"choice": "link", "values": ["on", "off"]}, {"choice": "mode", "values": ["Smart", "Plain"]}]}}`,
		`component(name: "psu1") {class board {kind} parent {__typename} firmware choices {choice} link {width}}`: `{"component":
			{"class": null, "board": null, "parent": null, "firmware": [], "choices": [], "link": null}}`,
		`structureDigest presentationDigest computer(name: "host") {computer}
			controller(name: "bmc") {controller from {controller}}`: `{
			"structureDigest": "ab", "presentationDigest": "cd", "computer": {"computer": "host"},
			"controller": {"controller": "bmc", "from": null}}`,
		`power {source external} source(name: "rail") {source}`: `{"power": [{"source": "feed-a", "external": true},
			{"source": "rail", "external": false}, {"source": "spare", "external": false}], "source": {"source": "rail"}}`,
		`signals {signal kind input} signal(name: "card1.load0") {signal}`: `{"signals": [
			{"signal": "card1.load0", "kind": null, "input": true},
			{"signal": "card1.temp0", "kind": "temperature", "input": false},
			{"signal": "host.draw0", "kind": "power", "input": false}], "signal": {"signal": "card1.load0"}}`,
		`functions {address root bus class id}`: `{"functions": [
			{"address": "0000:00:01.0", "root": "0000:00", "bus": null, "class": "020000", "id": "aaaa:0003"},
			{"address": "0000:00:01.0", "root": "0000:00", "bus": "01", "class": "060400", "id": "aaaa:0001"},
			{"address": "0000:01:00.0", "root": null, "bus": null, "class": "030200", "id": "aaaa:0002"}]}`,
		`ipmi {sensor lun name key}`: `{"ipmi": [{"sensor": 0, "lun": 0, "name": null, "key": "host.power"},
			{"sensor": 1, "lun": 2, "name": "Card Temp", "key": "q:card1.temp0"},
			{"sensor": 3, "lun": 0, "name": null, "key": "node.power"}]}`,
		`numbers {name value baseline replaced waiting keys places {path pointer name}}`: `{"numbers": [
			{"name": "mac", "value": "02:01", "baseline": "02:00", "replaced": false, "waiting": true, "keys": [
				"q:/redfish/v1/Managers/1#/MACAddress", "q:/redfish/v1/Managers/1#/PermanentMACAddress"], "places": [
				{"path": "/redfish/v1/Managers/1", "pointer": "/MACAddress", "name": "mac"},
				{"path": "/redfish/v1/Managers/1", "pointer": "/PermanentMACAddress", "name": null}]},
			{"name": "serial", "value": "S2", "baseline": "S1", "replaced": true, "waiting": false, "keys": ["q:card1.serial"],
				"places": [{"path": "/redfish/v1/Chassis/1", "pointer": "/SerialNumber", "name": "serial"}]},
			{"name": "part-number", "value": "P", "baseline": null, "replaced": true, "waiting": false,
				"keys": ["q:card1.part-number"], "places": []},
			{"name": "uuid", "value": "u", "baseline": "u", "replaced": false, "waiting": false,
				"keys": ["q:/redfish/v1/Systems/1#/UUID"], "places": []},
			{"name": "serial", "value": "N/A", "baseline": "", "replaced": false, "waiting": false,
				"keys": ["q:/redfish/v1/Chassis/2#/SerialNumber"], "places": []}]}`,
		`baselineFrozen components {replaced controllers {controller}}`: `{"baselineFrozen": true, "components": [
			{"replaced": true, "controllers": []}, {"replaced": false, "controllers": [{"controller": "bmc"}]},
			{"replaced": false, "controllers": []}, {"replaced": false, "controllers": []}]}`,
		`controllers {component {component}}`: `{"controllers": [{"component": {"component": "chip1"}}, {"component": null}]}`,
		`alarms {name enabled of changed past key is for health worsens logs stands}`: `{"alarms": [
			{"name": "hot", "enabled": true, "of": "platform", "changed": true, "past": "card{i}.temp0.{limit*}", "key": null,
				"is": null, "for": "30s", "health": "critical", "worsens": "card{i}", "logs": ["sel", "own"], "stands": true},
			{"name": "out", "enabled": false, "of": "operator", "changed": false, "past": null, "key": "{c*}.power",
				"is": "off", "for": null, "health": null, "worsens": null, "logs": [], "stands": false}]}`,
		`alarm(name: "hot") {parts {key stands since value due redfish {path pointer value}
			log {controller path at severity message}}} none: alarm(name: "x") {name}`: `{"none": null, "alarm": {"parts": [
			{"key": "l:card1.temp0.upper-critical", "stands": true, "since": "2026-03-04T11:00:00.5Z", "value": "95", "due": null,
				"redfish": [{"path": "/redfish/v1/Chassis/1", "pointer": "/Hot", "value": "true"}, {"path":
					"/redfish/v1/Chassis/1", "pointer": "/By", "value": "\"l:card1.temp0.upper-critical\""}],
				"log": [{"controller": "bmc", "path": "/log/1", "at": "2026-03-04T13:00:00Z", "severity": "Critical",
					"message": "hot"}, {"controller": "bmc", "path": "/log/4", "at": "2026-03-04T13:00:00Z",
					"severity": "Critical", "message": "hotter"}]},
			{"key": "l:card1.temp0.upper-fatal", "stands": false, "since": null, "value": null, "due": "2026-03-04T11:00:00.5Z",
				"redfish": [{"path": "/redfish/v1/Chassis/1", "pointer": "/Hot", "value": "true"}, {"path":
					"/redfish/v1/Chassis/1", "pointer": "/By", "value": "\"l:card1.temp0.upper-fatal\""}], "log": []}]}}`,
		`alarm(name: "out") {parts {owner {__typename} signal {signal} log {path message}}}`: `{"alarm": {"parts": [
			{"owner": {"__typename": "Computer"}, "signal": null, "log": [{"path": "/log/3", "message": null}]},
			{"owner": {"__typename": "Machine"}, "signal": null, "log": []}]}}`,
		// What is asked for by a kind, a path or keys.
		`alarms(standing: true) {name} not: alarms(standing: false) {name parts(standing: true) {key}}`: `{
			"alarms": [{"name": "hot"}], "not": [{"name": "out", "parts": []}]}`,
		`component(name: "card1") {alarms(standing: true) {key}} computer(name: "host") {alarms(standing: true) {key}}
			signal(name: "card1.temp0") {alarms(standing: false) {key}}`: `{"component": {"alarms": [
			{"key": "l:card1.temp0.upper-critical"}]}, "computer": {"alarms": []},
			"signal": {"alarms": [{"key": "l:card1.temp0.upper-fatal"}]}}`,
		`numbers(changed: true) {value} same: numbers(changed: false) {value}`: `{"numbers": [{"value": "02:01"}, {"value": "S2"},
			{"value": "N/A"}], "same": [{"value": "P"}, {"value": "u"}]}`,
		`number(key: "q:/redfish/v1/Managers/1#/PermanentMACAddress") {value state {key}}
			none: number(key: "host.power") {name}`: `{
			"number": {"value": "02:01", "state": [{"key": "q:/redfish/v1/Managers/1#/MACAddress"}]}, "none": null}`,
		`numbers {owner {__typename ... on Controller {controller} ... on Computer {computer}}}`: `{"numbers": [
			{"owner": {"__typename": "Controller", "controller": "bmc"}}, {"owner": {"__typename": "Component"}},
			{"owner": {"__typename": "Component"}}, {"owner": {"__typename": "Computer", "computer": "host"}},
			{"owner": {"__typename": "Machine"}}]}`,
		`signals(kind: "temperature") {signal state {value validity} redfish {pointer}}`: `{"signals": [{"signal": "card1.temp0",
			"state": [{"value": null, "validity": "unpowered"}], "redfish": [{"pointer": "/Reading"}]}]}`,
		`components(kind: "psu") {component} none: components(kind: "x") {component}`: `{"components": [{"component": "psu1"}],
			"none": []}`,
		`redfish(path: "/redfish/v1/Systems/1") {pointer key state {value}}`: `{"redfish": [
			{"pointer": "/PowerState", "key": "host.power", "state": {"value": "on"}}]}`,
		`redfish(path: "/redfish/v1/Chassis/1", keys: ["f:card1.absent", "host.power"]) {pointer state {value}}`: `{"redfish": [
			{"pointer": "/State", "state": null}]}`,
		`ipmi(keys: ["node.power"]) {sensor}`: `{"ipmi": [{"sensor": 3}]}`,
		`state(keys: ["host.power", "x", "card1.link-width"]) {key value validity}`: `{"state": [
			{"key": "host.power", "value": "on", "validity": null},
			{"key": "card1.link-width", "value": "16", "validity": null}]}`,
		`component(name: "card1") {state(keys: ["host.power", "q:card1.temp0"]) {key}}`: `{"component": {"state": [
			{"key": "q:card1.temp0"}]}}`,
		`component(name: "x") {kind} computer(name: "card1") {computer} state(keys: []) {key}`: `{"component": null,
			"computer": null, "state": []}`,
	} {
		var is map[string]any
		if err := json.Unmarshal([]byte(want), &is); err != nil {
			t.Fatal(err)
		}
		if got := ask(t, all(), "{machine {"+question+"}}"); !reflect.DeepEqual(got, is) {
			t.Errorf("%s:\n got %v\nwant %v", question, got, is)
		}
	}
}

func TestTheSchemaHasNoSecretAndNoAct(t *testing.T) {
	for name, of := range parsed().AST().Types {
		object, is := of.(*ast.ObjectTypeDefinition)
		if !is {
			continue
		}
		for _, f := range object.Fields {
			for _, word := range []string{"password", "token", "secret", "seed", "admin", "listen", "credential"} {
				if strings.Contains(strings.ToLower(f.Name), word) {
					t.Errorf("the schema has %s.%s", name, f.Name)
				}
			}
		}
	}
	for name := range parsed().AST().RootOperationTypes {
		if name != "query" {
			t.Errorf("the schema has a %s", name)
		}
	}
}

func TestSchemaIsWritten(t *testing.T) {
	const file = "../../docs/reference/schema.graphql"
	want := "# What POST /admin/v1/graphql can be asked. The code makes this file: go test ./operator/graph -update.\n\n" +
		Schema()
	if update.Asked() {
		if err := os.WriteFile(file, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if is, err := os.ReadFile(file); err != nil || string(is) != want {
		t.Errorf("%s is not the schema (%v); rewrite it with -update and read the difference", file, err)
	}
}

// reads is what clients ask to read a schema, by nine types within one another.
var reads = `query IntrospectionQuery {__schema {queryType {name} mutationType {name} subscriptionType {name}
	types {...FullType} directives {name description locations args {...InputValue}}}}
	fragment FullType on __Type {kind name description fields(includeDeprecated: true) {name description
	args {...InputValue} type {...TypeRef} isDeprecated deprecationReason} inputFields {...InputValue}
	interfaces {...TypeRef} enumValues(includeDeprecated: true) {name description isDeprecated deprecationReason}
	possibleTypes {...TypeRef}}
	fragment InputValue on __InputValue {name description type {...TypeRef} defaultValue}
	fragment TypeRef on __Type {kind name` + strings.Repeat(" ofType {kind name", 9) + strings.Repeat("}", 10)

func numbered(n int, each string) string {
	var all strings.Builder
	for i := range n {
		fmt.Fprintf(&all, each, i)
	}
	return all.String()
}

func TestLimits(t *testing.T) {
	round := func(times int, end string) string {
		return `{machine {component(name: "card1") {` + strings.Repeat("board {carries {", times) + end +
			strings.Repeat("}}", times) + "}}}"
	}
	chain := func(definitions int) string {
		all := "{machine {structureDigest ...F2}}"
		for i := 2; i <= definitions; i++ {
			all += fmt.Sprintf(" fragment F%d on Machine {structureDigest", i)
			if i < definitions {
				all += fmt.Sprintf(" ...F%d", i+1)
			}
			all += "}"
		}
		return all
	}
	shared := "fragment F on Query {machine {state(keys: [" + strings.Repeat("$k ", 500) + "]) {key}}}"
	for _, c := range []struct {
		name, question string
		want           error
	}{
		{"as deep as may be", round(6, "board {kind}"), nil},
		{"one deeper", round(6, "board {board {kind}}"), gqlguard.ErrDeep},
		{"round and round", `{machine {components {...F}}} fragment F on Component {board {...F}}`, gqlguard.ErrDeep},
		{"what a client reads the schema by", reads, nil},
		{"the schema again and again", "{__schema {types {" + numbered(100, "n%d: fields {name type {name}} ") + "}}}",
			gqlguard.ErrMuch},
		{"too many fields", "{machine {state {" + strings.Repeat("key ", 1000) + "}}}", gqlguard.ErrMuch},
		{"fragments that double", `{machine {components {...F0}}} ` + func() (all string) {
			for i := range 12 {
				all += fmt.Sprintf("fragment F%d on Component {...F%d ...F%d} ", i, i+1, i+1)
			}
			return all + "fragment F12 on Component {kind}"
		}(), gqlguard.ErrMuch},
		{"as many definitions as may be", chain(16), nil},
		{"one more", chain(17), gqlguard.ErrMuch},
		{"many operations", numbered(200, "query q%d {...F}") + shared, gqlguard.ErrMuch},
		{"many without a name", strings.Repeat("{...F}", 200) + shared, gqlguard.ErrMuch},
		{"a type of lists within lists", "query ($k: " + strings.Repeat("[", 900) + "Int" + strings.Repeat("]", 900) + ") {" +
			strings.Repeat("...F ", 100) + "} " + shared, gqlguard.ErrMuch},
		{"every key by way of every other", `{machine {state {owner {... on Component {` +
			strings.Repeat("state {owner {... on Component {", 6) + "kind" + strings.Repeat("}}}", 6) + "}}}}}",
			gqlguard.ErrMuch},
	} {
		data, err := Ask(t.Context(), all(), c.question, "", nil)
		if !errors.Is(err, c.want) || (data == nil) != (c.want != nil) {
			t.Errorf("%s: %d bytes and %v, want %v", c.name, len(data), err, c.want)
		}
		ask(t, all(), `{machine {structureDigest}}`) // the next is answered
	}
}

// A visit is of a part, a key, a place or a text, however little is asked of it, and other names make it count for more.
func TestVisitsAreCounted(t *testing.T) {
	visits := func(question string, variables map[string]any) int64 {
		var spent *gqlguard.Budget
		_, err := parsed().Ask(t.Context(), func(b *gqlguard.Budget) any { spent = b; return about(all(), b) }, question, "",
			variables)
		if err != nil {
			t.Fatal(question, err)
		}
		return spent.Visited()
	}
	card := func(ask string) string { return `{machine {component(name: "card1") {` + ask + `}}}` }
	for _, c := range []struct {
		name, question string
		want           int64
	}{
		{"none", `{__typename}`, 0},
		{"the machine", `{machine {structureDigest}}`, 1},
		{"a name that is not there", `{machine {component(name: "x") {kind}}}`, 1},
		{"a list", `{machine {components {kind class}}}`, 1 + 4},
		{"what each leads to", `{machine {components {board {kind}}}}`, 1 + 4 + 2},
		{"what a kind leaves out", `{machine {components(kind: "psu") {kind}}}`, 1 + 4},
		{"what a path leaves out", `{machine {redfish(path: "x") {key}}}`, 1 + 5},
		{"keys and what they leave out", `{machine {redfish(keys: ["a", "b"]) {key}}}`, 1 + 2 + 5},
		{"keys of sensors", `{machine {ipmi(keys: ["a", "b"]) {key}}}`, 1 + 2 + 3},
		{"every key", `{machine {state {key}}}`, 1 + 11},
		{"keys that are not there", `{machine {state(keys: ["a", "b", "host.power"]) {key}}}`, 1 + 3},
		{"keys of a part", card(`state(keys: ["a", "b"]) {key}`), 2 + 2},
		{"a list of texts", card(`firmware`), 2 + 2},
		{"the values of choices", card(`choices {values}`), 2 + 2 + 4},
		{"the way back from a choice", card(`choices {component {kind}}`), 2 + 2 + 2},
		{"a signal's keys", `{machine {signal(name: "card1.load0") {state {key}}}}`, 2 + 2},
		{"the owner of a key", `{machine {state(keys: ["node.power"]) {owner {__typename}}}}`, 1 + 1 + 1},
		{"a part's ways", card(`link {width} fedBy {source} signals {kind} children {kind} carries {kind} functions {id}`),
			2 + 1 + 1 + 2 + 1 + 1 + 1},
		{"functions", `{machine {functions {parent {id} behind {id} computer {computer} component {kind}}}}`,
			1 + 3 + 1 + 1 + 3 + 1},
		{"the numbers that changed", `{machine {numbers(changed: true) {name}}}`, 1 + 5},
		{"what a number leads to", `{machine {number(key: "q:card1.serial") {keys places {number {name}} owner {__typename}}}}`,
			2 + 1 + 1 + 1 + 1},
		{"every alarm", `{machine {alarms {name of}}}`, 1 + 2},
		{"whether each stands", `{machine {alarms {stands}}}`, 1 + 2 + 4},
		{"those that stand", `{machine {alarms(standing: true) {name}}}`, 1 + 2 + 4},
		{"an alarm's parts, and what they leave out", `{machine {alarm(name: "hot") {logs parts(standing: true) {key}}}}`,
			2 + 2 + 2},
		{"the alarms of a part, looked for among all", card(`alarms(standing: true) {key}`), 2 + 2 + 4 + 2},
		{"those of others beside it", `{machine {signals {alarms {key}} computers {alarms {key}}}}`, 1 + 3 + 6 + 2 + 2 + 2},
		{"what a part of an alarm leads to", `{machine {alarm(name: "hot") {parts(standing: true) {alarm {name} owner {__typename}
			signal {kind} redfish {part {key}} log {part {key}}}}}}`, 2 + 2 + 1 + 1 + 1 + 4 + 4},
		{"where a key is shown", `{machine {state(keys: ["host.power"]) {redfish {key} ipmi {key}}}}`, 1 + 1 + 1 + 1},
		{"what is shown", `{machine {ipmi {controller {controller} state {key} signal {kind}}}}`, 1 + 3 + 3 + 3 + 1},
		{"as many names as are free", `{machine {state {` + numbered(15, "a%d:key ") + `}}}`, 12},
		{"one more", `{machine {state {` + numbered(16, "a%d:key ") + `}}}`, 24},
		{"colons in keys", `{machine {state(keys: [` + strings.Repeat(`"q:a\":" `, 40) + `]) {key}}}`, 41},
		{"names after a comment", "{machine {state { #\"\n" + numbered(16, "a%d:key ") + `}}}`, 24},
		{"colons in a comment", "{machine {state { # " + strings.Repeat("a:b ", 40) + "\nkey}}}", 12},
		{"names beside a block of text", `{machine {n: component(name: """ " """) {kind} state {` + numbered(15, "a%d:key ") +
			`} component(name: """ " """) {kind}}}`, 24},
		{"a name as long as is free", `{machine {state {` + strings.Repeat("a", 20+63) + `:key}}}`, 12},
		{"a longer one", `{machine {state {` + strings.Repeat("a", 20+64) + `:key}}}`, 24},
		{"one in other letters", `{machine {state {` + strings.Repeat("\u00e9", (20+64)/2) + `:key}}}`, 24},
	} {
		if got := visits(c.question, nil); got != c.want {
			t.Errorf("%s counts %d visits, want %d", c.name, got, c.want)
		}
	}
	if got := visits(`query($k: [String!]) {machine {state(keys: $k) {key}}}`,
		map[string]any{"k": slices.Repeat([]any{"x"}, 50)}); got != 51 {
		t.Errorf("50 keys of a variable count %d visits, want 51", got)
	}
}

// The presentation and the digests are made for a question that asks for them, once, and nothing is kept of any question.
func TestOnlyWhatIsAskedForIsMade(t *testing.T) {
	made, digested, numbered, alarmed := 0, 0, 0, 0
	var parts weak.Pointer[operator.StructureComponent]
	var places weak.Pointer[operator.RedfishPlace]
	of := func() Machine {
		m := all()
		shows := m.Presentation
		m.Presentation = func() operator.MachinePresentation {
			made++
			p := shows()
			places = weak.Make(&p.Redfish[0])
			return p
		}
		m.Digests = func() (string, string) { digested++; return "ab", "cd" }
		has := m.Numbers
		m.Numbers = func() []operator.MachineNumber { numbered++; return has() }
		alarms, sets, log := m.AlarmParts, m.AlarmSets, m.AlarmLog
		m.AlarmParts = func(i int) []bodies.AlarmPart { alarmed++; return alarms(i) }
		m.AlarmSets = func(i int, key string) []operator.AlarmPlace { alarmed += 10; return sets(i, key) }
		m.AlarmLog = func() []operator.AlarmEntry { alarmed += 100; return log() }
		parts = weak.Make(&m.Structure.Components[0])
		return m
	}
	for _, c := range []struct {
		question                                  string
		presented, digesting, numbering, alarming int
	}{
		{`{machine {components {` + everything("Component", 1) + ` board {kind} fedBy {source}}
			state {key owner {__typename}} alarms {name}}}`, 0, 0, 0, 0},
		{`{machine {structureDigest}}`, 0, 1, 0, 0},
		{`{machine {functions {id} redfish {key} ipmi {key} state {redfish {key}}}}`, 1, 0, 0, 0},
		{`{machine {numbers {value owner {__typename}} state {number {value}}}}`, 0, 0, 1, 0},
		{`{machine {alarm(name: "hot") {stands parts {key}}}}`, 0, 0, 0, 1},
		{`{machine {alarm(name: "hot") {stands parts(standing: true) {redfish {path} log {path}}}}}`, 0, 0, 0, 111},
		{`{machine {components {alarms {key}} signals {alarms {log {path}}}}}`, 0, 0, 0, 102},
	} {
		made, digested, numbered, alarmed = 0, 0, 0, 0
		ask(t, of(), c.question)
		if made != c.presented || digested != c.digesting || numbered != c.numbering ||
			alarmed != c.alarming {
			t.Errorf("%s makes %d presentations, %d digests and %d lists of numbers, want %d, %d and %d; of the alarms "+
				"%d, want %d", c.question, made, digested, numbered, c.presented, c.digesting, c.numbering, alarmed, c.alarming)
		}
		runtime.GC()
		if parts.Value() != nil || places.Value() != nil {
			t.Errorf("after %s the structure is held: %t, the presentation: %t", c.question, parts.Value() != nil,
				places.Value() != nil)
		}
	}
}

func TestMistakes(t *testing.T) {
	for _, c := range []struct {
		name, question, operation string
		says                      string // of the first
		told                      int
	}{
		{"no GraphQL", "{", "", "syntax error", 1},
		{"an escape that is none", `"\70000000" {machine {structureDigest}}`, "", "cannot be read", 1},
		{"no such field", "{machine {token}}", "", `Cannot query field "token"`, 1},
		{"a change", `mutation {machine {structureDigest}}`, "", "no mutations are offered by the schema", 1},
		{"a subscription", `subscription {machine {structureDigest}}`, "", "no subscriptions are offered by the schema", 1},
		{"a name that is a number", `{machine {component(name: 1) {kind}}}`, "", "String", 1},
		{"many mistakes", "{machine {" + numbered(30, " x%d") + "}}", "", `Cannot query field "x0"`, 10},
		{"a variable that is not given", `query($n: String!) {machine {component(name: $n) {kind}}}`, "", "n", 1},
		{"which of two", `query a {__typename} query b {__typename}`, "", "more than one operation", 1},
		{"none of the two", `query a {__typename} query b {__typename}`, "c", "no operation", 1},
	} {
		data, err := Ask(t.Context(), all(), c.question, c.operation, nil)
		if told := mistakes(err); data != nil || len(told) != c.told || !strings.Contains(told[0].Message, c.says) {
			t.Errorf("%s: %s, %v %+v", c.name, data, err, told)
		}
	}
	_, err := Ask(t.Context(), all(), "{\n  machine {token}}", "", nil)
	if told := mistakes(err); len(told) != 1 || !slices.Equal(told[0].Locations, []gqlguard.Location{{Line: 2, Column: 12}}) {
		t.Errorf("a mistake is at %+v", told)
	}
	data, err := Ask(t.Context(), all(), `query a($n: String!) {machine {component(name: $n) {kind}}} query b {__typename}`, "a",
		map[string]any{"n": "psu1"})
	if string(data) != `{"machine":{"component":{"kind":"psu"}}}` || err != nil {
		t.Errorf("one of two with a variable: %s %v", data, err)
	}
}

func TestAFaultGoesOnAsAPanic(t *testing.T) {
	m := all()
	m.Presentation = func() operator.MachinePresentation { panic("a fault") }
	defer func() {
		if of := recover(); of != "a fault" {
			t.Errorf("it is %v", of)
		}
	}()
	data, err := Ask(t.Context(), m, "{machine {ipmi {key}}}", "", nil)
	t.Errorf("it is answered with %s, %v", data, err)
}

func TestAQuestionEndsWithItsClient(t *testing.T) {
	ctx, leave := context.WithCancel(t.Context())
	leave()
	if data, err := Ask(ctx, all(), "{machine {state {key}}}", "", nil); data != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("%s %v", data, err)
	}
}

// Whatever is asked, there is an answer or an error, and an answer is JSON.
func FuzzAsk(f *testing.F) {
	for _, text := range []string{reads, "", "{", "{machine {" + everything("Machine", 3) + "}}",
		`{machine {components {...F}}} fragment F on Component {board {...F}}`,
		`query a($n: String = "card1", $k: [String!]) {machine {component(name: $n) @include(if: true) {state(keys: $k) {key}}}}`,
		`mutation {x}`, `{a: machine {b: state {b: key c: value}}}`,
		`"""text""" query {machine {signals(kind: "power") {input}}}`, `"\70000000"`,
		`{machine {state(keys: ["q:card1.temp0" "node.power"]) {owner {... on Machine {structureDigest}}}}} #"`} {
		f.Add(text)
	}
	m := all()
	f.Fuzz(func(t *testing.T, text string) {
		data, err := Ask(t.Context(), m, text, "", map[string]any{"n": "psu1", "k": []any{"host.power"}})
		if (data == nil) == (err == nil) || data != nil && !json.Valid(data) {
			t.Errorf("%q is answered with %s, %v", text, data, err)
		}
		if err != nil && mistakes(err) == nil && !errors.Is(err, gqlguard.ErrDeep) && !errors.Is(err, gqlguard.ErrMuch) {
			t.Errorf("%q: %v", text, err)
		}
	})
}
