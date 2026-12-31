// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/redfish"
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

// rule is what the controller takes a value at pl by, on a resource of the type typ, an odataType: the family's data and the
// DMTF's word on what is read-only, but for a setting it holds, which it stores.
func (s *Sim) rule(pl Place, setting bool, typ string) WriteRule {
	r := s.writeRules.Properties[pl]
	if setting {
		r.Class, r.Whole = WriteStored, false
	}
	return r.over(typ, pl.Pointer)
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
		if v == Unjudged && s.writeRules.Properties[pl].Strings {
			_, v = texts(p.Value)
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

// Storable is how many places the controller's write rules, and its collections of certificates, let it keep in its
// configuration store: none for a controller that judges no writes.
func (s *Sim) Storable() int {
	if s.writeRules == nil {
		return 0
	}
	places := slices.Collect(maps.Keys(s.writeRules.Properties))
	for pl := range ranges {
		if _, ok := s.writeRules.Properties[pl]; !ok {
			places = append(places, pl)
		}
	}
	n := 0
	for _, pl := range places {
		res, _ := s.src.Captured(pl.Path)
		if s.rule(pl, s.setting(pl), odataType(res.Body)).keeps() {
			n++
		}
	}
	for i := range s.writeRules.Certificates {
		captured, _ := s.members(&s.writeRules.Certificates[i], nil)
		n += len(captured) + s.writeRules.Certificates[i].Most + 1 // the last id that it gave
	}
	return n
}

// maxValue is the most bytes of one value a write may set, and maxTexts and maxText the most texts of a list and the most bytes
// of each, as the body writes it.
const maxValue, maxTexts, maxText = 4 << 10, 64, 512

// lands says whether a value stored at pointer is served in body: in place of the one there, or as a new member of
// the object that would hold it.
func lands(body []byte, pointer string) bool {
	at, found, err := jsondoc.LocateAll(body, []string{pointer, parentOf(pointer)})
	switch {
	case err != nil:
		return false
	case found[0]:
		return true
	case parentOf(pointer) == "":
		return bytes.HasPrefix(bytes.TrimLeft(body, ws), []byte("{"))
	}
	return found[1] && body[at[1].Start] == '{'
}

// parentOf is the pointer to the object holding the value pointer names.
func parentOf(pointer string) string { return pointer[:strings.LastIndexByte(pointer, '/')] }

// keptAt is what the controller holds for path as of view, the store's values and the identify state, and the chassis as it was
// in the same hold.
func (s *Sim) keptAt(path string, view View) ([]StoredValue, chassis) {
	if m := s.remembered(view); m != nil {
		return heldAt(m.store, path), m.marks.chassis
	}
	now := view.Machine.Now()
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.ipmi.chassis.over(path, heldAt(s.store, path), now), s.ipmi.chassis.at(now)
}

// heldAt is what store holds for path.
func heldAt(store []StoredValue, path string) []StoredValue {
	var ks []StoredValue
	for _, k := range store {
		if k.Path == path {
			ks = append(ks, k)
		}
	}
	return ks
}

// stored is body, captured at path, with ks, what the controller holds for path, and then what the family shows from view
// spliced into their places, and whether that changed it.
func (s *Sim) stored(path string, body []byte, ks []StoredValue, pinned []string, view View) ([]byte, bool) {
	out, changed := spliced(body, ks, pinned)
	if s.writeRules == nil || s.writeRules.Behaviour == nil {
		return out, changed
	}
	var shown []StoredValue
	for _, p := range s.writeRules.Behaviour.Shown(path, body, s.storeOf(path, view, false)) {
		shown = append(shown, StoredValue{Place: Place{path, p.Pointer}, Value: p.Value})
	}
	out, more := spliced(out, shown, pinned)
	return out, changed || more
}

// spliced is body with each of ks spliced into its place, a place the body lacks added to its object, and whether
// that changed it. A place at or above or below a pinned pointer is the pin's. Nothing else in body changes.
func spliced(body []byte, ks []StoredValue, pinned []string) ([]byte, bool) {
	mine := slices.DeleteFunc(slices.Clone(ks), func(k StoredValue) bool { return meets(k.Pointer, pinned) })
	if len(mine) == 0 {
		return body, false
	}
	at := make([]redfish.Address, len(mine))
	in := make([]redfish.Address, len(mine))
	for i, k := range mine {
		at[i], in[i] = redfish.Address{Pointer: k.Pointer}, redfish.Address{Pointer: parentOf(k.Pointer)}
	}
	spans, found, err := redfish.LocateAddresses(body, at)
	if err != nil {
		return body, false
	}
	var objs []jsondoc.Span
	var held []bool
	if slices.Contains(found, false) {
		if objs, held, err = redfish.LocateAddresses(body, in); err != nil {
			return body, false
		}
	}
	var cuts []overwrite
	adds := map[int]int{} // the cut adding members to the object that ends at each offset
	for i, k := range mine {
		if found[i] {
			cuts = append(cuts, overwrite{at: spans[i], text: k.Value})
			continue
		}
		obj := jsondoc.Span{Start: len(body) - len(bytes.TrimLeft(body, ws)), End: len(bytes.TrimRight(body, ws))}
		if parentOf(k.Pointer) != "" {
			if !held[i] {
				continue
			}
			obj = objs[i]
		}
		tokens, ok := jsondoc.Tokens(k.Pointer)
		if !ok || len(tokens) == 0 || body[obj.Start] != '{' {
			continue
		}
		key, err := jsontext.AppendQuote(nil, tokens[len(tokens)-1])
		if err != nil {
			continue
		}
		member := slices.Concat(key, []byte(":"), k.Value)
		end := obj.End - 1
		if c, ok := adds[end]; ok {
			cuts[c].text = slices.Concat(cuts[c].text, []byte(","), member)
			continue
		}
		if len(bytes.TrimSpace(body[obj.Start+1:end])) > 0 {
			member = slices.Concat([]byte(","), member)
		}
		adds[end] = len(cuts)
		cuts = append(cuts, overwrite{at: jsondoc.Span{Start: end, End: end}, text: member})
	}
	out := splice(body, cuts)
	return out, !bytes.Equal(out, body)
}
