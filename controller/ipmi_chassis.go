// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

// Chassis is what the device and chassis commands of IPMI are of.
type Chassis struct {
	Computer string
	Acts     map[ipmitable.ChassisControl]platform.ResetAct
	// Version is the key of the version of the firmware that the controller runs. Where the machine holds none there, it is the
	// one that its manager shows.
	Version statekey.Key
	// Restore is the place of the power restore policy, none where nothing says it.
	Restore Place
	// Identify is the place that shows the identify state, none for none, with the JSON value of each state there.
	Identify Place
	Lit, Off string
	// Boot is whose the boot flags are, and what the controller supports of the boot options.
	Boot BootStore
}

// The refusals of a place of a Chassis.
var (
	// ErrChassis is a place said to show something of the chassis at which the capture holds nothing.
	ErrChassis = errors.New("controller: the capture holds no value at a place that shows the state of the chassis")
	// ErrIdentifyPlace is an Identify that could not show the identify state alone, as a bound place.
	ErrIdentifyPlace = errors.New("controller: /ipmi/identify/at is a place that the machine, a capability or an " +
		"account writes, or an identity")
	// ErrIdentifyValue is a Lit or an Off that the property at Identify could not hold, by its captured kind or its
	// allowable values.
	ErrIdentifyValue = errors.New("controller: /ipmi/identify states a value that the property at its place could not hold")
)

// chassis is the chassis as IPMI has it. Sim.wmu guards what is below its Chassis.
type chassis struct {
	Chassis
	stores bool // the store holds what is set at Identify, as a PATCH of it leaves there
	// until is when an identify for a time ends. What was set last is held, and lit where it stays, until the controller loses
	// it or the store takes a value for the place.
	until     time.Time
	held, lit bool
	// The computer's resets, counted as resets has them, when the controller last lost its power, and when the computer was
	// last put on over IPMI.
	lostAC, byIPMI string
}

func (s *Sim) newChassis(c Chassis) (chassis, error) {
	for _, pl := range []Place{c.Restore, c.Identify} {
		if pl == (Place{}) {
			continue
		}
		if _, ok := s.valueAt(pl, Live(s.m.View())); !ok {
			return chassis{}, ErrChassis
		}
	}
	out := chassis{Chassis: c}
	if c.Identify == (Place{}) {
		return out, nil
	}
	if err := s.identifies(c); err != nil {
		return chassis{}, err
	}
	out.stores = s.writeRules != nil && !slices.ContainsFunc([]string{c.Lit, c.Off}, func(v string) bool {
		_, err := s.restorable([]StoredValue{{c.Identify, json.RawMessage(v)}})
		return err != nil
	})
	return out, nil
}

// identifies refuses a c whose identify state Redfish could not show at its place, which the capture holds a value at.
func (s *Sim) identifies(c Chassis) error {
	at := c.Identify
	if !s.unbound(at) {
		return ErrIdentifyPlace
	}
	res, _ := s.src.Captured(at.Path)
	held := capturedFor(res.Body, []Property{{Pointer: at.Pointer}})[0]
	for _, v := range []string{c.Lit, c.Off} {
		if held.takes(json.RawMessage(v)) != Unjudged {
			return ErrIdentifyValue
		}
	}
	return nil
}

// unbound says whether at is a place of a setting, which nothing but the configuration store shows a value at.
func (s *Sim) unbound(at Place) bool {
	var taken []Place
	if s.writeRules != nil {
		taken = s.writeRules.Claimed
	}
	if s.binding != nil && s.binding.At != nil {
		for _, b := range s.binding.At(at.Path) {
			taken = append(taken, Place{at.Path, b.Pointer})
		}
	}
	return !platform.NotSettings(at.Path) && !platform.Unstored(at.Pointer) && !slices.ContainsFunc(taken, func(pl Place) bool {
		return pl.Path == at.Path && under(at.Pointer, pl.Pointer)
	})
}

// valueAt is the value at a place of a resource of the controller's own as of view, as Redfish shows it where nothing is pinned.
func (s *Sim) valueAt(pl Place, view View) (json.RawMessage, bool) {
	ks, _ := s.keptAt(pl.Path, view)
	return s.valueWith(pl, ks, view)
}

// valueWith is valueAt with ks as what the controller holds for the resource.
func (s *Sim) valueWith(pl Place, ks []StoredValue, view View) (json.RawMessage, bool) {
	c := capturedFor(s.unpinned(pl.Path, ks, view), []Property{{Pointer: pl.Pointer}})[0]
	return c.value, c.isValue
}

