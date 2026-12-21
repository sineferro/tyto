// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/machines"
)

// The commands of the counted family, and its codes for them.
const (
	boardCommand = 0x10 // under countedOEM: the same bytes always
	rackCommand  = 0x11 // under countedOEM: 0 and it is read, 1 and a text of 16 bytes and it is set
	cardCommand  = 0x01 // under the maker's integer: what the card is
	resetCommand = 0x02 // under the maker's integer: 1 and the host is reset

	countedOEM    = 0x32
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
	l.t.Helper()
	got, ours := bytes.CutPrefix(l.answers(what, s, code, 0x2e, command, slices.Concat(countedMaker, data)...), countedMaker)
	if !ours {
		l.t.Errorf("%s: the answer does not begin with the maker's number", what)
	}
	return got
}

// wantCard checks what the card's command says: whether it is there, its temperature, its serial number and a version.
func (l *lan) wantCard(what string, s *ipmiclient.Session, there, temperature byte, serial string) {
	l.t.Helper()
	want := slices.Concat([]byte{there, temperature, 0}, []byte(serial), make([]byte, 16-len(serial)), []byte{1, 0})
	if got := l.made(what, s, 0, cardCommand); !bytes.Equal(got, want) {
		l.t.Errorf("%s: the card is % x, want % x", what, got, want)
	}
}

func (l *lan) wantRack(what string, s *ipmiclient.Session, want string) {
	l.t.Helper()
	if got := l.answers(what, s, 0, countedOEM, rackCommand, 0); string(got) != want+strings.Repeat("\x00", 16-len(want)) {
		l.t.Errorf("%s: the rack is %q, want %q", what, got, want)
	}
}

func racked(text string) []byte {
	return append([]byte{1}, text+strings.Repeat("\x00", 16-len(text))...)
}

func TestIPMIOEMReads(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	if got := l.answers("a constant", s, 0, countedOEM, boardCommand); !bytes.Equal(got, []byte{0x0a, 1}) {
		t.Errorf("a constant is % x", got)
	}
	holds(t, r, "card1.temp0", "41.6")
	l.wantCard("as it starts", s, 1, 42, "SYN-CRD-0001")
	replaces(t, r, "card1", "SYN-CRD-0002")
	holds(t, r, "card1.temp0", "-3")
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
		if got := l.answers(what, s, c.code, c.netFn, c.command, c.data...); !bytes.Equal(got, c.group) {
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
		machines.Replace(countedMachine, "rack 7 unit 3", "v7-08")))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	shows := func(what string, want ...byte) {
		t.Helper()
		if got := l.answers(what, s, 0, 0x34, 1); !bytes.Equal(got, want) {
			t.Errorf("%s it is % x, want % x", what, got, want)
		}
	}
	holds(t, r, "card1.temp0", "41.6")
	shows("with the card", 42, 0, 0, 0, 42, 1, 3, 'O', 'n', 0, 7, 8)
	operated(t, r.n, "remove", `{"component":"card1"}`)
	wantPatched(t, r, theManager, `{"ServiceIdentification":"nightly"}`)
	shows("without it", 0, 0, 0, 0, 0, 1, 3, 'O', 'n', 0, 0, 0)
	powered(t, r, "ForceOff")
	advanced(t, r.n, "30s")
	shows("with the host off", 0, 0, 0, 0, 0, 2, 4, 'O', 'f', 'f', 0, 0)
}

