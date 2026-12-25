// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

// The commands of the counted family, and its codes for them.
const (
	boardCommand = 0x10 // under countedOEM: the same bytes always
	cardCommand  = 0x01 // under the maker's integer: what the card is
	resetCommand = 0x02 // under the maker's integer: 1 and the host is reset

	countedOff    = 0x80
	countedNone   = 0xd5
	countedLength = 0xc8
	countedField  = 0xc9
	countedLevel  = 0xd6
	countedState  = 0xcd

	oemFrom = "    oem:\n      value:\n"
)

var countedMaker = []byte{0x0c, 0x0b, 0x0a}

// made is what a command under the maker's number answers after that number.
func (l *lan) made(what string, s *ipmiclient.Session, code, command uint8, data ...byte) []byte {
	l.T.Helper()
	got, ours := bytes.CutPrefix(l.Answers(what, s, code, 0x2e, command, slices.Concat(countedMaker, data)...), countedMaker)
	if !ours {
		l.T.Errorf("%s: the answer does not begin with the maker's number", what)
	}
	return got
}

// wantCard checks what the card's command says: whether it is there, its temperature, its serial number and a version.
func (l *lan) wantCard(what string, s *ipmiclient.Session, there, temperature byte, serial string) {
	l.T.Helper()
	want := slices.Concat([]byte{there, temperature, 0}, []byte(serial), make([]byte, 16-len(serial)), []byte{1, 0})
	if got := l.made(what, s, 0, cardCommand); !bytes.Equal(got, want) {
		l.T.Errorf("%s: the card is % x, want % x", what, got, want)
	}
}

func racked(text string) []byte {
	return append([]byte{1}, text+strings.Repeat("\x00", 16-len(text))...)
}

func TestIPMIOEMReads(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.In(replayAccount)
	if got := l.Answers("a constant", s, 0, countedOEM, boardCommand); !bytes.Equal(got, []byte{0x0a, 1}) {
		t.Errorf("a constant is % x", got)
	}
	signalHeld(t, r, "card1.temp0", "41.6")
	l.wantCard("as it starts", s, 1, 42, "SYN-CRD-0001")
	partReplaced(t, r, "card1", "SYN-CRD-0002")
	signalHeld(t, r, "card1.temp0", "-3")
	l.wantCard("another card, colder than the field can say", s, 1, 0, "SYN-CRD-0002")
	operated(t, r.n, "remove", `{"component":"card1"}`)
	l.wantCard("without the card", s, 0, 0, shownText(t, r, countedCard, "/SerialNumber"))
	for what, c := range map[string]struct {
		code, netFn, command uint8
		data, group          []byte
	}{
		"a length that no row takes":   {countedNone, countedOEM, boardCommand, []byte{0}, nil},
		"a byte that no row takes":     {countedNone, countedOEM, rackCommand, []byte{2}, nil},
		"a command of no row":          {countedNone, countedOEM, 0x12, nil, nil},
		"another maker's":              {countedNone, 0x2e, cardCommand, []byte{0x0c, 0x0b, 0x0b}, []byte{0x0c, 0x0b, 0x0b}},
		"less than a maker's number":   {countedLength, 0x2e, cardCommand, countedMaker[:2], nil},
		"the bootstrap credentials":    {countedNone, 0x2c, 0x02, []byte{0x52, 0xa5}, []byte{0x52}},
		"a write of less than a value": {countedNone, countedOEM, rackCommand, racked("short")[:16], nil},
	} {
		if got := l.Answers(what, s, c.code, c.netFn, c.command, c.data...); !bytes.Equal(got, c.group) {
			t.Errorf("%s answers % x, want % x", what, got, c.group)
		}
	}
}

// A place is shown as Redfish has it, and as zeros while Redfish does not find its resource. A key is in the machine's words, but
// as a text in Redfish's, and as zeros while its value has no such form.
func TestIPMIOEMPlaces(t *testing.T) {
	t.Parallel()
	const at = "/redfish/v1/Chassis/1/Sensors/CardTemp#/Reading"
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedFamily, oemFrom, oemFrom+
		"        - {netFn: 0x34, command: 1, level: user, answer: [{source: \""+at+"\", integer: 1}, {source: \""+at+
		"\", integer: 4, bigEndian: true}, {source: \"/redfish/v1/Systems/1#/PowerState\", words: {\"On\": 1, \"Off\": 2}}, "+
		"{source: host.power, words: {\"on\": 3, \"off\": 4, powering-on: 5, powering-off: 6}}, {source: host.power, text: 3}, "+
		"{source: \""+theManager+"#/ServiceIdentification\", version: device}]}\n"),
		machines.Replace(countedFile, "rack 7 unit 3", "v7-08")))
	l := lanOf(t, r)
	s := l.In(replayAccount)
	shows := func(what string, want ...byte) {
		t.Helper()
		if got := l.Answers(what, s, 0, 0x34, 1); !bytes.Equal(got, want) {
			t.Errorf("%s it is % x, want % x", what, got, want)
		}
	}
	signalHeld(t, r, "card1.temp0", "41.6")
	shows("with the card", 42, 0, 0, 0, 42, 1, 3, 'O', 'n', 0, 7, 8)
	operated(t, r.n, "remove", `{"component":"card1"}`)
	wantPatched(t, r, theManager, `{"ServiceIdentification":"nightly"}`)
	shows("without it", 0, 0, 0, 0, 0, 1, 3, 'O', 'n', 0, 0, 0)
	resetAs(t, r, "ForceOff")
	advancedBy(t, r.n, "30s")
	shows("with the host off", 0, 0, 0, 0, 0, 2, 4, 'O', 'f', 'f', 0, 0)
}

