// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// A table that went stale reads what the controller held then, where that is a policy in its store, the clock that a date of the
// machine's is told by, or what else a Set asked of a boot, which the next one takes the place of.
func TestStaleTableHolds(t *testing.T) {
	clk := clock.NewDriven(time.Unix(2000, 0))
	since := statekey.Region("host", statekey.BootProgressSince)
	m := machinetest.New(clk, map[statekey.Key]machine.Value{since: {Text: "1970-01-01T00:10:00Z", Validity: machine.Valid}})
	src := tree{accountService: {Status: 200, Body: []byte(`{"AccountLockoutThreshold":3,"AccountLockoutDuration":30}`)}}
	s, err := New(src, testErrs, m, clk, WithWrites(Writes{Forms: writeForms()}), WithBootTime("bmc", 0),
		WithSessions(Sessions{Seed: []byte("stale"), Profile: logRules}),
		WithIPMI(IPMISettings{Locks: true, BadPasswords: true, OEM: []OEMCommand{{Answer: []OEMField{
			{TextSource: TextSource{Key: since}, Form: profile.OEMForm{Text: new(20)}}}}}}))
	testkit.Must(t, err)
	verbose := machine.Boot{Target: "Hdd"}
	s.asked(verbose, ipmitable.BootMore{Verbosity: 2})

	live := s.IPMITable(t.Context(), nil)
	stale := live.Stale(&Frozen{Own: copied(s, m.View())})
	reads := func(i IPMITable) map[string]string {
		boot := s.marksAt(i.view()).boot
		return map[string]string{"the policy": string(i.LANParameters()[ipmi.LANBadPasswords].Data),
			"the date":      string(i.OEMAnswer(0)),
			"the verbosity": string('0' + rune(boot.moreOf(*asideOfBoot(verbose)).Verbosity))}
	}
	was := reads(live)
	s.keep([]StoredValue{{Place{accountService, "/AccountLockoutThreshold"}, json.RawMessage("7")}})
	s.clock.now.Store(&reading{ahead: time.Hour})
	s.asked(machine.Boot{Target: "Pxe"}, ipmitable.BootMore{ClearCMOS: true})
	if got := reads(stale); !maps.Equal(got, was) {
		t.Errorf("stale, the table reads %q, want %q", got, was)
	}
	for what, now := range reads(live) {
		if now == was[what] {
			t.Errorf("%s reads %q still, though it was changed", what, now)
		}
	}
}

// symptomatic is a family's code that shows at /State what symptom says, which the machine does not hold.
type symptomatic struct {
	judging
	symptom *string
}

func (f symptomatic) Shown(string, []byte, machine.Instant) []Property {
	return []Property{{Pointer: "/State", Value: json.RawMessage(*f.symptom)}}
}

// What the family's code shows of a state of its own is in no copy: a stale surface shows it as it is, IPMI as Redfish.
func TestStaleShowsTheFamilysOwnState(t *testing.T) {
	clk := clock.NewDriven(time.Unix(0, 0))
	symptom := `"well"`
	at := Place{boundsPath, "/State"}
	s, err := New(tree{boundsPath: {Status: 200, Body: []byte(`{"State":"well"}`)}}, testErrs, machinetest.New(clk, nil), clk,
		WithBootTime("bmc", 0), WithWrites(Writes{Forms: writeForms(), Behaviour: symptomatic{symptom: &symptom}}),
		WithSessions(Sessions{Seed: []byte("stale"), Profile: logRules}),
		WithIPMI(IPMISettings{OEM: []OEMCommand{{Answer: []OEMField{
			{TextSource: TextSource{Place: at}, Form: profile.OEMForm{Text: new(4)}}}}}}))
	testkit.Must(t, err)
	stale := copied(s, s.m.View())
	symptom = `"sick"`
	redfish := s.Answer(t.Context(), &Request{Method: http.MethodGet, Path: boundsPath}, stale)
	over := s.IPMITable(t.Context(), nil).Stale(&Frozen{Own: stale}).OEMAnswer(0)
	if string(redfish.Body) != `{"State":"sick"}` || string(over) != "sick" {
		t.Errorf("stale, Redfish shows %s and IPMI %q, want both sick", redfish.Body, over)
	}
}