// An act is the reset that Redfish would do: a lockdown lets it by, and the host must be on for it.
func TestIPMIOEMActs(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	count := func() string {
		v, _ := r.n.model.m.View().Value(machine.Region("host", machine.Resets))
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
	s := l.as(replayAccount, proto.PrivilegeOperator)
	acts("as a user", l.in(replayAccount), countedLevel, false)
	acts("on", s, 0, true)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
	acts("in lockdown", s, 0, true)
	powered(t, r, "ForceOff")
	advanced(t, r.n, "30s")
	acts("off", s, countedOff, false)
}

// A row without a guard leaves the judging to the machine, and one for a host that is off puts it on as Chassis Control does.
func TestIPMIOEMGuards(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedFamily, oemFrom, oemFrom+
		"        - {netFn: 0x34, command: 1, level: operator, act: \"on\", guard: {host: \"off\", code: 0x81}}\n"+
		"        - {netFn: 0x34, command: 2, level: operator, act: nmi, code: 0x82, answer: [{value: \"07\"}]}\n")))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	l.answers("on, already", s, 0x81, 0x34, 1)
	if got := l.answers("an act with an answer", s, 0x82, 0x34, 2); !bytes.Equal(got, []byte{7}) {
		t.Errorf("it answers % x", got)
	}
	powered(t, r, "ForceOff")
	advanced(t, r.n, "30s")
	l.answers("on", s, 0, 0x34, 1)
	l.answers("on again, which the machine refuses", s, countedState, 0x34, 1)
	advanced(t, r.n, "30s")
	const on, byIPMI = 1, 0x10
	if got := l.chassis("put on", s, 0, chassisStatus); len(got) < 2 || got[0]&on == 0 || got[1]&byIPMI == 0 {
		t.Errorf("the chassis status is % x, want it on by a command", got)
	}
}

// A write leaves the controller as the PATCH that says the same does, and passes what that does.
func TestIPMIOEMWrites(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	shows := func(what, want string) {
		t.Helper()
		l.wantRack(what, s, want)
		if got := shownText(t, r, theManager, "/ServiceIdentification"); got != want {
			t.Errorf("%s: Redfish shows %q, want %q", what, got, want)
		}
	}
	shows("as captured", "rack 7 unit 3")
	l.answers("set", s, 0, countedOEM, rackCommand, racked("<made-up> & 12")...)
	shows("set", "<made-up> & 12")
	byRedfish := modelServed(t, levelRig(t, "counted"))
	wantPatched(t, byRedfish, theManager, `{"ServiceIdentification":"<made-up> & 12"}`)
	a, b := r.fetch(t, "GET", theManager), byRedfish.fetch(t, "GET", theManager)
	aTag, _ := wire.Get(a.Headers, "ETag")
	if bTag, ok := wire.Get(b.Headers, "ETag"); !ok || aTag != bTag || !bytes.Equal(a.Body, b.Body) {
		t.Errorf("it leaves %s of\n%s, want %s of\n%s as a PATCH does", aTag, a.Body, bTag, b.Body)
	}
	if a, b := r.n.current().Save().Store, byRedfish.n.current().Save().Store; len(a) != 1 ||
		!slices.EqualFunc(a, b, func(x, y controller.Kept) bool { return x.Place == y.Place && bytes.Equal(x.Value, y.Value) }) {
		t.Errorf("it leaves %s, want %s as a PATCH does", a, b)
	}
	l.answers("no text", s, countedField, countedOEM, rackCommand, racked("a\xff")...)
	l.answers("as a user", l.in(replayAccount), countedLevel, countedOEM, rackCommand, racked("user")...)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
	l.answers("in lockdown", s, countedState, countedOEM, rackCommand, racked("locked")...)
	shows("after the refusals", "<made-up> & 12")
	adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set", `{"controller":"bmc","path":"`+theManager+
		`","pointer":"/ServiceIdentification","value":"pinned"}`)
	l.wantRack("under a pin, which is of Redfish's view alone", s, "<made-up> & 12")
	for _, path := range []string{"/admin/v1/ipmi-requests", "/admin/v1/status"} {
		served := nodetest.AdminRead(t, r.n, path)
		if strings.Contains(served, "made-up") || strings.Contains(served, "6d6164652d7570") {
			t.Errorf("%s tells what was written", path)
		}
	}
}