// An act is the reset that Redfish would do: a lockdown lets it by, and the host must be on for it.
func TestIPMIOEMActs(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	count := func() string {
		v := machineAt(t, r.n, statekey.Region("host", statekey.Resets))
		return v.Text
	}
	acts := func(what string, s *ipmiclient.Session, code uint8, resets bool) {
		t.Helper()
		before := count()
		if got := l.made(what, s, code, resetCommand, 1); len(got) > 0 {
			t.Errorf("%s answers % x", what, got)
		}
		if got := count(); (got != before) != resets {
			t.Errorf("%s: the host's resets went from %q to %q", what, before, got)
		}
	}
	s := l.As(replayAccount, proto.PrivilegeOperator)
	acts("as a user", l.In(replayAccount), countedLevel, false)
	acts("on", s, 0, true)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
	acts("in lockdown", s, 0, true)
	resetAs(t, r, "ForceOff")
	advancedBy(t, r.n, "30s")
	acts("off", s, countedOff, false)
}

// A row without a guard leaves the judging to the machine, and one for a host that is off puts it on as Chassis Control does.
func TestIPMIOEMGuards(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedFamily, oemFrom, oemFrom+
		"        - {netFn: 0x34, command: 1, level: operator, act: \"on\", guard: {host: \"off\", code: 0x81}}\n"+
		"        - {netFn: 0x34, command: 2, level: operator, act: nmi, code: 0x82, answer: [{value: \"07\"}]}\n"+
		"        - {netFn: 0x34, command: 3, level: operator, act: \"on\"}\n")))
	l := lanOf(t, r)
	s := l.As(replayAccount, proto.PrivilegeOperator)
	l.Answers("on, already", s, 0x81, 0x34, 1)
	if got := l.Answers("an act with an answer", s, 0x82, 0x34, 2); !bytes.Equal(got, []byte{7}) {
		t.Errorf("it answers % x", got)
	}
	resetAs(t, r, "ForceOff")
	l.Answers("on as it turns off, which the machine refuses", s, countedState, 0x34, 3)
	advancedBy(t, r.n, "30s")
	l.Answers("on", s, 0, 0x34, 1)
	advancedBy(t, r.n, "30s")
	const on, byIPMI = 1, 0x10
	if got := l.chassis("put on", s, 0, chassisStatus); len(got) < 2 || got[0]&on == 0 || got[1]&byIPMI == 0 {
		t.Errorf("the chassis status is % x, want it on by a command", got)
	}
}

// A lockdown that lets a client find the machine by its light lets a command do so too.
func TestIPMIOEMIdentify(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface", append(identifiable(true),
		machines.Replace(surfaceSet, ", identify: {at: \""+theSystem+"#/LocationIndicatorActive\", lit: true, off: false}", ""),
		machines.Replace("families/plain.yaml", "defaults:\n",
			"defaults:\n  ipmi: {oem: {from: manual, value: [{netFn: 0x34, command: 1, level: operator, write: {at: \""+
				theSystem+"#/LocationIndicatorActive\", words: {\"true\": 1, \"false\": 0}}}]}}\n"))...))
	l := lanOf(t, r)
	s := l.As(replayAccount, proto.PrivilegeOperator)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
	l.Answers("in lockdown", s, 0, 0x34, 1, 1)
	if got := servedLiteral(t, r, theSystem, "/LocationIndicatorActive"); got != "true" {
		t.Errorf("Redfish shows %s, want it lit", got)
	}
}

