// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

const (
	replaceAt = "/admin/v1/machine/replace"
	removeAt  = "/admin/v1/machine/remove"
	reseatAt  = "/admin/v1/machine/reseat"
	theBMC    = `{"component":"bmc"}`
	countedHW = "platforms/counted/hardware.yaml"
)

// parted is the changes that make the counted machine's BMC a part of it, whose numbers no row binds, on a board that has the
// machine's.
func parted(more ...machines.Change) []machines.Change {
	return slices.Concat(boarded(), []machines.Change{machines.Replace(countedHW, "  card1: {kind: card}\n",
		"  card1: {kind: card}\n  bmc: {kind: bmc}\n")}, more)
}

func partedRun(t *testing.T, more ...machines.Change) *replay {
	t.Helper()
	return modelServed(t, levelRig(t, "counted", parted(more...)...))
}

func boots(t *testing.T, n *Node) {
	t.Helper()
	testkit.Must(t, n.clk.Advance(n.model.bootTime("bmc")))
}

// noted is what r shows of the hardware that a BMC stands on, and of the computer.
func noted(t *testing.T, r *replay) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, place := range []string{countedOne + "#/SerialNumber", countedOne + "#/UUID", countedBox + "#/SerialNumber",
		boardNICs + "/1#/MACAddress", cardAt + "#/SerialNumber", countedOne + "#/PowerState"} {
		path, pointer, _ := strings.Cut(place, "#")
		out[place] = nodetest.ShownText(t, r, path, pointer)
	}
	_, state := machineHolds(t, r.n)
	out["resets"] = state[statekey.Region("host", statekey.Resets).String()]
	return out
}

// A new BMC holds nothing of the old one's, on either surface, and what the board and the computer have stays.
func TestBMCReplaced(t *testing.T) {
	r := partedRun(t)
	bmcNIC, was := nodetest.TheOnlyLAN, noted(t, r)
	l := lanOf(t, r)
	inventory := l.Device(l.Operates(), 0, 8)
	started := snapshotOf(t, r.n)
	if got := r.Fetch(t, "PATCH", countedBMC, `{"ServiceIdentification":"mine"}`); got.Status/100 != 2 {
		t.Fatalf("a client's setting = %d", got.Status)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/log", `{"controller":"bmc","log":"events","entry":"note"}`)
	adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set",
		`{"controller":"bmc","path":"`+countedBMC+`","pointer":"/Model","value":"pinned"}`)
	token, session := nodetest.LoginAt(t, r.n.RedfishAddr().String(), replayAccount), l.Operates()
	used := snapshotOf(t, r.n)
	adminWant(t, r.n, 204, "POST", replaceAt, theBMC)
	l.wantSilent("the BMC replaced, its boot to come", session)
	boots(t, r.n)
	l.Ended("once the new one has booted", session)
	if got := nodetest.TokenStatus(t, r.n, token); got != 401 {
		t.Errorf("a session of before the replacement reads %d, want 401", got)
	}
	fresh := func(what string, r *replay) {
		t.Helper()
		if got := noted(t, r); !maps.Equal(got, was) {
			t.Errorf("%s: the board and the computer have %v, want %v", what, got, was)
		}
		if got := nodetest.ShownText(t, r, countedBMC, "/ServiceIdentification"); got != "rack 7 unit 3" {
			t.Errorf("%s: the setting is %q, want the captured one", what, got)
		}
		if got := nodetest.ShownText(t, r, countedBMC, "/Model"); got == "pinned" {
			t.Errorf("%s: a value pinned on the old one shows", what)
		}
		if got := nodetest.ShownEntries(t, r); len(got) != 0 {
			t.Errorf("%s: the log has %+v, want none", what, got)
		}
	}
	fresh("replaced", r)
	mac := nodetest.ShownText(t, r, bmcNIC, "/MACAddress")
	other := nodetest.ShownText(t, r, bmcNIC, "/PermanentMACAddress")
	if !strings.HasPrefix(mac, "02:5A:5A:") || strings.ReplaceAll(strings.ToLower(mac), ":", "-") != other {
		t.Errorf("the new BMC has the addresses %s and %s, want one that is locally administered", mac, other)
	}
	if got := nodetest.ShownText(t, r, countedBMC, "/SerialNumber"); got != "N/A" {
		t.Errorf("the placeholder of its serial number is %q", got)
	}
	if got := l.Device(l.Operates(), 0, 8); string(got) != string(inventory) {
		t.Error("the inventory of the system and the chassis changed")
	}
	after := snapshotOf(t, r.n)

	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", used)
	if got := nodetest.ShownText(t, r, bmcNIC, "/MACAddress"); got != "02:00:5E:00:00:08" || len(shownEntries(t, r)) != 3 {
		t.Errorf("a snapshot of before gives the address %s and %d entries", got, len(shownEntries(t, r)))
	}
	again := partedRun(t)
	adminWant(t, again.n, 204, "POST", "/admin/v1/restore", after)
	for what, x := range map[string]*replay{"restored": r, "restored in another run": again} {
		adminWant(t, x.n, 204, "POST", "/admin/v1/restore", after)
		fresh(what, x)
		if got := nodetest.ShownText(t, x, bmcNIC, "/MACAddress"); got != mac {
			t.Errorf("%s: the address is %s, want %s", what, got, mac)
		}
	}
	// The same acts give the same numbers, and the next BMC has others.
	adminWant(t, again.n, 204, "POST", "/admin/v1/restore", started)
	seen := map[string]bool{"02:00:5E:00:00:08": true}
	for i := range 3 {
		adminWant(t, again.n, 204, "POST", replaceAt, theBMC)
		boots(t, again.n)
		got := nodetest.ShownText(t, again, bmcNIC, "/MACAddress")
		if seen[got] || i == 0 && got != mac {
			t.Errorf("replacement %d gives the address %s, after %v; the first gave %s before", i+1, got, seen, mac)
		}
		seen[got] = true
	}
}