// A lockdown that lets a client find the machine by its light lets a command do so too.
func TestIPMIOEMIdentify(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface", append(indicated(true),
		machines.Replace(surfaceSet, ", identify: {at: \""+theSystem+"#/LocationIndicatorActive\", lit: true, off: false}", ""),
		machines.Replace("families/plain.yaml", "defaults:\n",
			"defaults:\n  ipmi: {oem: {from: manual, value: [{netFn: 0x34, command: 1, level: operator, write: {at: \""+
				theSystem+"#/LocationIndicatorActive\", words: {\"true\": 1, \"false\": 0}}}]}}\n"))...))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
	l.answers("in lockdown", s, 0, 0x34, 1, 1)
	if got := servedLiteral(t, r, theSystem, "/LocationIndicatorActive"); got != "true" {
		t.Errorf("Redfish shows %s, want it lit", got)
	}
}

// Each level judges the commands of its image's profile by the state that a node starts there with, however it came there.
func TestIPMIOEMLevels(t *testing.T) {
	t.Parallel()
	const l1, l2 = "IMG-ALPHA-STD-L1.bin", "IMG-ALPHA-STD-L2.bin"
	shows := func(t *testing.T, r *replay, what string, want byte) {
		t.Helper()
		got := r.n.current().IPMITable(t.Context(), func() error { return nil }).OEMAnswer(0)
		if !bytes.Equal(got, []byte{want}) {
			t.Errorf("%s the command answers % x, want %d", what, got, want)
		}
	}
	t.Run("each of its own image", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "levels", imaged("L1", l1, 7), imaged("L2", l2, 8)))
		shows(t, r, "at the start", 7)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		shows(t, r, "after a move", 8)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		shows(t, r, "after the move back", 7)
		operated(t, r.n, "firmware", `{"component":"bmc","firmware":"image","slot":"active","version":"`+l2+`"}`)
		shows(t, r, "after an update", 8)
	})
	t.Run("of another's image", func(t *testing.T) {
		t.Parallel()
		changes := []machines.Change{imaged("L1", l1, 7), imaged("L2", l1, 8)}
		r := modelServed(t, levelRig(t, "levels", changes...))
		at2 := modelledCfg(t, craftedNamed(t, "levels", changes...), "b2")
		_, started := at2.New(t, clock.NewDriven(epoch))
		want := "families/levels.yaml: /ipmi/oem/value/0/answer/0/source: " + controller.ErrOEMValue.Error()
		for by, err := range map[string]error{"a move": r.n.level("b2"), "a check": at2.Check(t), "a start": started} {
			var bad *CommandError
			if !errors.As(err, &bad) || bad.Error() != want {
				t.Errorf("%s: %v, want %q", by, err, want)
			}
		}
		shows(t, r, "after the refusal", 7)
	})
}

// imaged gives the levels machine IPMI at the level named, and the profile of its image a command that answers n for image.
func imaged(level, image string, n int) machines.Change {
	set := machines.Replace("platforms/levels/controllers/bmc/"+level+".yaml", "stated:\n", "ipmi: {}\nstated:\n")
	to := "    channel: STD\n    version: " + level + "\n    profile:\n"
	row := machines.Replace("families/levels.yaml", "  - line: ALPHA\n"+to, "  - line: ALPHA\n"+to+
		"      ipmi: {oem: {from: manual, value: [{netFn: 0x34, command: 1, level: user, "+
		"answer: [{source: bmc.image.active, words: {"+image+": "+strconv.Itoa(n)+"}}]}]}}\n")
	return func(dir string) error { return errors.Join(set(dir), row(dir)) }
}

// A stale surface answers every row from one copy, and what a command does reaches the controller.
func TestIPMIOEMStale(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, "\nipmi:\n",
		"\n  surface-life: {ipmi: {restart: 30s}}\nipmi:\n")))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	holds(t, r, "card1.temp0", "40")
	ipmiSet(t, r.n, "stale", 204)
	operated(t, r.n, "remove", `{"component":"card1"}`)
	l.answers("set while it is stale", s, 0, countedOEM, rackCommand, racked("row 9")...)
	l.wantCard("stale", s, 1, 40, "SYN-CRD-0001")
	l.wantRack("stale", s, "rack 7 unit 3")
	if got := shownText(t, r, theManager, "/ServiceIdentification"); got != "row 9" {
		t.Errorf("Redfish shows %q, want what was set", got)
	}
	ipmiSet(t, r.n, "up", 204)
	l.wantCard("up again", s, 0, 0, "SYN-CRD-0001")
	l.wantRack("up again", s, "row 9")
}

