// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/quantity"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/ingest/generate"
)

// A reading's invalid form is the one its controller's profile states for its surface; a surface stating none, and
// a report entry, whose forms are the report's own, take none.
func TestBindInvalidForms(t *testing.T) {
	p := tierOne(0)
	stated := profile.Invalid{Reading: profile.Omitted, State: "Absent"}
	relayed := profile.Invalid{Reading: profile.Last}
	relayCtl := p.Relays["relay"]
	relayCtl.Bodies.Invalid = map[profile.Surface]profile.Value[profile.Invalid]{profile.SensorReading: {V: relayed}}
	p.Bodies.Invalid = map[profile.Surface]profile.Value[profile.Invalid]{profile.SensorReading: {V: stated},
		profile.Report: {V: stated}}
	p.Relays = map[string]profile.Relay{"relay": relayCtl}
	var rs []quantity.Resource
	for path, body := range capture {
		c := "bmc"
		if strings.Contains(path, "RELAY_") {
			c = "relay"
		}
		rs = append(rs, quantity.Resource{Path: path, Body: []byte(body), Controller: c})
	}
	b, err := generate.Generate(rs, nil, nums)
	if err != nil {
		t.Fatal(err)
	}
	forms := map[string]profile.Invalid{}
	for path, bs := range b.Bounds(p) {
		for _, x := range bs {
			forms[path+"#"+x.Pointer] = x.Invalid
		}
	}
	if got := forms[cpuTemp+"#/Reading"]; got != stated {
		t.Errorf("the BMC's sensor takes %+v, want %+v", got, stated)
	}
	if got := forms[gpuTemp+"#/Reading"]; got != relayed {
		t.Errorf("the relayed sensor takes %+v, want its own controller's %+v", got, relayed)
	}
	for at, f := range forms {
		if strings.HasPrefix(at, report+"#") && f != (profile.Invalid{}) {
			t.Errorf("%s: %+v for a report entry, want none", at, f)
		}
	}
	relayCtl.Bodies.Invalid = nil
	p.Relays = map[string]profile.Relay{"relay": relayCtl}
	for _, x := range b.Bounds(p)[gpuTemp] {
		if x.Pointer == "/Reading" && x.Invalid != (profile.Invalid{}) {
			t.Errorf("with no form stated for its surface the relayed sensor takes %+v, want none", x.Invalid)
		}
	}
}