// The address that is drawn is none that another part has: neither one that it started with nor one that it was given since.
func TestBMCAddressDrawnApart(t *testing.T) {
	t.Parallel()
	drawn := func(r *replay) string {
		t.Helper()
		adminWant(t, r.n, 204, "POST", replaceAt, `{"component":"bmc","serial":"B-1"}`)
		boots(t, r.n)
		return nodetest.ShownText(t, r, nodetest.TheOnlyLAN, "/MACAddress")
	}
	mac := drawn(partedRun(t))
	if again := drawn(partedRun(t)); again != mac {
		t.Fatalf("the same serial number gives %s and then %s", mac, again)
	}
	given := partedRun(t)
	patched(t, given, ofResource(boardNICs+"/1", "mac", mac))
	if got := drawn(given); got == mac {
		t.Errorf("the new BMC has %s, which the board was given", got)
	}
	if got := drawn(partedRun(t, machines.Replace(countedFile, "02:00:5E:00:10:01", mac))); got == mac {
		t.Errorf("the new BMC has %s, with which the board started", got)
	}
}

// The numbers of a new BMC as an operator states them, and what is refused.
func TestBMCNumbersStated(t *testing.T) {
	t.Parallel()
	bmcNIC := nodetest.TheOnlyLAN
	body := func(serial, path, name, text string) string {
		return fmt.Sprintf(`{"component":"bmc","serial":%q,"resources":{%q:{%q:%q}}}`, serial, path, name, text)
	}
	r := partedRun(t)
	seq := adminRead[bodies.MachineState](t, r.n, "machine").Seq
	for name, c := range map[string][2]string{
		"the UUID of the system, which its manager shows": {body("B-1", countedBMC, "uuid", unitUUID),
			countedBMC + `","name":"uuid`},
		"a number of the board": {body("B-1", countedOne, "serial", "S"),
			countedOne + `","name":"serial`},
		"a MAC address of a group": {body("B-1", bmcNIC, "mac", "03:00:5E:00:40:01"),
			bmcNIC + `","name":"mac`},
		"a number that the resource has not": {body("B-1", bmcNIC, "uuid", unitUUID),
			bmcNIC + `","name":"uuid`},
		"a number of a card's replacement": {
			strings.Replace(body("B-1", bmcNIC, "mac", "02:00:5E:00:40:01"), `"bmc"`, `"card1"`, 1),
			bmcNIC + `","name":"mac`},
	} {
		want := `{"reason":"invalid","resource":"` + c[1] + "\"}\n"
		if code, got := adminSend(t, r.n, "POST", replaceAt, c[0]); code != 400 || got != want {
			t.Errorf("%s = %d %s, want 400 %s", name, code, got, want)
		}
	}
	for _, b := range []string{`{"component":"none"}`, `{"component":"none","serial":"S"}`} {
		adminWant(t, r.n, 400, "POST", replaceAt, b)
	}
	if got := adminRead[bodies.MachineState](t, r.n, "machine").Seq; got != seq {
		t.Errorf("the refused calls went from %d to %d", seq, got)
	}
	adminWant(t, r.n, 204, "POST", replaceAt, body("B-1", bmcNIC, "mac", "02:00:5e:00:40:01"))
	boots(t, r.n)
	shows(t, "stated", r, map[string]string{bmcNIC + "#/MACAddress": "02:00:5E:00:40:01",
		bmcNIC + "#/PermanentMACAddress": "02-00-5e-00-40-01"})
	if _, state := machineHolds(t, r.n); state[statekey.Serial("bmc").String()] != "B-1" {
		t.Error("the machine does not hold the serial number of its BMC")
	}
	seq = adminRead[bodies.MachineState](t, r.n, "machine").Seq
	twice := `{"reason":"contradicted","resource":"` + countedBMC + `","name":"serial"}` + "\n"
	if code, got := adminSend(t, r.n, "POST", replaceAt, body("B-2", countedBMC, "serial", "B-3")); code != 400 || got != twice {
		t.Errorf("two serial numbers for the one = %d %s, want 400 %s", code, got, twice)
	}
	if got := adminRead[bodies.MachineState](t, r.n, "machine").Seq; got != seq {
		t.Errorf("the refused call went from %d to %d", seq, got)
	}
	adminWant(t, r.n, 204, "POST", replaceAt, body("B-3", countedBMC, "serial", " B-3 "))
	boots(t, r.n)
	shows(t, "a serial number where there was none", r, map[string]string{countedBMC + "#/SerialNumber": "B-3"})
}

