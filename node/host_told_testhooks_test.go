// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"errors"
	"maps"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// What ToldOf says of a start is what the port of a node of that start tells its guest.
func TestToldOf(t *testing.T) {
	cfg := levelRig(t, "integrity")
	cfg.Host = hostCfg(t).Host
	res, err := cfg.Resolved(t)
	if err != nil {
		t.Fatal(err)
	}
	told, err := ToldOf(res)
	if err != nil {
		t.Fatal(err)
	}
	r, state := stated(t, cfg)
	is, _ := state()
	if told.Computer != "host" || is.All["q:accel1.serial"] == "" ||
		!maps.Equal(told.State.All, is.All) || !maps.Equal(told.State.Unreadable, is.Unreadable) {
		t.Errorf("ToldOf says %+v of %q, and the port tells %+v", told.State, told.Computer, is)
	}
	for _, act := range []machine.Act{machine.Condition{Component: "accel1", Health: statekey.HealthWarning},
		machine.Fault{Target: "accel1", Name: statekey.FaultAbsent}} {
		r.n.Machine().Do(machine.Command{From: byOperator(), Act: act})
	}
	is, _ = state()
	if _, out := is.All["f:accel1.absent"]; !out || is.All["accel1.health"] != statekey.HealthWarning {
		t.Fatalf("of a part with a fault that is out the port tells %+v", is)
	}
	for k := range is.All {
		if !told.Tells(statekey.Key(k)) {
			t.Errorf("the port tells %s, which ToldOf denies", k)
		}
	}
	for _, k := range []statekey.Key{"q:accel1.temp9", "accel9.health", "accel1.link-width", "accel1.power", "accel1.renewed",
		"host.setting.Mode", "f:accel9.absent"} {
		if told.Tells(k) {
			t.Errorf("ToldOf says that the port tells %s", k)
		}
	}
	cfg.Platform, cfg.Bundle = "", ""
	replayed, err := cfg.Resolved(t)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ToldOf(replayed); !errors.Is(err, ErrConfig) {
		t.Errorf("of a start of no platform ToldOf says %v", err)
	}
}
