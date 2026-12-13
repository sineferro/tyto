// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
)

func TestLinkPolicy(t *testing.T) {
	for rule, c := range map[capdir.Rule]struct{ withheld, kept bool }{
		"action": {true, true}, "sse": {true, true}, "attachment": {true, true}, "image": {true, true},
		"upload": {false, true}, "uri": {false, false}, "session": {false, false}, "outside": {false, false}, "": {false, false},
	} {
		if got := withheld(rule); got != c.withheld {
			t.Errorf("withheld(%q) = %v, want %v", rule, got, c.withheld)
		}
		if got := kept(rule); got != c.kept {
			t.Errorf("kept(%q) = %v, want %v", rule, got, c.kept)
		}
	}
	for name, c := range map[string]struct {
		l    redfish.Link
		want bool
	}{
		"a member's id as its key": {redfish.Link{Pointer: "/Members/0/@odata.id", Raw: "/redfish/v1/X"}, true},
		"an id of the body":        {redfish.Link{Pointer: "/@odata.id", Raw: "/redfish/v1/X"}, true},
		"a trailing slash":         {redfish.Link{Pointer: "/A/@odata.id", Raw: "/redfish/v1/X/"}, false},
		"a fragment":               {redfish.Link{Pointer: "/A/@odata.id", Raw: "/redfish/v1/X#a"}, false},
		"another service":          {redfish.Link{Pointer: "/A/@odata.id", Raw: "https://other/redfish/v1/X"}, false},
		"a key that is never id":   {redfish.Link{Pointer: "/Uri", Raw: "/redfish/v1/X"}, false},
		"a link skipped by a rule": {redfish.Link{Pointer: "/A/@odata.id", Raw: "/redfish/v1/X", Rule: "action"}, false},
	} {
		if got := unwithholds(c.l); got != c.want {
			t.Errorf("unwithholds(%s) = %v, want %v", name, got, c.want)
		}
	}
	for key, want := range map[string]bool{"/redfish/v1/Registries": true, "/redfish/v1/JsonSchemas": true,
		"/redfish/v1/Registries/": false, "/redfish/v1/registries": false, "": false} {
		if got := uncapped(key); got != want {
			t.Errorf("uncapped(%q) = %v, want %v", key, got, want)
		}
	}
	for _, c := range []struct {
		key, typ string
		want     bool
	}{
		{"/redfish/v1/Systems/1/LogServices/SEL/Entries", "", true},
		{"/redfish/v1/Systems/1/LogServices/SEL/Entries?$skip=2", "", true},
		{"/redfish/v1/Systems/1/LogServices/SEL/Entries/1", "", false},
		{"/redfish/v1/Systems/1/LogServices/Entries", "", false},
		{"/redfish/v1/Systems/1/LogServices/A/B/Entries", "", false},
		{"/redfish/v1/Anything", "#LogEntryCollection.LogEntryCollection", true},
		{"/redfish/v1/Anything", "#LogEntry.v1_0_0.LogEntry", false},
		{"", "", false},
	} {
		if got := logEntries(c.key, c.typ); got != c.want {
			t.Errorf("logEntries(%q, %q) = %v, want %v", c.key, c.typ, got, c.want)
		}
	}
	for pointer, want := range map[string]bool{"/Members@odata.nextLink": true, "/@odata.nextLink": true,
		"/Oem/@odata.nextLink": false, "/Members/0/@odata.id": false, "": false} {
		if got := page(pointer); got != want {
			t.Errorf("page(%q) = %v, want %v", pointer, got, want)
		}
	}
}

// The wire refuses most control bytes in a header, so a DEL cannot reach a capture run from a BMC in a test.
func TestUsableETag(t *testing.T) {
	for v, want := range map[string]bool{
		`W/"r1"`: true, `"` + strings.Repeat("e", 1022) + `"`: true,
		"": false, `"` + strings.Repeat("e", 1023) + `"`: false, "\"a\x7fb\"": false, "\"a\x1fb\"": false,
		"\"a\tb\"": false, "\"\xff\"": false,
	} {
		if got := usableETag(v); got != want {
			t.Errorf("usableETag(%.40q) = %v, want %v", v, got, want)
		}
	}
}