// What is wrong with a number of a new part has the answer that it has where the part keeps its place.
func TestNumbersRefusedAlike(t *testing.T) {
	r := modelServed(t, modelledCfg(t, machines.Named(t, "integrity"), "b1"))
	seq := adminRead[bodies.MachineState](t, r.n, "machine").Seq
	for what, c := range map[string][2]string{
		"a control character in a serial number": {"serial", `A\u0001B`},
		"a control character in a part number":   {"part-number", `A\u0001B`},
		"a blank part number":                    {"part-number", " "},
		"no address":                             {"mac.P1", "N/A"},
		"the address of a group":                 {"mac.P1", "03:00:5E:00:40:01"},
		"a number that no row gives":             {"mac.P7", "02:00:5E:00:40:01"},
	} {
		name, text := c[0], c[1]
		with := `"identity":{"` + name + `":"` + text + `"}`
		if name == "serial" {
			with = `"serial":"` + text + `"`
		}
		want := `{"reason":"invalid","part":"nic1","name":"` + name + `"}` + "\n"
		for call, b := range map[[2]string]string{{"PATCH", identityAt}: `{"parts":{"nic1":{"` + name + `":"` + text + `"}}}`,
			{"POST", replaceAt}: `{"component":"nic1",` + with + `}`} {
			if code, got := adminSend(t, r.n, call[0], call[1], b); code != 400 || got != want {
				t.Errorf("%s: %s = %d %s, want 400 %s", what, call[1], code, got, want)
			}
		}
	}
	if got := adminRead[bodies.MachineState](t, r.n, "machine").Seq; got != seq {
		t.Errorf("the refused calls went from %d to %d", seq, got)
	}
}

// A manager whose numbers are its own shows those of the new one, and the first one's serial number brings the first's back.
func TestBMCOwnNumbers(t *testing.T) {
	t.Parallel()
	const own = "0b8f2c1d-4e5a-4b6c-9d7e-8f9a0b1c2d3e"
	r := partedRun(t, machines.Replace(countedFile,
		strings.ToUpper(unitUUID)+", SerialNumber: N/A", own+", SerialNumber: SYN-BMC-0001"))
	at := []string{countedBMC + "#/UUID", countedBMC + "#/SerialNumber", nodetest.TheOnlyLAN + "#/MACAddress"}
	reads := func() map[string]string {
		out := map[string]string{}
		for _, place := range at {
			path, pointer, _ := strings.Cut(place, "#")
			out[place] = nodetest.ShownText(t, r, path, pointer)
		}
		return out
	}
	first := reads()
	adminWant(t, r.n, 204, "POST", replaceAt, theBMC)
	boots(t, r.n)
	for place, text := range reads() {
		if text == first[place] || len(text) != len(first[place]) {
			t.Errorf("%s is %q, want another in the form of %q", place, text, first[place])
		}
	}
	shows(t, "the board's", r, map[string]string{countedOne + "#/UUID": unitUUID, "/redfish/v1#/UUID": unitUUID})
	adminWant(t, r.n, 204, "POST", replaceAt, `{"component":"bmc","serial":"SYN-BMC-0001"}`)
	boots(t, r.n)
	if got := reads(); !maps.Equal(got, first) {
		t.Errorf("the first one, back, has %v, want %v", got, first)
	}
}

