// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
)

func TestCodeByte(t *testing.T) {
	for _, c := range []struct {
		code string
		want byte
		ok   bool
	}{{"00", 0, true}, {"aA", 0xaa, true}, {"0x92", 0x92, true}, {"0XB", 0xb, true}, {"7", 7, true},
		{"", 0, false}, {"0x", 0, false}, {"I1", 0, false}, {"0x0192", 0, false}, {"001", 0, false}, {"+1", 0, false},
		{"-1", 0, false}, {"0x0x1", 0, false}, {"1_", 0, false}} {
		if got, ok := codeByte(c.code); ok != c.ok || ok && got != c.want {
			t.Errorf("codeByte(%q) = %#x, %t, want %#x, %t", c.code, got, ok, c.want, c.ok)
		}
	}
}

var postKeys = map[string]statekey.Key{
	"progress": statekey.Region("host", statekey.BootProgress), "resets": statekey.Region("host", statekey.Resets),
	"hang": statekey.Faulted("host", statekey.FaultPostHang), "other": statekey.Region("other", statekey.BootProgress),
}

// batchOf is a batch of events written as "progress=Memory hang=", a key with no value being gone.
func batchOf(text string) (b machine.Batch) {
	for _, f := range strings.Fields(text) {
		key, value, _ := strings.Cut(f, "=")
		b.Events = append(b.Events, machine.Event{Change: machine.Change{Key: postKeys[key], Gone: value == "",
			Value: machine.Value{Text: value, Validity: machine.Valid}}})
	}
	return b
}

func postMachine(codes map[string]string) Machine {
	return Machine{Computer: "host", PostCodes: codes, Host: machine.Host{Complete: "Done", NoBoot: "Nothing",
		Post: []machine.Step{{State: "Early"}, {State: "Memory"}, {State: "Buses"}, {State: "Done"}}}}
}

var fourCodes = map[string]string{"Early": "01", "Memory": "0x02", "Buses": "03", "Done": "AA"}

func TestHostPost(t *testing.T) {
	posted := func(begins bool, rests bool, codes ...byte) emulated.Posted {
		return emulated.Posted{Begins: begins, Rests: rests, Codes: codes}
	}
	for _, c := range []struct {
		name  string
		from  string // the state the machine is found in
		steps []string
		want  []emulated.Posted
	}{
		{"each state gives its code", "none", []string{"progress=Early", "progress=Memory", "progress=Buses", "progress=Done"},
			[]emulated.Posted{posted(true, false, 1), posted(false, false, 2), posted(false, false, 3),
				posted(false, true, 0xaa)}},
		{"the states between those of two batches give theirs", "none", []string{"progress=Memory", "progress=Done"},
			[]emulated.Posted{posted(true, false, 1, 2), posted(false, true, 3, 0xaa)}},
		{"a machine found in a boot gives what comes after", "Memory", []string{"progress=Buses"},
			[]emulated.Posted{posted(false, false, 3)}},
		{"a machine found booted gives nothing until it boots again", "Done",
			[]string{"other=Early", "progress=none", "progress=Early"},
			[]emulated.Posted{posted(false, false), posted(false, true), posted(true, false, 1)}},
		{"a reset at the first state begins again", "none", []string{"progress=Early", "resets=2"},
			[]emulated.Posted{posted(true, false, 1), posted(true, false, 1)}},
		{"a reset that a boot follows at once begins again", "Memory", []string{"resets=2 progress=Buses"},
			[]emulated.Posted{posted(true, false, 1, 2, 3)}},
		{"a state before the last begins again", "Buses", []string{"progress=Memory"},
			[]emulated.Posted{posted(true, false, 1, 2)}},
		{"a hang leaves its code the last", "none", []string{"hang=Memory", "progress=Memory", "hang=", "progress=Buses"},
			[]emulated.Posted{posted(false, false), posted(true, true, 1, 2), posted(false, false), posted(false, false, 3)}},
		{"a hang at the state it is at gives no code again", "Memory", []string{"hang=Memory"},
			[]emulated.Posted{posted(false, true)}},
		{"a POST that finds nothing to boot has all codes but the last", "none", []string{"progress=Memory", "progress=Nothing"},
			[]emulated.Posted{posted(true, false, 1, 2), posted(false, true, 3)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := &Controller{recipe: &platform.Recipe{}}
			h := e.postOf(postMachine(fourCodes), fakeView{postKeys["progress"]: {Text: c.from, Validity: machine.Valid}})
			for i, text := range c.steps {
				if got := h.next(batchOf(text)); !reflect.DeepEqual(got, c.want[i]) {
					t.Errorf("%s: %+v, want %+v", text, got, c.want[i])
				}
			}
		})
	}
}

// A machine that replaces another in a boot goes on with it: what it came to before it was first read is told, and what the
// other told is not.
func TestHostPostSince(t *testing.T) {
	for _, c := range []struct {
		was, now string
		want     emulated.Posted
	}{
		{"Memory", "Memory", emulated.Posted{}},
		{"Memory", "Done", emulated.Posted{Codes: []byte{3, 0xaa}, Rests: true}},
		{"Done", "none", emulated.Posted{Rests: true}},
		{"Buses", "Early", emulated.Posted{Begins: true, Codes: []byte{1}}},
	} {
		e := &Controller{recipe: &platform.Recipe{}}
		at := func(state string) fakeView {
			return fakeView{postKeys["progress"]: {Text: state, Validity: machine.Valid}}
		}
		h := e.postOf(postMachine(fourCodes), at(c.now))
		if got := h.since(e.postOf(postMachine(fourCodes), at(c.was)), at(c.now)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("from %s to %s: %+v, want %+v", c.was, c.now, got, c.want)
		}
		if got := h.next(batchOf("resets=9 progress=Early")).Codes; !reflect.DeepEqual(got, []byte{1}) {
			t.Errorf("from %s to %s, the boot after gives %x", c.was, c.now, got)
		}
	}
}

func TestHostPostUnfit(t *testing.T) {
	for _, c := range []struct {
		name  string
		codes map[string]string
		want  []byte
		log   string
	}{
		{"every code a byte", fourCodes, []byte{1, 2, 3, 0xaa}, ""},
		{"one that is none", map[string]string{"Early": "01", "Memory": "I2", "Buses": "03", "Done": "AA"}, []byte{1, 3, 0xaa},
			"no POST code at 1 of the 4 states"},
		{"a set without them", nil, nil, "the set of the BMC states no POST codes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var log string
			e := &Controller{id: answerer.BMC, recipe: &platform.Recipe{PostCodes: true},
				node: Node{Log: func(f string, a ...any) { log += fmt.Sprintf(f, a...) }}}
			h := e.postOf(postMachine(c.codes), fakeView{})
			if got := h.next(batchOf("progress=Done")).Codes; !reflect.DeepEqual(got, c.want) {
				t.Errorf("codes %x, want %x", got, c.want)
			}
			if !strings.Contains(log, c.log) || (log == "") != (c.log == "") || strings.Contains(log, "I2") {
				t.Errorf("the log says %q, want %q", log, c.log)
			}
		})
	}
}