// unpinned is the body of the resource at path as the controller has it as of view, with ks as what it holds for it: that of
// Redfish but for the pins, which are of Redfish's view alone. It is nil where the capture holds no such resource.
func (s *Sim) unpinned(path string, ks []StoredValue, view View) []byte {
	res, ok := s.src.Captured(path)
	if !ok || res.Status/100 != http.StatusOK/100 {
		return nil
	}
	body, _ := s.stored(path, res.Body, ks, nil, view)
	return s.run(path, s.withReadings(path, body, view, nil), nil, view)
}

// Body is the body of the resource at path as the controller that it is of holds it over snap: that of Redfish but for the pins,
// though the family drops it for now. It is nil where the capture holds no such resource.
func (s *Sim) Body(path string, snap machine.Instant) []byte {
	o, view := s.owner(path), Live(snap)
	ks, _ := o.keptAt(path, view)
	return o.unpinned(path, ks, view)
}

// foundAt is the body of the resource at path as the controller has it as of view, nil where the family drops it for now.
func (s *Sim) foundAt(path string, view View) []byte {
	if s.leaving(path, view.Machine, nil) == profile.Dropped {
		return nil
	}
	ks, _ := s.keptAt(path, view)
	return s.unpinned(path, ks, view)
}

// valuesAt are the values at places as of view, but for those that hold none or whose resource the family drops for now. Each
// resource is read once, so that no write to it lands between two of its values.
func (s *Sim) valuesAt(places []Place, view View) map[Place]json.RawMessage {
	by, out := map[string][]redfish.Address{}, map[Place]json.RawMessage{}
	for _, pl := range places {
		by[pl.Path] = append(by[pl.Path], redfish.Address{Pointer: pl.Pointer})
	}
	for path, at := range by {
		body := s.foundAt(path, view)
		spans, found, err := redfish.LocateAddresses(body, at)
		if err != nil {
			continue
		}
		for n, a := range at {
			if found[n] {
				out[Place{path, a.Pointer}] = body[spans[n].Start:spans[n].End]
			}
		}
	}
	return out
}

// textsAt are those of valuesAt that are texts.
func (s *Sim) textsAt(places []Place, view View) map[Place]string {
	out := map[Place]string{}
	for pl, v := range s.valuesAt(places, view) {
		var text string
		if json.Unmarshal(v, &text) == nil {
			out[pl] = text
		}
	}
	return out
}

// textAt is the text at a place, empty where it holds none.
func (s *Sim) textAt(pl Place, view View) string { return s.textsAt([]Place{pl}, view)[pl] }

// resets is the computer's count of its resets and of the times its power went.
func (c *chassis) resets(snap machine.Instant) string {
	v, _ := snap.Value(statekey.Region(c.Computer, statekey.Resets))
	return "after " + v.Text
}

func (c *chassis) power(snap machine.Instant) string {
	v, _ := snap.Value(statekey.Region(c.Computer, statekey.PowerRegion))
	return v.Text
}

// isOn says whether a computer in a state of its power is on: one that is being shut down still is.
func isOn(power string) bool { return power == statekey.PowerOn || power == statekey.PoweringOff }

// over is ks, the store's values at path, with what Chassis Identify shows there at now and the store does not.
func (c *chassis) over(path string, ks []StoredValue, now time.Time) []StoredValue {
	timed := now.Before(c.until)
	if c.Identify == (Place{}) || path != c.Identify.Path || !timed && !c.held {
		return ks
	}
	v := c.Off
	if timed || c.lit {
		v = c.Lit
	}
	return with(ks, []StoredValue{{c.Identify, json.RawMessage(v)}})
}

// with is ks with each of over in the place of what it holds there, ks itself left as it is.
func with(ks, over []StoredValue) []StoredValue {
	return append(slices.DeleteFunc(slices.Clone(ks), func(k StoredValue) bool {
		return slices.ContainsFunc(over, func(o StoredValue) bool { return o.Place == k.Place })
	}), over...)
}

// at is c at now, with no end of an identify that is over.
func (c chassis) at(now time.Time) chassis {
	if !now.Before(c.until) {
		c.until = time.Time{}
	}
	return c
}

// forget has the controller alone hold nothing that was set.
func (c *chassis) forget() { c.until, c.held, c.lit = time.Time{}, false, false }

// identified is the identify state: what the place shows, whichever surface set it, or what was set where there is no place.
func (s *Sim) identified(view View) ipmitable.IdentifyState {
	ks, c := s.keptAt(s.ipmi.chassis.Identify.Path, view)
	timed := !c.until.IsZero()
	lit := timed || c.lit
	if c.Identify != (Place{}) {
		v, _ := s.valueWith(c.Identify, ks, view)
		lit = sameValue(v, c.Lit)
	}
	switch {
	case !lit:
		return ipmitable.IdentifyOff
	case timed:
		return ipmitable.IdentifyTimed
	}
	return ipmitable.IdentifyForced
}

