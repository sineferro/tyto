// SPDX-License-Identifier: BSD-3-Clause

package ipmi_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	view "github.com/sineferro/tyto/view/ipmi"
)

func TestConfig(t *testing.T) {
	run := func(view.Request) (uint8, []byte) { return 0, nil }
	handling := func(netFn, number uint8, h view.Handler) view.Config {
		return view.Config{Handlers: map[ipmi.Command]view.Handler{{NetFn: netFn, Number: number}: h}}
	}
	for _, c := range []struct {
		name string
		cfg  view.Config
		ok   bool
	}{
		{"the highest of each", view.Config{Channel: 11, Limit: oem, Sessions: 63,
			Capabilities: &view.Capabilities{Types: 0x37, Login: 0x1f}, Suites: []view.Suite{{ID: 17, Limit: oem}}}, true},
		{"a channel no LAN has", view.Config{Channel: 12}, false},
		{"a channel limit there is not", view.Config{Limit: 6}, false},
		{"more sessions than Get Session Info counts", view.Config{Sessions: 64}, false},
		{"fewer sessions than none", view.Config{Sessions: -1}, false},
		{"a timeout before it begins", view.Config{Timeout: -time.Second}, false},
		{"an authentication type there is not", view.Config{Capabilities: &view.Capabilities{Types: 0x40}}, false},
		{"an authentication type that is reserved", view.Config{Capabilities: &view.Capabilities{Types: 0x08}}, false},
		{"a key for the system, which has none", view.Config{Capabilities: &view.Capabilities{Login: 0x20}}, false},
		{"more bytes of a device than an answer holds", view.Config{MostRead: 247}, false},
		{"a console without its parts", view.Config{Table: deskOf().table, SOL: &view.SOL{}}, false},
		{"OEM commands with no table", view.Config{OEM: oemServed}, false},
		{"fewer bytes of a device than none", view.Config{MostRead: -1}, false},
		{"a cipher suite not served", view.Config{Suites: []view.Suite{{ID: 4}}}, false},
		{"a cipher suite twice", view.Config{Suites: []view.Suite{{ID: 3}, {ID: 3, Limit: user}}}, false},
		{"a cipher suite at a level there is not", view.Config{Suites: []view.Suite{{ID: 3, Limit: 6}}}, false},
		{"a command at a level there is not",
			view.Config{Levels: map[ipmi.Command]ipmi.Privilege{{NetFn: app, Number: 1}: 6}}, false},
		{"a command at the highest level",
			view.Config{Levels: map[ipmi.Command]ipmi.Privilege{{NetFn: app, Number: 1}: oem}}, true},
		{"a command at no level", view.Config{Levels: map[ipmi.Command]ipmi.Privilege{{NetFn: app, Number: 1}: 0}}, false},
		{"a level for a command every login starts with",
			view.Config{Levels: map[ipmi.Command]ipmi.Privilege{{NetFn: app, Number: getCapabilities}: user}}, false},
		{"a handler of a response", handling(0x05, 1, view.Handler{Run: run}), false},
		{"a handler of a function there is not", handling(0x40, 1, view.Handler{Run: run}), false},
		{"a handler that does nothing", handling(0x04, 1, view.Handler{}), false},
		{"a handler at a level there is not", handling(0x04, 1, view.Handler{Level: 6, Run: run}), false},
		{"a handler of the engine's own command", handling(app, closeSession, view.Handler{Run: run}), false},
		{"faults with nothing to hold a request back",
			view.Config{Came: func(ipmi.Command, bool) (view.Fault, bool) { return view.Fault{}, true }}, false},
	} {
		e, err := view.New(c.cfg, &roster{}, clock.NewDriven(time.Unix(0, 0)))
		switch {
		case c.ok && (err != nil || e.Handle(address(1), sealed(rmcp.Encode(rmcp.Ping{Tag: 1}))) == nil):
			t.Errorf("%s: %v, want an engine that answers", c.name, err)
		case !c.ok && (!errors.Is(err, view.ErrConfig) || e != nil):
			t.Errorf("%s: %v, want it refused with %v", c.name, err, view.ErrConfig)
		}
	}
}

func TestNothingToServeWith(t *testing.T) {
	clk := clock.NewDriven(time.Unix(0, 0))
	if e, err := view.New(view.Config{}, nil, clk); !errors.Is(err, view.ErrConfig) || e != nil {
		t.Errorf("an engine with no accounts: %v", err)
	}
	if e, err := view.New(view.Config{}, &roster{}, nil); !errors.Is(err, view.ErrConfig) || e != nil {
		t.Errorf("an engine with no clock: %v", err)
	}
}

// What New is given is the caller's again once it returns.
func TestConfigIsCopied(t *testing.T) {
	cfg := view.Config{Seed: []byte("seed"), Suites: []view.Suite{{ID: 17}}, Capabilities: &view.Capabilities{Login: 1},
		Levels: map[ipmi.Command]ipmi.Privilege{{NetFn: probes, Number: 4}: user}}
	kept, used := serving(t, cfg), serving(t, cfg)
	cfg.Seed[0], cfg.Suites[0].ID, cfg.Capabilities.Login = 'S', 3, 2
	cfg.Levels[ipmi.Command{NetFn: probes, Number: 4}] = oem
	if got, err := kept.console(2).Capabilities(kept.ctx, user); err != nil || len(got) != 8 || got[2] != 1 {
		t.Errorf("capabilities %x, %v, want those New was given", got, err)
	}
	a, b := kept.begun(kept.console(1), as("root"), 2), used.begun(used.console(1), as("root"), 2)
	if want := serving(t, view.Config{}); a.Hand.SystemRandom != b.Hand.SystemRandom ||
		a.Hand.SystemRandom != want.begun(want.console(1), as("root"), 2).Hand.SystemRandom {
		t.Error("the seed is not the one New was given")
	}
	if _, err := kept.finished(a).Command(kept.ctx, probes, 4); err != nil {
		t.Errorf("a command at the level New was given: %v", err)
	}
}