// A BMC that is out answers nothing and does nothing, and the one put back is the same: its settings, log and numbers are there.
func TestBMCOutAndBack(t *testing.T) {
	r := partedRun(t)
	l := lanOf(t, r)
	r.Fetch(t, "PATCH", countedBMC, `{"ServiceIdentification":"mine"}`)
	session, token := l.Operates(), nodetest.LoginAt(t, r.n.RedfishAddr().String(), replayAccount)
	in := snapshotOf(t, r.n)
	was := noted(t, r)
	out := func(what string) {
		t.Helper()
		l.wantSilent(what, session)
		if status := r.StatusOf("GET", countedOne); status != 0 {
			t.Errorf("%s: Redfish answers %d", what, status)
		}
		_, state := machineHolds(t, r.n)
		if state["host.power"] != "on" || state[statekey.Region("host", statekey.Resets).String()] != was["resets"] {
			t.Errorf("%s: the computer did not run on", what)
		}
	}
	adminWant(t, r.n, 204, "POST", removeAt, theBMC)
	out("taken out")
	testkit.Must(t, r.n.clk.Advance(time.Hour))
	out("an hour later")
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/remove", `{"component":"card1"}`)
	gone := snapshotOf(t, r.n)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", in)
	if got := r.StatusOf("GET", countedOne); got != 200 {
		t.Errorf("a snapshot that has it in: Redfish answers %d", got)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", gone)
	out("a snapshot that has it out")
	for _, act := range []string{"ac-loss", "ac-restore"} {
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/"+act, `{"feed":"feed-a"}`)
		testkit.Must(t, r.n.clk.Advance(time.Hour))
		if status := r.StatusOf("GET", countedOne); status != 0 {
			t.Errorf("after %s the BMC, which is out, answers %d", act, status)
		}
	}
	adminWant(t, r.n, 204, "POST", reseatAt, theBMC)
	if !r.n.current().Down() {
		t.Error("it answers before its boot")
	}
	boots(t, r.n)
	l.Ended("back in", session)
	if got := nodetest.TokenStatus(t, r.n, token); got != 401 {
		t.Errorf("a session of before reads %d, want 401", got)
	}
	if got := nodetest.ShownText(t, r, countedBMC, "/ServiceIdentification"); got != "mine" {
		t.Errorf("the setting is %q, want the client's", got)
	}
	entries := nodetest.ShownEntries(t, r)
	if len(entries) != 2 {
		t.Errorf("the log has %+v, want the two captured and nothing of what came while it was out", entries)
	}
	shows(t, "back in", r, map[string]string{nodetest.TheOnlyLAN + "#/MACAddress": "02:00:5E:00:00:08"})

	adminWant(t, r.n, 204, "POST", removeAt, theBMC)
	adminWant(t, r.n, 204, "POST", replaceAt, theBMC)
	boots(t, r.n)
	if got := nodetest.ShownText(t, r, countedBMC, "/ServiceIdentification"); got != "rack 7 unit 3" {
		t.Errorf("another one in the place of one taken out has the setting %q", got)
	}
}

// The schedule takes the act, the changes tell of it, and each node of several gets numbers of its own.
func TestBMCReplacedByScheduleOnNodes(t *testing.T) {
	t.Parallel()
	r := partedRun(t)
	before := adminRead[bodies.MachineState](t, r.n, "machine").Seq
	adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add", `{"after":"1s","act":"machine-replace","body":`+theBMC+`}`)
	adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"1s"}`)
	boots(t, r.n)
	mac := nodetest.ShownText(t, r, nodetest.TheOnlyLAN, "/MACAddress")
	told := map[string]string{}
	for _, c := range adminRead[bodies.MachineChanges](t, r.n, fmt.Sprintf("machine/changes?after=%d", before)).Changes {
		if c.Value != nil {
			told[c.Key] = *c.Value
		}
	}
	if at := "q:" + nodetest.TheOnlyLAN + "#/MACAddress"; told[at] != mac || !strings.HasPrefix(mac, "02:5A:5A:") {
		t.Errorf("the changes tell %v, want the address %s", told, mac)
	}
	if _, has := told[statekey.Serial("bmc").String()]; !has {
		t.Errorf("the changes tell no serial number: %v", told)
	}
	nodes := replicasOf(t, levelRig(t, "counted", parted()...), "lab")
	macs := []string{}
	for _, x := range nodes {
		macs = append(macs, nodetest.ShownText(t, x, nodetest.TheOnlyLAN, "/MACAddress"))
	}
	adminWant(t, nodes[0].n, 204, "POST", replaceAt, theBMC)
	boots(t, nodes[0].n)
	if got := nodetest.ShownText(t, nodes[1], nodetest.TheOnlyLAN, "/MACAddress"); got != macs[1] {
		t.Errorf("the second node's BMC has %s, want %s", got, macs[1])
	}
	adminWant(t, nodes[1].n, 204, "POST", replaceAt, theBMC)
	boots(t, nodes[1].n)
	for i, x := range nodes {
		got := nodetest.ShownText(t, x, nodetest.TheOnlyLAN, "/MACAddress")
		if slices.Contains(macs, got) {
			t.Errorf("node %d has the address %s, which one had before: %v", i+1, got, macs)
		}
		macs = append(macs, got)
	}
}

// What clients changed of who may log in goes with the BMC, at whatever level the node is, and one that is out is out at the
// level that the node is moved to.
func TestBMCAccountsAndLevels(t *testing.T) {
	t.Parallel()
	r, made, changed, _ := ipmiWritten(t, &guardedBuffer{}, "L1", "L2")
	adminWant(t, r.n, 204, "POST", removeAt, theBMC)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	boots(t, r.n)
	if status := r.StatusOf("GET", "/redfish/v1"); status != 0 {
		t.Errorf("moved to another level while it is out, the BMC answers %d", status)
	}
	adminWant(t, r.n, 204, "POST", reseatAt, theBMC)
	boots(t, r.n)
	if a, b := r.ReadsAs(t, made), r.ReadsAs(t, changed); a != 200 || b != 200 {
		t.Errorf("the same one, back in, answers its accounts %d and %d", a, b)
	}
	adminWant(t, r.n, 204, "POST", replaceAt, theBMC)
	boots(t, r.n)
	l := lanOf(t, r)
	for name, a := range map[string]struct {
		account int
		want    int
	}{"the one it started with": {r.ReadsAs(t, replayAccount), 200}, "a client's": {r.ReadsAs(t, made), 401},
		"the changed password": {r.ReadsAs(t, changed), 401}} {
		if a.account != a.want {
			t.Errorf("%s reads %d on the new one, want %d", name, a.account, a.want)
		}
	}
	l.In(replayAccount)
	if _, err := l.Login(changed); err == nil {
		t.Error("the new one takes the changed password over IPMI")
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
	if got := r.ReadsAs(t, changed); got != 401 {
		t.Errorf("moved back, the changed password reads %d, want 401", got)
	}
}

// A controller behind the BMC is a part too: out, the BMC answers for it that it is not ready, and goes on itself.
func TestRelayedControllerOut(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "relay"))
	const behind = "/redfish/v1/Systems/Board_0/Processors/Accel_1"
	const ctl = `{"component":"relayctl"}`
	want := func(what string, own, relayed int) {
		t.Helper()
		if a, b := r.StatusOf("GET", "/redfish/v1"), r.StatusOf("GET", behind); a != own || b != relayed {
			t.Errorf("%s: the BMC answers %d and for the other %d, want %d and %d", what, a, b, own, relayed)
		}
	}
	later := func() { testkit.Must(t, r.n.clk.Advance(time.Hour)) }
	want("as it starts", 200, 200)
	adminWant(t, r.n, 204, "POST", removeAt, ctl)
	later()
	want("taken out", 200, 503)
	adminWant(t, r.n, 204, "POST", reseatAt, ctl)
	later()
	want("put back", 200, 200)
	// The board that carries it takes it out too, and brings the same one back.
	adminWant(t, r.n, 204, "POST", removeAt, `{"component":"board"}`)
	later()
	want("its board out", 200, 503)
	adminWant(t, r.n, 204, "POST", reseatAt, `{"component":"board"}`)
	later()
	want("its board back", 200, 200)
	adminWant(t, r.n, 204, "POST", removeAt, theBMC)
	later()
	want("the BMC out", 0, 0)
	adminWant(t, r.n, 204, "POST", replaceAt, theBMC)
	later()
	want("another BMC", 200, 200)
	adminWant(t, r.n, 204, "POST", replaceAt, ctl)
	later()
	want("another one behind it", 200, 200)
}

// The operator resets no controller that is out, at once or by the schedule, nor one that went down first, and none boots of it.
func TestResetOfControllerOut(t *testing.T) {
	const relayCtl, behind = `{"component":"relayctl"}`, "/redfish/v1/Systems/Board_0/Processors/Accel_1"
	const relayed = `{"controller":"satellite"}`
	refused := func(t *testing.T, n *Node, who string) {
		t.Helper()
		adminWant(t, n, 409, "POST", resetAt, who, "absent")
		adminWant(t, n, 409, "POST", factoryAt, who, "absent")
		adminWant(t, n, 409, "POST", "/admin/v1/controller/log",
			strings.TrimSuffix(who, "}")+`,"log":"events","entry":"note"}`, "absent")
		for _, act := range []string{"controller-reset", "controller-factory-default"} {
			adminWant(t, n, 200, "POST", "/admin/v1/schedule/add", `{"after":"0s","act":"`+act+`","body":`+who+`}`)
			rows := n.sched.List().Entries
			if last := rows[len(rows)-1]; last.State != nodeapi.Failed || last.Reason != "absent" {
				t.Errorf("the scheduled %s is %s for %q", act, last.State, last.Reason)
			}
		}
		testkit.Must(t, n.clk.Advance(time.Hour))
	}
	for name, part := range map[string]string{"by itself": theBMC, "with its board": `{"component":"chassis"}`} {
		t.Run("the BMC, out "+name, func(t *testing.T) {
			r := partedRun(t, machines.Replace(countedHW, "bmc: {kind: bmc}", "bmc: {kind: bmc, board: chassis}"))
			r.Fetch(t, "PATCH", countedBMC, `{"ServiceIdentification":"mine"}`)
			adminWant(t, r.n, 204, "POST", removeAt, part)
			refused(t, r.n, bmcBody)
			if status := r.StatusOf("GET", countedOne); status != 0 {
				t.Errorf("it answers %d", status)
			}
			adminWant(t, r.n, 204, "POST", reseatAt, part)
			boots(t, r.n)
			if got := nodetest.ShownText(t, r, countedBMC, "/ServiceIdentification"); got != "mine" {
				t.Errorf("back in, its setting is %q, want the client's", got)
			}
			adminWant(t, r.n, 204, "POST", factoryAt, bmcBody)
			boots(t, r.n)
			if got := nodetest.ShownText(t, r, countedBMC, "/ServiceIdentification"); got == "mine" {
				t.Error("back in, a reset to factory leaves the client's setting")
			}
		})
	}
	for name, down := range map[string]bool{"one behind it": false, "one behind it that is down": true} {
		t.Run(name, func(t *testing.T) {
			r := modelServed(t, levelRig(t, "relay"))
			if down {
				panicsOnce(t, 1, "satellite")
				r.StatusOf("GET", behind)
			}
			adminWant(t, r.n, 204, "POST", removeAt, relayCtl)
			refused(t, r.n, relayed)
			if _, is := r.n.lifeNow().relays["satellite"].current(); is != down {
				t.Errorf("it is down: %t, want %t", is, down)
			}
			if got := r.StatusOf("GET", behind); got != 503 {
				t.Errorf("the BMC answers %d for it, want 503", got)
			}
			adminWant(t, r.n, 204, "POST", resetAt, bmcBody)
			adminWant(t, r.n, 204, "POST", reseatAt, relayCtl)
			adminWant(t, r.n, 204, "POST", resetAt, relayed)
			testkit.Must(t, r.n.clk.Advance(time.Hour))
			if got := r.StatusOf("GET", behind); got != 200 {
				t.Errorf("back in and reset, it answers %d, want 200", got)
			}
		})
	}
}

// One behind the BMC that is down after a panic is another once it is replaced, and answers.
func TestRelayedControllerReplacedWhileDown(t *testing.T) {
	r := modelServed(t, levelRig(t, "relay"))
	const behind = "/redfish/v1/Systems/Board_0/Processors/Accel_1"
	panicsOnce(t, 1, "satellite")
	if got := r.StatusOf("GET", behind); got != 503 {
		t.Fatalf("the request it panicked in = %d, want 503", got)
	}
	adminWant(t, r.n, 204, "POST", replaceAt, `{"component":"relayctl"}`)
	testkit.Must(t, r.n.clk.Advance(time.Hour))
	if got := r.StatusOf("GET", behind); got != 200 {
		t.Errorf("replaced, it answers %d, want 200", got)
	}
}

// What a controller that the node serves nothing of at its bundle holds is aside, and another in its place has none there either.
func TestDarkControllerReplaced(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "pair", farLogged()...))
	moves := func(bundle string) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
		testkit.Must(t, r.n.clk.Advance(time.Hour))
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/log", `{"controller":"far","log":"notes","entry":"note"}`)
	moves("b2")
	moves("b1")
	if got := servedLiteral(t, r, farNotes+"/Entries", "/Members@odata.count"); got != "1" {
		t.Fatalf("the same one has %s entries, want its own", got)
	}
	moves("b2")
	adminWant(t, r.n, 204, "POST", replaceAt, `{"component":"farfw"}`)
	moves("b1")
	if got := servedLiteral(t, r, farNotes+"/Entries", "/Members@odata.count"); got != "0" {
		t.Errorf("another one has %s entries of the one before", got)
	}
}

// A BMC whose image is on a part of its own is lost with that part, and boots again with another in the place of it: it is the
// same BMC, with its settings.
func TestImagePartReplaced(t *testing.T) {
	t.Parallel()
	const hw = "platforms/counted/hardware.yaml"
	r := partedRun(t, machines.Replace(hw, "  bmc: {kind: bmc}\n",
		"  bmc: {kind: bmc}\n  chip: {kind: flash, firmware: [image]}\n"),
		machines.Replace(hw, "power: host}\n", "power: host, flash: [chip]}\n"),
		machines.Replace(hw, "statechart:\n",
			"firmwareRules:\n  flash.image: {realisedBy: controller-reset, interrupted: dark}\nstatechart:\n"),
		machines.Replace("platforms/counted/bundles/b1.yaml", "controllers:", "components: {flash.image: \"1.0\"}\ncontrollers:"),
		machines.Replace(countedSet, "stated:\n",
			"stated:\n  - {at: \"/redfish/v1/Managers/1#/SerialNumber\", source: \"q:chip.serial\"}\n"),
		machines.Replace(countedFile, "SerialNumber: N/A", "SerialNumber: SYN-FLS-0001"))
	r.Fetch(t, "PATCH", countedBMC, `{"ServiceIdentification":"mine"}`)
	images := []machine.FlashImage{{Component: "chip", Firmware: "image", Version: "2.0", For: time.Minute}}
	if got := r.n.model.m.Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: "bmc"},
		Act: machine.Flash{Images: images}}); got.Outcome != machine.Applied {
		t.Fatalf("the flash is %+v", got)
	}
	adminWant(t, r.n, 204, "POST", reseatAt, `{"component":"chip"}`)
	if !r.n.current().Down() {
		t.Fatal("a BMC with no image answers")
	}
	adminWant(t, r.n, 204, "POST", replaceAt, `{"component":"chip","serial":"SYN-FLS-0002"}`)
	if !r.n.current().Down() {
		t.Error("it answers before its boot")
	}
	boots(t, r.n)
	if got := nodetest.ShownText(t, r, countedBMC, "/ServiceIdentification"); got != "mine" {
		t.Errorf("the setting is %q, want the client's", got)
	}
}

// A BMC that no row knows is the first one or another, as any part is, and what it is given before the first boot is set up only
// while it is the first.
func TestBMCOfTheBaseline(t *testing.T) {
	t.Parallel()
	const second, setUp, later = "SYN-BMC-0002", "02:00:5E:00:40:01", "02:00:5E:00:40:02"
	nic := nodetest.TheOnlyLAN
	served := func(t *testing.T) *replay {
		return partedRun(t, machines.Replace(countedFile, strings.ToUpper(unitUUID)+", SerialNumber: N/A",
			strings.ToUpper(unitUUID)+", SerialNumber: SYN-BMC-0001, PartNumber: BMC-100"))
	}
	replace := func(t *testing.T, r *replay, serial string) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", replaceAt, `{"component":"bmc","serial":"`+serial+`"}`)
		boots(t, r.n)
	}
	is := func(t *testing.T, what string, r *replay, serial, mac string) {
		t.Helper()
		shows(t, what, r, map[string]string{countedBMC + "#/SerialNumber": serial, nic + "#/MACAddress": mac,
			nic + "#/PermanentMACAddress": strings.ToLower(strings.ReplaceAll(mac, ":", "-"))})
	}
	first := func(t *testing.T, r *replay, want bool) {
		t.Helper()
		if got := r.n.modelNow().m.FirstPart("bmc"); got != want {
			t.Errorf("the BMC is the first one: %t, want %t", got, want)
		}
	}
	t.Run("what is set up comes back with the first one, and what another is given does not", func(t *testing.T) {
		r := served(t)
		patched(t, r, ofResource(nic, "mac", setUp))
		replace(t, r, second)
		first(t, r, false)
		patched(t, r, ofResource(nic, "mac", later))
		patched(t, r, ofResource(countedBMC, "part-number", "BMC-200"))
		is(t, "another, given an address", r, second, later)
		replace(t, r, "SYN-BMC-0001")
		first(t, r, true)
		is(t, "the first one", r, "SYN-BMC-0001", setUp)
		shows(t, "the first one", r, map[string]string{countedBMC + "#/PartNumber": "BMC-100"})
		patched(t, r, ofResource(nic, "mac", later))
		replace(t, r, second)
		replace(t, r, "SYN-BMC-0001")
		is(t, "the first one, set up again", r, "SYN-BMC-0001", later)
	})
	t.Run("one that is taken as the first is it, by the serial number that it was given", func(t *testing.T) {
		r := served(t)
		replace(t, r, second)
		patched(t, r, ofResource(nic, "mac", later))
		patched(t, r, ofResource(countedBMC, "serial", "SYN-BMC-0003"))
		if _, state := machineHolds(t, r.n); state[statekey.Serial("bmc").String()] != "SYN-BMC-0003" {
			t.Error("the machine holds another serial number than the BMC shows")
		}
		adminWant(t, r.n, 204, "POST", baselineAt, `{"again":true}`)
		first(t, r, true)
		snap := snapshotOf(t, r.n)
		replace(t, r, "SYN-BMC-0001")
		first(t, r, false)
		other := served(t)
		adminWant(t, other.n, 204, "POST", "/admin/v1/restore", snap)
		for what, x := range map[string]*replay{"in this run": r, "in another": other} {
			replace(t, x, "SYN-BMC-0009")
			replace(t, x, "SYN-BMC-0003")
			first(t, x, true)
			is(t, what, x, "SYN-BMC-0003", later)
		}
	})
	t.Run("a place without a row shows the serial number of the one that is in", func(t *testing.T) {
		r := partedRun(t, machines.Replace(countedFile, "SerialNumber: N/A, Model: SYN-CRD-0001", "SerialNumber: SYN-BMC-0001, "+
			"Model: SYN-BMC-0001"), machines.Replace(countedSet, "stated:\n",
			"stated:\n  - {at: \""+countedBMC+"#/SerialNumber\", source: \"q:bmc.serial\"}\n"))
		replace(t, r, second)
		shows(t, "another", r, map[string]string{countedBMC + "#/SerialNumber": second, countedBMC + "#/Model": second})
	})
	t.Run("a number given after the first boot is none of the baseline", func(t *testing.T) {
		r := served(t)
		adminWant(t, r.n, 204, "POST", baselineAt, `{}`)
		patched(t, r, ofResource(nic, "mac", later))
		replace(t, r, second)
		replace(t, r, "SYN-BMC-0001")
		is(t, "the first one", r, "SYN-BMC-0001", "02:00:5E:00:00:08")
	})
}

// The numbers of a BMC are its own at another bundle too, where other places show them, and so is what it started with.
func TestBMCNumbersAcrossLevels(t *testing.T) {
	t.Parallel()
	const file, root, managers = "machines/levels.yaml", "/redfish/v1", "/redfish/v1/Managers"
	const setUp, other = "5e0c7a51-6d3e-4f82-9a17-c45e08d1f36b", "4d1c7a51-6d3e-4f82-9a17-c45e08d1f36b"
	const at, nics = managers + "/Self", managers + "/Self/EthernetInterfaces"
	const nic = "    style: bmc\n    allow: GET\n    build: EthernetInterface\n    version: v1_12_4\n" +
		"    body: {Name: Interface, UUID: " + unitUUID + "}\n"
	for _, alone := range []string{"b1", "b2"} {
		t.Run("a place that is at "+alone+" alone", func(t *testing.T) {
			tag := map[string]string{"b1": "!l2", "b2": "l2"}[alone]
			r := modelServed(t, levelRig(t, "levels",
				machines.Replace(file, "      Chassis: {\"@odata.id\": /redfish/v1/Chassis}\n",
					"      Chassis: {\"@odata.id\": /redfish/v1/Chassis}\n      Managers: {\"@odata.id\": "+managers+"}\n"),
				machines.Replace(file, "  - path: "+root+"\n", "  - path: "+managers+"\n    style: bmc\n    allow: GET\n"+
					"    collection: {type: ManagerCollection, name: Managers, members: ["+at+"]}\n"+
					"  - path: "+at+"\n    style: bmc\n    allow: GET\n    build: Manager\n    version: v1_19_0\n"+
					"    body: {Name: Manager, ManagerType: BMC, SerialNumber: SYN-BMC-0001,\n"+
					"      EthernetInterfaces: {\"@odata.id\": "+nics+"}}\n"+
					"  - path: "+nics+"\n    style: bmc\n    allow: GET\n    collection: {type: "+
					"EthernetInterfaceCollection, name: Interfaces, members: ["+nics+"/1, "+nics+"/2]}\n"+
					"  - path: "+nics+"/1\n    when: [\""+tag+"\"]\n"+nic+"  - path: "+nics+"/2\n"+nic+"  - path: "+root+"\n")))
			bundle := "b1"
			to := func(b string) {
				t.Helper()
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+b+`"}`)
				boots(t, r.n)
				bundle = b
			}
			is := func(what, serial, uuid string) {
				t.Helper()
				want := map[string]string{at + "#/SerialNumber": serial, nics + "/2#/UUID": uuid}
				if bundle == alone {
					want[nics+"/1#/UUID"] = uuid
				}
				shows(t, what+" at "+bundle, r, want)
				asIdentity(t, what+" at "+bundle, r.n)
				for _, x := range machineShown(t, r.n).Numbers {
					if first := map[string]string{"serial": "SYN-BMC-0001", "uuid": setUp}[x.Name]; *x.Baseline != first ||
						x.Changed() != (x.Value != first) || x.Replaced != (serial != "SYN-BMC-0001") {
						t.Errorf("%s at %s: the %s is told as %s, baseline %s, replaced %t", what, bundle, x.Name, x.Value,
							*x.Baseline, x.Replaced)
					}
				}
			}
			replace := func(serial string) {
				t.Helper()
				adminWant(t, r.n, 204, "POST", replaceAt, `{"component":"bmc","serial":"`+serial+`"}`)
				boots(t, r.n)
			}
			patched(t, r, ofResource(nics+"/2", "uuid", setUp))
			is("set up", "SYN-BMC-0001", setUp)
			replace("SYN-BMC-0002")
			patched(t, r, ofResource(nics+"/2", "uuid", other))
			to("b2")
			is("another", "SYN-BMC-0002", other)
			replace("SYN-BMC-0001")
			is("the first", "SYN-BMC-0001", setUp)
			to("b1")
			is("the first", "SYN-BMC-0001", setUp)
			to("b2")
			replace("SYN-BMC-0002")
			drawn := nodetest.ShownText(t, r, nics+"/2", "/UUID")
			to("b1")
			is("another, put in at b2,", "SYN-BMC-0002", drawn)
		})
	}
}