func TestRootCollections(t *testing.T) {
	for _, c := range []struct {
		name, body, systems, chassis string
	}{
		{"both named", `{"Systems":{"@odata.id":"/s"},"Chassis":{"@odata.id":"/c"}}`, "/s", "/c"},
		{"one named", `{"Systems":{"@odata.id":"/s"}}`, "/s", ""},
		{"a name of another case", `{"systems":{"@odata.id":"/s"},"Chassis":{"@odata.id":"/c"}}`, "", "/c"},
		{"the id in another case", `{"Systems":{"@ODATA.id":"/s"}}`, "", ""},
		{"a member given twice", `{"Systems":{"@odata.id":"/a"},"Systems":{"@odata.id":"/b"},"Chassis":{"@odata.id":"/c"}}`,
			"", ""},
		{"an id given twice", `{"Systems":{"@odata.id":"/a","@odata.id":"/b"},"Chassis":{"@odata.id":"/c"}}`, "", ""},
		{"a name twice elsewhere", `{"Oem":{"X":1,"X":2},"Systems":{"@odata.id":"/s"}}`, "", ""},
		{"a byte that is not UTF-8 elsewhere", "{\"Name\":\"\xff\",\"Systems\":{\"@odata.id\":\"/s\"}}", "", ""},
		{"a link that is no object", `{"Systems":"/s","Chassis":{"@odata.id":"/c"}}`, "", "/c"},
		{"an id that is no text", `{"Systems":{"@odata.id":5},"Chassis":{"@odata.id":"/c"}}`, "", "/c"},
		{"no JSON", `<html>`, "", ""},
		{"an array", `[]`, "", ""},
	} {
		if s, ch := rootCollections([]byte(c.body)); s != c.systems || ch != c.chassis {
			t.Errorf("%s: rootCollections = %q, %q; want %q, %q", c.name, s, ch, c.systems, c.chassis)
		}
	}
}

func TestPicks(t *testing.T) {
	gpu := []byte(`{"ProcessorType":"GPU"}`)
	doc := func(typ string, links ...redfish.Link) redfish.Doc { return redfish.Doc{Type: typ, Links: links} }
	ports := redfish.Link{Pointer: "/Ports/@odata.id", Raw: "/p"}
	t.Run("the first GPU and its ports, and the relay's apart", func(t *testing.T) {
		p := picked{relays: []string{"/redfish/v1/Systems/R/"}}
		p.consider("/redfish/v1/Systems/A/Processors/1", doc("#Processor.v1_0_0.Processor", ports), gpu)
		p.consider("/redfish/v1/Systems/R/Processors/1", doc("#Processor.v1_0_0.Processor",
			redfish.Link{Pointer: "/Ports/@odata.id", Raw: "/rp"}), gpu)
		p.consider("/redfish/v1/Systems/A/Processors/2", doc("#Processor.v1_0_0.Processor", ports), gpu)
		if p.gpu != "/redfish/v1/Systems/A/Processors/1" || p.ports != "/p" ||
			p.relayGPU != "/redfish/v1/Systems/R/Processors/1" || p.relayPorts != "/rp" {
			t.Errorf("picked %+v", p)
		}
	})
	for name, c := range map[string]struct {
		typ  string
		body []byte
	}{
		"a CPU":                         {"#Processor.v1_0_0.Processor", []byte(`{"ProcessorType":"CPU"}`)},
		"a GPU of another case":         {"#Processor.v1_0_0.Processor", []byte(`{"ProcessorType":"gpu"}`)},
		"a name of another case":        {"#Processor.v1_0_0.Processor", []byte(`{"processortype":"GPU"}`)},
		"a type named twice":            {"#Processor.v1_0_0.Processor", []byte(`{"ProcessorType":"CPU","ProcessorType":"GPU"}`)},
		"a type named twice, the same":  {"#Processor.v1_0_0.Processor", []byte(`{"ProcessorType":"GPU","ProcessorType":"GPU"}`)},
		"a type that is no text":        {"#Processor.v1_0_0.Processor", []byte(`{"ProcessorType":["GPU"]}`)},
		"a GPU that is not a processor": {"#Thing.v1_0_0.Thing", gpu},
		"an unrelated name twice below": {"#Processor.v1_0_0.Processor", []byte(`{"ProcessorType":"GPU","Oem":{"X":1,"X":2}}`)},
		"a byte that is not UTF-8":      {"#Processor.v1_0_0.Processor", []byte("{\"ProcessorType\":\"GPU\",\"Name\":\"\xff\"}")},
		"a body that is no JSON":        {"#Processor.v1_0_0.Processor", []byte(`GPU`)},
	} {
		var p picked
		p.consider("/x", doc(c.typ, ports), c.body)
		if p.gpu != "" || p.ports != "" {
			t.Errorf("%s: picked %+v", name, p)
		}
	}
	t.Run("a collection of sensors, and the first of many and of one member", func(t *testing.T) {
		var p picked
		p.consider("/s", redfish.Doc{Type: "#SensorCollection.SensorCollection"}, nil)
		p.consider("/one", redfish.Doc{Members: 1}, nil)
		p.consider("/many", redfish.Doc{Members: 3}, nil)
		p.consider("/many2", redfish.Doc{Members: 2}, nil)
		p.consider("/none", redfish.Doc{Members: 0}, nil)
		if p.sensors != "/s" || p.one != "/one" || p.many != "/many" {
			t.Errorf("picked %+v", p)
		}
	})
}

