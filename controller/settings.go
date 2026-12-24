// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/sineferro/roost/platform/profile"
)

// timeoutAt is where a write sets the session idle timeout.
var timeoutAt = Place{servicePath, "/SessionTimeout"}

// ranges are the settings a controller that keeps sessions holds itself, with the whole numbers a write may set
// each to: the account policy's as a capture's is read, and the session timeout's as the DMTF schema bounds it.
var ranges = map[Place][2]int{
	{accountService, "/MinPasswordLength"}:               {0, maxPolicy},
	{accountService, "/MaxPasswordLength"}:               {0, maxPolicy},
	{accountService, "/AccountLockoutThreshold"}:         {0, maxPolicy},
	{accountService, "/AccountLockoutDuration"}:          {0, maxPolicy},
	{accountService, "/AccountLockoutCounterResetAfter"}: {0, maxPolicy},
	timeoutAt: {30, 86400},
}

// counted is raw as a whole number from lo to hi, and Passed; TypeError for a value that is no whole number, and
// NotInList for one outside the range.
func counted(raw []byte, lo, hi int) (int, Verdict) {
	n, err := strconv.Atoi(string(bytes.Trim(raw, ws)))
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, TypeError
	}
	if err != nil || n < lo || n > hi {
		return 0, NotInList
	}
	return n, Passed
}

// setTo is raw, a value of the setting at pl, as counted judges it.
func setTo(pl Place, raw []byte) (int, Verdict) {
	r := ranges[pl]
	return counted(raw, r[0], r[1])
}

// setting says whether pl is a setting this controller holds: one its sessions keep, at a place the captured
// resource shows, on a resource that allows a PATCH.
func (s *Sim) setting(pl Place) bool {
	res, ok := s.src.Captured(pl.Path)
	return s.settingAt(pl, ok && res.Status/100 == 2 && Allows(res.Header, http.MethodPatch) &&
		capturedFor(res.Body, []Property{{Pointer: pl.Pointer}})[0].isValue)
}

// settingAt is setting for pl where shown says whether a resource that allows a PATCH shows it.
func (s *Sim) settingAt(pl Place, shown bool) bool {
	_, ok := ranges[pl]
	return ok && shown && s.table != nil
}

// rule is what the controller takes a write at pl by: the family's data, but for a setting it holds, which it stores.
func (s *Sim) rule(pl Place, setting bool) WriteRule {
	r := s.writeRules.Properties[pl]
	if setting {
		r.Class = WriteStored
	}
	return r
}

// weighed is the family's refusal of p, a write at pl, against c, what the capture holds for it; nil where it passes.
func (s *Sim) weighed(pl Place, p Property, c onCapture, setting bool) *profile.Refusal {
	if !setting {
		v := c.takes(p.Value)
		if v == Unjudged && pl == s.shows.at {
			if _, ok := instantOf(p.Value); !ok {
				return s.verdict(FormatError)
			}
		}
		return s.verdict(v)
	}
	_, v := setTo(pl, p.Value)
	return s.verdict(v)
}

// clash is the length bound of set that leaves a minimum above a held maximum, which no password could meet, with
// set's values over under's; "" where none does.
func (s *Sim) clash(set []StoredValue, under func(Place) (json.RawMessage, bool)) string {
	if s.table == nil {
		return ""
	}
	at := func(pl Place) (json.RawMessage, bool) {
		if i := slices.IndexFunc(set, func(k StoredValue) bool { return k.Place == pl }); i >= 0 {
			return set[i].Value, true
		}
		return under(pl)
	}
	if _, clashes := policyOf(s.table.values(at)); !clashes {
		return ""
	}
	for _, name := range []string{"MinPasswordLength", "MaxPasswordLength"} {
		if slices.ContainsFunc(set, func(k StoredValue) bool { return k.Place == Place{accountService, "/" + name} }) {
			return name
		}
	}
	return ""
}

// storeAt is the configuration store as of view, with the identify state where that is of a memory.
func (s *Sim) storeAt(view View) []StoredValue {
	if m := s.remembered(view); m != nil {
		return m.store
	}
	return s.storeNow()
}

// storeNow is the configuration store as it stands, read under one hold, so that a write landing meanwhile is seen
// whole or not at all.
func (s *Sim) storeNow() []StoredValue {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return slices.Clone(s.store)
}

// lookup is the value ks holds at a place, and whether it holds one.
func lookup(ks []StoredValue) func(Place) (json.RawMessage, bool) {
	return func(pl Place) (json.RawMessage, bool) {
		i := slices.IndexFunc(ks, func(k StoredValue) bool { return k.Place == pl })
		if i < 0 {
			return nil, false
		}
		return ks[i].Value, true
	}
}