// An act that the machine refuses takes nothing from a BMC: the flags that IPMI set, which a loss of power ends, stand.
func TestRefusedActKeepsBootFlags(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "host", machines.Replace("platforms/host/hardware.yaml", "power:\n",
		"components:\n  bmc: {kind: bmc}\npower:\n")))
	l := lanOf(t, r)
	valid := func(what string) bool {
		t.Helper()
		got := l.Answers(what, l.Operates(), 0, 0, 0x09, 5, 0, 0) // Get System Boot Options, the flags
		return len(got) > 2 && got[2]&0x80 != 0
	}
	l.Answers("flags", l.Operates(), 0, 0, 0x08, 5, 0xa0, 0x04, 0, 0, 0)
	if !valid("as set") {
		t.Fatal("the flags are not valid as they are set")
	}
	for what, act := range map[string]machine.Act{
		"no removal": machine.Fault{Target: "bmc", Name: statekey.FaultAbsent, Arg: "of no such form"},
		"no cycle":   machine.Reset{Target: "host", Class: machine.ACCycle, Forced: true},
	} {
		if got := r.n.act(act); got.Outcome != machine.Invalid {
			t.Fatalf("%s: %+v", what, got)
		}
		if !valid(what) {
			t.Errorf("%s ends the flags", what)
		}
	}
	adminWant(t, r.n, 204, "POST", reseatAt, theBMC)
	boots(t, r.n)
	if valid("reseated") {
		t.Error("the flags outlast the power of the BMC")
	}
}