// A fault finds a command by its function and number, as it does tyto's own, and stands in its place.
func TestIPMIOEMFault(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	armed(t, r.n, `{"kind":"ipmi-code","netFn":50,"command":17,"code":195,"count":1}`)
	l.answers("another command", s, 0, countedOEM, boardCommand)
	l.answers("under the fault", s, 0xc3, countedOEM, rackCommand, racked("row 9")...)
	l.wantRack("after the fault", s, "rack 7 unit 3")
	wantApplied(t, r.n, "the fault", 1)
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

// capturedAccount has the capture hold an account, and the set keep every user name that it may as a setting.
func capturedAccount() []machines.Change {
	const managers = "{resources: [/redfish/v1/Managers/1]"
	return append(withAccounts("counted"),
		machines.Replace(countedSet, managers+"}", managers+", pointers: [{pointer: /UserName, kind: string}]}"),
		machines.Replace(countedMachine, "name: Accounts, members: []}\n",
			"name: Accounts, members: ["+accountsPath+"/2]}\n  - path: "+accountsPath+"/2\n    style: bmc\n"+
				"    allow: GET, PATCH\n    build: ManagerAccount\n    version: v1_14_1\n"+
				"    body: {Name: Account, UserName: made, Password: \"****\", RoleId: Operator, Enabled: true}\n"))
}

// An answer says a signal fixed in exponent form as a text, which takes it whole.
func TestIPMIOEMFixed(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", fixedRate, machines.Replace(countedFamily, oemFrom,
		oemFrom+"        - {netFn: 0x34, command: 1, level: user, answer: [{source: \"q:chassis.rate0\", text: 10}]}\n")))
	advanced(t, r.n, "1s")
	l := lanOf(t, r)
	if got := l.answers("a signal's text", l.in(replayAccount), 0, 0x34, 1); string(got) != "1.5e-254\x00\x00" {
		t.Errorf("the signal is % x, want its text and two zeros", got)
	}
}