// sameValue says whether two JSON texts are one boolean or one string.
func sameValue(a json.RawMessage, b string) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal([]byte(b), &y) == nil && x == y
}

// restorePolicies are DMTF's words for what a computer does when its power comes back.
var restorePolicies = map[string]ipmitable.RestorePolicy{"AlwaysOff": ipmitable.RestoreOff, "LastState": ipmitable.RestoreLast,
	"AlwaysOn": ipmitable.RestoreOn}

// Version is the version of the firmware the controller runs, empty where nothing tells it.
func (i IPMITable) Version() string {
	s, view := i.s, i.view()
	if v, ok := view.Machine.Value(s.ipmi.chassis.Version); ok && v.Validity == machine.Valid {
		return v.Text
	}
	if s.writeRules == nil || s.writeRules.Manager == "" {
		return ""
	}
	return s.textAt(Place{s.writeRules.Manager, "/FirmwareVersion"}, view)
}

// Chassis is the state of the chassis.
func (i IPMITable) Chassis() ipmitable.ChassisState {
	s, view := i.s, i.view()
	st := ipmitable.ChassisState{Identify: s.identified(view)}
	c, snap := s.marksAt(view).chassis, view.Machine
	power := c.power(snap)
	st.On = isOn(power)
	st.ByIPMI, st.ACFailed = st.On && c.byIPMI == c.resets(snap), c.lostAC == c.resets(snap)
	if c.Restore != (Place{}) {
		st.Restore = restorePolicies[s.textAt(c.Restore, view)]
	}
	return st
}

// Reset is the controller's reset of itself, as its manager's action for a graceful restart: it passes the gates of that, a
// lockdown's among them, and ends what that does. It ends a load's last state as the operator's reset does, which a Redfish one
// could not reach.
func (i IPMITable) Reset() error {
	return i.writeIdle(true, func() error {
		i.s.reboot(false, true, ByControllerReset)
		return nil
	})
}

// Control has the machine do what a control is stated to, as a reset of the system over Redfish does, which a lockdown lets by
// too. ipmitable.ErrState is the machine's refusal of it, and the answer to a power cycle of a computer that is off, whatever act
// that is stated to be.
func (i IPMITable) Control(control ipmitable.ChassisControl) error {
	return i.act(i.s.ipmi.chassis.Acts[control], func(power string) error {
		if power == statekey.PowerOff && control == ipmitable.PowerCycle {
			return ipmitable.ErrState
		}
		return nil
	})
}

// act is Control for an act, unless judged, told the state of the computer's power, gives an error.
func (i IPMITable) act(word platform.ResetAct, judged func(power string) error) error {
	return i.turn(func() error {
		s := i.s
		if s.writesLocked(false) {
			return ipmitable.ErrBusy
		}
		c := &s.ipmi.chassis
		before := s.m.View()
		power := c.power(before)
		if err := judged(power); err != nil {
			return err
		}
		act := ActOf(word, c.Computer)
		if act == nil || s.actFor(act).Outcome != machine.Applied {
			return ipmitable.ErrState
		}
		// What the controller lost, or puts off, put nothing on.
		after := s.m.View()
		on := power == statekey.PowerOff && c.power(after) != statekey.PowerOff
		if r, ok := act.(machine.Reset); ok && r.Class == machine.DCCycle {
			on = c.resets(after) != c.resets(before)
		}
		if on {
			s.wmu.Lock()
			c.byIPMI = c.resets(after)
			s.wmu.Unlock()
		}
		s.countAgain()
		return nil
	})
}

// Identify has the chassis show itself or not, for lasts, or until it is set again where that is zero. Like a PATCH of the
// indicator alone, a lockdown lets it by. Where Redfish can write the place that shows it, the store holds what stays.
func (i IPMITable) Identify(on bool, lasts time.Duration) error {
	return i.turn(func() error {
		s := i.s
		now := s.clk.Now()
		if s.writesLocked(false) {
			return ipmitable.ErrBusy
		}
		c, stays := &s.ipmi.chassis, on && lasts == 0
		s.wmu.Lock()
		defer s.wmu.Unlock()
		if c.stores {
			v := c.Off
			if stays {
				v = c.Lit
			}
			s.put([]StoredValue{{c.Identify, json.RawMessage(v)}})
		}
		c.forget()
		c.held, c.lit = true, stays
		if on && !stays {
			c.until = now.Add(lasts)
		}
		return nil
	})
}