func TestStrictRootReads(t *testing.T) {
	t.Run("a root's checks build no tree of its values", func(t *testing.T) {
		allocs := func(n int) float64 {
			root := []byte("[" + strings.Repeat("{},", n) + "{}]")
			return testing.AllocsPerRun(3, func() {
				if _, _, err := rootLinks(root); err != nil {
					t.Fatal(err)
				}
			})
		}
		// A tree costs an allocation a member; the race detector's few of its own are no growth.
		if small, large := allocs(1<<10), allocs(1<<16); large > small+1<<8 {
			t.Errorf("a root of %d members took %v allocations, one of %d took %v", 1<<16, large, 1<<10, small)
		}
	})
	for _, c := range []struct {
		name, root, collection, systems string
		refused                         bool
	}{
		{"named", `{"Systems":{"@odata.id":"/redfish/v1/S"},"Links":{"Sessions":{"@odata.id":"/redfish/v1/Ses"}}}`,
			"/redfish/v1/Ses", "/redfish/v1/S", false},
		{"a name given twice", `{"Systems":{"@odata.id":"/redfish/v1/S"},"Systems":{"@odata.id":"/redfish/v1/T"}}`, "", "", true},
		{"an unrelated name given twice below", `{"Oem":{"X":1,"X":2},"Systems":{"@odata.id":"/redfish/v1/S"}}`, "", "", true},
		{"a byte that is not UTF-8", "{\"Name\":\"\xff\",\"Systems\":{\"@odata.id\":\"/redfish/v1/S\"}}", "", "", true},
		{"a name of another case", `{"systems":{"@odata.id":"/redfish/v1/S"}}`, defaultCollection, defaultSystems, false},
		{"no JSON", `x`, defaultCollection, defaultSystems, false},
		{"no body", ``, defaultCollection, defaultSystems, false},
		{"a number past any float", `{"Big":1e400,"Systems":{"@odata.id":"/redfish/v1/S"}}`, defaultCollection,
			"/redfish/v1/S", false},
		{"a lone surrogate", `{"Name":"\ud800","Systems":{"@odata.id":"/redfish/v1/S"}}`, "", "", true},
	} {
		col, sys, err := rootLinks([]byte(c.root))
		if (err != nil) != c.refused || col != c.collection || sys != c.systems {
			t.Errorf("%s: rootLinks = %q, %q, %v; want %q, %q, refused %v", c.name, col, sys, err, c.collection,
				c.systems, c.refused)
		}
	}
	for _, c := range []struct{ name, body, want string }{
		{"named", `{"Name":"Relay 0"}`, "Relay 0"},
		{"given twice", `{"Name":"a","Name":"b"}`, ""},
		{"given twice below", `{"Name":"a","Oem":{"X":1,"X":2}}`, ""},
		{"another case", `{"name":"a"}`, ""},
		{"no text", `{"Name":5}`, ""},
		{"no JSON", `Name`, ""},
	} {
		if got := nameOf([]byte(c.body)); got != c.want {
			t.Errorf("%s: nameOf = %q, want %q", c.name, got, c.want)
		}
	}
}