// What the machine can never have, or the capture does not, is refused by a check and by a start alike.
func TestIPMIOEMRefused(t *testing.T) {
	t.Parallel()
	shows := func(source, form string) string {
		return "answer: [{value: \"00\"}, {source: \"" + source + "\", " + form + "}]"
	}
	sets := func(at, form string) string { return "write: {at: \"" + at + "\", " + form + "}" }
	const source, at = "answer/1/source", "write/at"
	for _, c := range []struct {
		name, row, key string
		want           error
	}{
		{"an act there is not", "act: controller-reset", "act", errNoAct},
		{"a key that is none", shows("card1", "integer: 1"), source, errNoSource},
		{"a key that the machine never holds", shows("q:card9.temp0", "integer: 1"), source, errNoSource},
		{"a number of a signal fixed in exponent form", shows("q:chassis.rate0", "integer: 1"), source, errFixed},
		{"a part there is not", shows("c:card9", "words: {present: 1}"), source, errNoPart},
		{"a word of no presence", shows("c:card1", "words: {Enabled: 1}"), "answer/1/words", errNoWord},
		{"words that leave out a state", shows("host.power", "words: {\"off\": 0, \"on\": 1}"), "answer/1/words", errFewWords},
		{"words that leave out a presence", shows("c:card1", "words: {present: 1}"), "answer/1/words", errFewWords},
		{"a word that the key never has", shows("host.power", "words: {\\\"On\\\": 1}"), "answer/1/words", errNoWord},
		{"a key that starts with no number", shows("host.power", "integer: 1"), source, controller.ErrOEMValue},
		{"a key that starts with another word", shows("q:card1.serial", "words: {other: 0}"), source, controller.ErrOEMValue},
		{"a key that starts with no version", shows("host.power", "version: device"), source, controller.ErrOEMValue},
		{"a place of no version", shows(theManager+"#/Name", "version: device"), source, controller.ErrOEMValue},
		{"no such resource", shows("/redfish/v1/Managers/2#/Name", "text: 8"), source, controller.ErrOEMPlace},
		{"an object", shows(theManager+"#/LogServices", "text: 8"), source, controller.ErrOEMPlace},
		{"a text that is no number", shows(theManager+"#/Name", "integer: 1"), source, controller.ErrOEMValue},
		{"a number past its bytes", shows("/redfish/v1/Chassis/1/Sensors/CardErrors#/Reading", "integer: 2"), source,
			controller.ErrOEMValue},
		{"a write at no property", sets(theManager+"#/Nothing", "text: 8"), at, controller.ErrOEMPlace},
		{"a write that no PATCH makes", sets(countedChassis+"#/AssetTag", "text: 8"), at, controller.ErrOEMSet},
		{"a write of an account's name", sets(accountsPath+"/2#/UserName", "text: 8"), at, controller.ErrOEMLive},
		{"a write of an account's password", sets(accountsPath+"/2#/Password", "text: 20"), at, controller.ErrOEMLive},
		{"an account's password", shows(accountsPath+"/2#/Password", "text: 20"), source, controller.ErrOEMLive},
		{"how many accounts there are", shows(accountsPath+"#/Members@odata.count", "integer: 1"), source, controller.ErrOEMLive},
		{"how many sessions there are", shows("/redfish/v1/SessionService/Sessions#/Members@odata.count", "integer: 1"), source,
			controller.ErrOEMLive},
		{"an entry of a log", shows(theManager+"/LogServices/Events/Entries/3#/Message", "text: 8"), source,
			controller.ErrOEMLive},
		{"how many entries a log has", shows(theManager+"/LogServices/Events/Entries#/Members@odata.count", "integer: 1"), source,
			controller.ErrOEMLive},
		{"an entity tag", shows(theManager+"#/@odata.etag", "text: 8"), source, controller.ErrOEMLive},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cfg := levelRig(t, "counted", append(capturedAccount(), machines.Replace(countedFamily, oemFrom,
				oemFrom+"        - {netFn: 0x34, command: 1, level: user, "+strings.ReplaceAll(c.row, "\\\"", "\"")+"}\n"),
				fixedRate)...)
			_, started := cfg.New(t, clock.NewDriven(epoch))
			want := "families/counted.yaml: /ipmi/oem/value/0/" + c.key + ": " + c.want.Error()
			for by, err := range map[string]error{"a check": cfg.Check(t), "a start": started} {
				var bad *CommandError
				if !errors.As(err, &bad) || bad.Error() != want {
					t.Errorf("%s: %v, want %q", by, err, want)
				}
			}
		})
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

// A move to a level whose capture cannot have the commands is refused, and the node goes on at its own.
func TestIPMIOEMMoveRefused(t *testing.T) {
	t.Parallel()
	const dated = `v2-00, DateTime: "2026-01-01T02:00:00+02:00",` + "\n      ServiceIdentification: "
	r := modelServed(t, levelRig(t, "counted", append(countedApart(),
		machines.Replace(countedMachine, dated+"rack 7 unit 3", dated+"null"))...))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	var bad *CommandError
	err := r.n.level("b2")
	want := "families/counted.yaml: /ipmi/oem/value/3/answer/0/source: " + controller.ErrOEMPlace.Error()
	if !errors.As(err, &bad) || bad.Error() != want {
		t.Errorf("the move: %v, want %q", err, want)
	}
	adminWant(t, r.n, 400, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	l.wantRack("after the refusal", s, "rack 7 unit 3")
}