// A stale surface answers every row from one copy, and what a command does reaches the controller.
func TestIPMIOEMStale(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, "\nipmi:\n",
		"\n  surface-life: {ipmi: {restart: 30s}}\nipmi:\n")))
	l := lanOf(t, r)
	s := l.As(replayAccount, proto.PrivilegeOperator)
	signalHeld(t, r, "card1.temp0", "40")
	ipmiSet(t, r.n, "stale", 204)
	operated(t, r.n, "remove", `{"component":"card1"}`)
	l.Answers("set while it is stale", s, 0, countedOEM, rackCommand, racked("row 9")...)
	l.wantCard("stale", s, 1, 40, "SYN-CRD-0001")
	l.WantRack("stale", s, "rack 7 unit 3")
	if got := shownText(t, r, theManager, "/ServiceIdentification"); got != "row 9" {
		t.Errorf("Redfish shows %q, want what was set", got)
	}
	ipmiSet(t, r.n, "up", 204)
	l.wantCard("up again", s, 0, 0, "SYN-CRD-0001")
	l.WantRack("up again", s, "row 9")
}

// A fault finds a command by its function and number, as it does tyto's own, and stands in its place.
func TestIPMIOEMFault(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.As(replayAccount, proto.PrivilegeOperator)
	armed(t, r.n, `{"kind":"ipmi-code","netFn":50,"command":17,"code":195,"count":1}`)
	l.Answers("another command", s, 0, countedOEM, boardCommand)
	l.Answers("under the fault", s, 0xc3, countedOEM, rackCommand, racked("row 9")...)
	l.WantRack("after the fault", s, "rack 7 unit 3")
	wantFaultsApplied(t, r.n, "the fault", 1)
}

func TestIPMIOEMListed(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	const rack = theManager + "#/ServiceIdentification"
	if row := (operator.Sourced{Controller: "bmc", Name: "IPMI OEM commands", From: "manual",
		Value: "0x32/0x10 at user constant; 0x2e/0x01 of 0x0a0b0c at user shows c:card1, q:card1.temp0, q:card1.serial, " +
			theManager + "#/FirmwareVersion; 0x2e/0x02 of 0x0a0b0c at operator does host-reset; 0x32/0x11 at user shows " +
			rack + "; 0x32/0x11 at operator sets " + rack}); !sourcedRow(r.n, row) {
		t.Errorf("the status does not list %+v", row)
	}
}

// An answer says a signal fixed in exponent form as a text, which takes it whole.
func TestIPMIOEMFixed(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", fixedRate, machines.Replace(countedFamily, oemFrom,
		oemFrom+"        - {netFn: 0x34, command: 1, level: user, answer: [{source: \"q:chassis.rate0\", text: 10}]}\n")))
	advancedBy(t, r.n, "1s")
	l := lanOf(t, r)
	if got := l.Answers("a signal's text", l.In(replayAccount), 0, 0x34, 1); string(got) != "1.5e-254\x00\x00" {
		t.Errorf("the signal is % x, want its text and two zeros", got)
	}
}

// What the update and event services show, they keep and not the capture. What is beside it is the capture's still.
func TestIPMIOEMServices(t *testing.T) {
	t.Parallel()
	for at, want := range map[string]error{
		"/redfish/v1/TaskService/Tasks#/Members@odata.count":          controller.ErrOEMLive,
		"/redfish/v1/TaskService/Tasks/1#/TaskState":                  controller.ErrOEMLive,
		"/redfish/v1/EventService/Subscriptions#/Members@odata.count": controller.ErrOEMLive,
		"/redfish/v1/EventService/SSE#/Name":                          controller.ErrOEMLive,
		"/redfish/v1/EventService#/Name":                              nil,
		"/redfish/v1/Systems/Self/LogServices/Log1#/Name":             nil,
	} {
		row := "ipmi: {oem: {from: manual, value: [{netFn: 0x34, command: 1, level: user, answer: [{source: \"" + at +
			"\", text: 8}]}]}}\n"
		cfg := levelRig(t, "uplevels", machines.Replace("families/levels.yaml", "defaults:\n", "defaults:\n  "+row),
			machines.Replace("platforms/uplevels/controllers/bmc/L1.yaml", "stated:\n", "ipmi: {}\nstated:\n"))
		if err := cfg.Check(t); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", at, err, want)
		}
	}
}

// A place that a relayed controller answers is none of the BMC's.
func TestIPMIOEMRelayed(t *testing.T) {
	t.Parallel()
	const at = `"/redfish/v1/Systems/Board_0#/PowerState"`
	for _, row := range []string{"answer: [{source: " + at + ", text: 4}]", "write: {at: " + at + ", text: 4}"} {
		cfg := levelRig(t, "relay",
			machines.Replace("platforms/relay/controllers/bmc/L1.yaml", "stated:\n", "ipmi: {}\nstated:\n"),
			machines.Replace("families/relayed.yaml", "defaults:\n", "defaults:\n  ipmi: {oem: {from: manual, value: "+
				"[{netFn: 0x34, command: 1, level: user, "+row+"}]}}\n"))
		if err := cfg.Check(t); !errors.Is(err, controller.ErrOEMPlace) {
			t.Errorf("%s: %v, want %v", row, err, controller.ErrOEMPlace)
		}
	}
}
