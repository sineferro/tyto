// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"errors"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// A controller that takes no writes tells of its chassis, and lets nothing be set there.
func TestChassisWithoutWrites(t *testing.T) {
	const version = "image"
	lamp := Place{Path: boundsPath, Pointer: "/Lit"}
	lit := []byte(`{"Lit":true}`)
	src := tree{boundsPath: {Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}}, Body: lit},
		"/redfish/v1/Gone": {Status: 404, Body: lit}}
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	with := func(valid machine.Validity, at Place) (*Sim, error) {
		m := machinetest.New(clk, map[statekey.Key]machine.Value{version: {Text: "1.2", Validity: valid},
			statekey.Region("host", statekey.PowerRegion): {Text: statekey.PowerOn, Validity: machine.Valid}})
		return New(src, testErrs, m, clk, WithSessions(Sessions{Seed: []byte("chassis"), Profile: logRules}),
			WithIPMI(IPMISettings{Chassis: Chassis{Computer: "host", Version: version, Identify: at, Lit: "true", Off: "false"}}))
	}
	for valid, want := range map[machine.Validity]string{machine.Valid: "1.2", machine.Absent: ""} {
		s, err := with(valid, lamp)
		if err != nil {
			t.Fatal(err)
		}
		i := s.IPMITable(t.Context(), func() error { return nil })
		if got := i.Version(); got != want {
			t.Errorf("a version that is %s reads %q, want %q", valid, got, want)
		}
		if got := i.Chassis(); got != (ipmitable.ChassisState{On: true, Identify: ipmitable.IdentifyForced}) {
			t.Errorf("the chassis is %+v, want it on and lit", got)
		}
		for what, err := range map[string]error{"Identify": i.Identify(false, 0), "Control": i.Control(ipmitable.PowerDown),
			"Reset": i.Reset()} {
			if !errors.Is(err, ipmitable.ErrState) {
				t.Errorf("%s: %v, want it refused", what, err)
			}
		}
	}
	if _, err := with(machine.Valid, Place{Path: "/redfish/v1/Gone", Pointer: "/Lit"}); !errors.Is(err, ErrChassis) {
		t.Errorf("a place in an error's body is taken: %v", err)
	}
}

// What something else shows is no place of the identify state, nor is what it holds, at that resource alone.
func TestIdentifyClaimed(t *testing.T) {
	src := tree{boundsPath: {Status: 200, Body: []byte(`{"Led":{"State":"Off"}}`)}}
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	for claimed, want := range map[Place]error{{Path: boundsPath, Pointer: "/Led/State"}: ErrIdentifyPlace,
		{Path: boundsPath, Pointer: "/Led"}: ErrIdentifyPlace, {Path: boundsPath, Pointer: "/Le"}: nil,
		{Path: boundsPath + "2", Pointer: "/Led/State"}: nil} {
		_, err := New(src, testErrs, machinetest.New(clk, nil), clk,
			WithWrites(Writes{Forms: writeForms(), Claimed: []Place{claimed}}), WithBootTime("bmc", 0),
			WithSessions(Sessions{Seed: []byte("claimed"), Profile: logRules}),
			WithIPMI(IPMISettings{Chassis: Chassis{Identify: Place{Path: boundsPath, Pointer: "/Led/State"},
				Lit: `"Lit"`, Off: `"Off"`}}))
		if !errors.Is(err, want) {
			t.Errorf("with %+v claimed: %v, want %v", claimed, err, want)
		}
	}
}
