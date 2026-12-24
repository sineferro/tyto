// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

const (
	storedMachine   = "machines/stored.yaml"
	storedProtocols = theManager + "/NetworkProtocol"
)

// capturedNTP has the stored machine's NTP be on or off as captured.
func capturedNTP(on string) machines.Change {
	return machines.Replace(storedMachine, "ProtocolEnabled: false", "ProtocolEnabled: "+on)
}

// The stored machine states nothing of how its event log, its clock and its serial over LAN act, so what it does is what every
// machine does that states nothing. To change an answer here changes theirs.
func TestIPMIDefaults(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "stored"))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	wants := func(what string, netFn, command uint8, data []byte, code uint8, want ...byte) {
		t.Helper()
		if got := l.answers(what, s, code, netFn, command, data...); !bytes.Equal(got, want) {
			t.Errorf("%s: % x, want % x", what, got, want)
		}
	}
	now := []byte{0xbf, 0xbd, 0xa7, 0x69}
	if at := l.time(s); at.Unix() != 0x69a7bdbf {
		t.Fatalf("the time is %v, of %x", at, at.Unix())
	}
	tail := []byte{0x20, 0, 4, 4, 1, 0x6f, 1, 0xff, 0xff}
	event := append(append([]byte{1, 0, 2}, now...), tail...)
	wants("an event", storageFn, addLogEntry, append([]byte{0xee, 0xab, 2, 1, 1, 1, 1}, tail...), 0, 1, 0)
	wants("another record", storageFn, addLogEntry, append([]byte{0xee, 0xab, 0xc0, 1, 1, 1, 1}, tail...), 0, 0xee, 0xab)
	wants("the log", storageFn, getLogInfo, nil, 0,
		append(append([]byte{0x51, 1, 0, 0xff, 0xff}, now...), 0xff, 0xff, 0xff, 0xff, 2)...)
	last := []byte{0xff, 0xff}
	wants("a record", storageFn, getLogEntry, []byte{0, 0, 1, 0, 16, 0xff}, 0, append(last, event...)...)
	wants("a part", storageFn, getLogEntry, []byte{0, 0, 1, 0, 2, 5}, 0, append(last, event[2:7]...)...)
	wants("more than a record", storageFn, getLogEntry, []byte{0, 0, 1, 0, 0, 17}, 0xcc)
	wants("from past its end", storageFn, getLogEntry, []byte{0, 0, 1, 0, 16, 1}, 0xcc)
	wants("a record that is not there", storageFn, getLogEntry, []byte{0, 0, 2, 0, 0, 0xff}, 0xcb)
	wants("under another reservation", storageFn, getLogEntry, []byte{9, 0, 1, 0, 0, 0xff}, 0xc5)

	wants("the level of serial over LAN", ipmitable.NetFnTransport, getSerial, []byte{1, 2, 0, 0}, 0, 0x11, 0xc2)
	wants("100 ms to accumulate, and a threshold of 1", ipmitable.NetFnTransport, getSerial, []byte{1, 3, 0, 0}, 0, 0x11, 20, 1)
	wants("7 retries, each 100 ms", ipmitable.NetFnTransport, getSerial, []byte{1, 4, 0, 0}, 0, 0x11, 7, 10)
	wants("the end of none", proto.NetFnApp, deactivatePayload, []byte{1, 1, 0, 0, 0, 0}, 0x80)
	p := l.activates("serial over LAN", s)
	silent := func(what string) {
		t.Helper()
		l.pings(what)
		if m, err := p.Next(l.ctx); err != ipmiclient.ErrSilent {
			t.Errorf("%s: the console is told %+v, %v", what, m, err)
		}
	}
	l.chassis("down", s, 0, chassisControl, chassisDown)
	clockAdvanced(t, r.n, "10s")
	silent("the host gone off")
	if m, err := p.Type(l.ctx, "lost"); err != nil || m.Accepted != 4 || m.Status != 0 {
		t.Errorf("typed to a host that is off: %+v, %v, want it acknowledged whole", m, err)
	}
	other := lanOf(t, r)
	other.runs("its end by another", other.as(replayAccount, proto.PrivilegeAdministrator), 0, deactivatePayload,
		1, 1, 0, 0, 0, 0)
	silent("ended by another")
}

// Each of a family's two ways with the event log changes its own command alone.
func TestIPMIEventLogWays(t *testing.T) {
	t.Parallel()
	const event = "eeee02aaaaaaaa20000412406f01ffff"
	for key, c := range map[string]struct {
		id      uint16
		entries int
		part    uint8
	}{"selAddsDropped": {0xffff, 1, 0}, "selReadsWhole": {5, 2, 0xca}} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			l := lanOf(t, modelServed(t, levelRig(t, "counted", machines.Replace(countedFamily, "    solNotices:",
				"    "+key+": {value: true, from: manual}\n    solNotices:"))))
			s := l.operates()
			if got := l.adds("a record", s, 0, event); got != c.id {
				t.Errorf("an add has the id %#x, want %#x", got, c.id)
			}
			if got := l.logInfo(s).entries; got != c.entries {
				t.Errorf("the log has %d records after the add, want %d", got, c.entries)
			}
			l.answers("a part", s, c.part, storageFn, getLogEntry, 0, 0, 0, 0, 1, 2)
		})
	}
}

// A place that the capture has no boolean at says nothing of NTP.
func TestIPMINTPPlace(t *testing.T) {
	t.Parallel()
	const set, at = "platforms/stored/controllers/bmc/L1.yaml", "NetworkProtocol#/NTP/ProtocolEnabled"
	for name, other := range map[string]string{"no such resource": "Protocols#/NTP/ProtocolEnabled",
		"no such member": "NetworkProtocol#/NTP/Enabled", "a text": "NetworkProtocol#/Name",
		"a null": "NetworkProtocol#/HostName"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := levelRig(t, "stored", machines.Replace(set, at, other),
				machines.Replace(storedMachine, "{Name: Protocols, ", "{Name: Protocols, HostName: null, "))
			_, started := cfg.New(t, clock.NewDriven(epoch))
			for what, err := range map[string]error{"a check": cfg.Check(t), "a start": started} {
				var u *blueprint.ModelError
				if !errors.Is(err, controller.ErrNTPPlace) || !errors.As(err, &u) {
					t.Errorf("%s: %v, want %v", what, err, controller.ErrNTPPlace)
				}
			}
		})
	}
}

// Once a PATCH has left NTP's member out of the array that had it, whether it is on is as captured, whatever a client had set.
func TestIPMINTPGone(t *testing.T) {
	t.Parallel()
	for captured, codes := range map[string][2]uint8{"true": {0xd5, 0}, "false": {0, 0xd5}} {
		t.Run(captured, func(t *testing.T) {
			t.Parallel()
			const set = "platforms/stored/controllers/bmc/L1.yaml"
			r := modelServed(t, levelRig(t, "stored", capturedNTP(captured),
				machines.Replace(storedMachine, "NTP: {ProtocolEnabled: "+captured+", NTPServers: []}",
					"NTP: [{ProtocolEnabled: "+captured+"}]"),
				machines.Replace(set, "NetworkProtocol#/NTP/", "NetworkProtocol#/NTP/0/"),
				machines.Replace(set, ",\n      {pointer: /NTP/ProtocolEnabled, kind: boolean}", "")))
			l := lanOf(t, r)
			s := l.operates()
			hourAgo := func() time.Time { return r.n.clk.Now().Add(-time.Hour) }
			l.setsTime("as captured", s, codes[0], hourAgo())
			other := map[string]string{"true": "false", "false": "true"}[captured]
			wantPatched(t, r, storedProtocols, `{"NTP":[{"ProtocolEnabled":`+other+`}]}`)
			l.setsTime("NTP set to "+other, s, codes[1], hourAgo())
			wantPatched(t, r, storedProtocols, `{"NTP":[]}`)
			l.showsTime("with the member gone", r, 0) // NTP has been on, before or since
			l.setsTime("with the member gone", s, codes[0], hourAgo())
		})
	}
}

// A PATCH of NTP without a member asks for nothing, and the setting is the client's still. A snapshot that an earlier version
// took after such a PATCH, and after one of the member that then never showed, has that one show.
func TestIPMINTPMerged(t *testing.T) {
	t.Parallel()
	const enabled = "/NTP/ProtocolEnabled"
	r := modelServed(t, levelRig(t, "stored", capturedNTP("true")))
	l := lanOf(t, r)
	was := r.Fetch(t, "GET", storedProtocols)
	wantPatched(t, r, storedProtocols, `{"NTP":{}}`)
	now := r.Fetch(t, "GET", storedProtocols)
	old, _ := wire.Get(was.Headers, "ETag")
	if tag, ok := wire.Get(now.Headers, "ETag"); string(now.Body) != string(was.Body) || !ok || tag != old {
		t.Errorf("after it the resource is %s under %s, want it as captured", now.Body, tag)
	}
	l.setsTime("NTP as captured", l.operates(), 0xd5, epoch)
	setsNTP(t, r, "false")
	if got := servedLiteral(t, r, storedProtocols, enabled); got != "false" {
		t.Errorf("NTP turned off then shows %s", got)
	}

	const first = `"store":[`
	snapshot := snapshotOf(t, r.n)
	if strings.Count(snapshot, first) != 1 {
		t.Fatalf("the snapshot has not one store: %s", snapshot)
	}
	setsNTP(t, r, "true")
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore",
		strings.Replace(snapshot, first, first+`{"path":"`+storedProtocols+`","pointer":"/NTP","value":{}},`, 1))
	if got := servedLiteral(t, r, storedProtocols, enabled); got != "false" {
		t.Errorf("restored with the object whole, NTP shows %s, want the member kept beside it", got)
	}
	l.setsTime("restored with NTP off", l.operates(), 0, epoch)
}

// The refusal names the clock, whatever else the PATCH sets, where the family has it stand under the property; and what a row
// of the family writes to the clock is refused as a time set is.
func TestIPMIClockRefusalNamed(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "stored", capturedNTP("true"), machines.Replace("families/plain.yaml", "  writes:\n",
		"  ipmi: {oem: {from: manual, value: [{netFn: 0x32, command: 1, level: operator, "+
			"write: {at: \"/redfish/v1/Managers/1#/DateTime\", text: 20}}]}}\n"+
			"  writes:\n    annotated: {value: true, from: manual}\n")))
	got := r.Fetch(t, "PATCH", theManager, `{"DateTimeLocalOffset":"+01:00","DateTime":"2031-01-01T00:00:00Z"}`)
	var body map[string]json.RawMessage
	testkit.Must(t, json.Unmarshal(got.Body, &body))
	if len(body) != 1 || body["DateTime@Message.ExtendedInfo"] == nil {
		t.Errorf("the refusal is %s, want one that stands under DateTime", got.Body)
	}
	l := lanOf(t, r)
	l.answers("a row that writes the clock", l.operates(), 0xd5, 0x32, 1, []byte("2031-01-01T00:00:00Z")...)
}

// While NTP is on, whoever turned it on and whatever Redfish's view of it is pinned to, neither surface sets the controller's
// clock, which is the node's.
func TestIPMIClockUnderNTP(t *testing.T) {
	t.Parallel()
	const pin = `{"controller":"bmc","path":"` + storedProtocols + `","pointer":"/NTP/ProtocolEnabled"`
	r := modelServed(t, levelRig(t, "stored"))
	l := lanOf(t, r)
	s := l.operates()
	patch := func(what, body string, want int) string {
		t.Helper()
		got := r.Fetch(t, "PATCH", theManager, body)
		if got.Status != want {
			t.Errorf("%s, a PATCH of the clock = %d %s, want %d", what, got.Status, got.Body, want)
		}
		return string(got.Body)
	}
	const body = `{"DateTimeLocalOffset":"+01:00","DateTime":"2031-01-01T00:00:00Z"}`
	sets := func(what string) {
		t.Helper()
		l.setsTime(what, s, 0, epoch)
		patch(what, body, 204)
		if got := l.time(s); got.Year() != 2031 {
			t.Errorf("%s, a PATCH leaves the clock at %v", what, got)
		}
	}
	sets("at first")
	setsNTP(t, r, "true")
	clockAdvanced(t, r.n, "10s")
	for _, pinned := range []bool{false, true} {
		if pinned {
			adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set", pin+`,"value":false}`)
		}
		l.setsTime("with NTP on", s, 0xd5, epoch)
		l.setsTime("no time with NTP on", s, 0xd5, time.Unix(0xffffffff, 0))
		got := patch("with NTP on", strings.Replace(body, "+01:00", "+02:00", 1), 400)
		if !strings.Contains(got, `PropertyValueConflict"`) || !strings.Contains(got, `"DateTime","NTP/ProtocolEnabled"`) {
			t.Errorf("a PATCH of the clock with NTP on is refused with %s", got)
		}
	}
	if got := servedLiteral(t, r, theManager, "/DateTimeLocalOffset"); got != `"+01:00"` {
		t.Errorf("the PATCH that is refused sets the offset to %s", got)
	}
	patch("of what is not the clock", `{"DateTimeLocalOffset":"+03:00"}`, 204)
	if got, want := l.time(s), epoch.Add(10*time.Second); !got.Equal(want) {
		t.Errorf("with NTP on the clock is at %v, want %v", got, want)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/pins/clear", pin+"}")
	setsNTP(t, r, "false")
	sets("with NTP off")
}

func setsNTP(t *testing.T, r *replay, on string) {
	t.Helper()
	if got := r.Fetch(t, "PATCH", storedProtocols, `{"NTP":{"ProtocolEnabled":`+on+`}}`); got.Status/100 != 2 {
		t.Fatalf("NTP set to %s = %d %s", on, got.Status, got.Body)
	}
}

// showsTime checks that both surfaces show the stored machine's clock so far ahead of the node's.
func (l *lan) showsTime(what string, r *replay, ahead time.Duration) {
	l.t.Helper()
	want := r.n.clk.Now().Add(ahead).UTC()
	if got := l.time(l.operates()); !got.Equal(want) {
		l.t.Errorf("%s: IPMI shows %v, want %v", what, got, want)
	}
	if got, want := managerTime(l.t, r), want.Format("2006-01-02T15:04:05-07:00"); got != want {
		l.t.Errorf("%s: Redfish shows %s, want %s", what, got, want)
	}
}

// NTP turned on has the controller's clock be the node's from then on. What the log has dated stays so, and turned off again
// the clock goes on from there.
func TestIPMINTPSynchronises(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "stored"))
	l := lanOf(t, r)
	s := l.operates()
	const event = "20000412406f01ffff"
	l.setsTime("an hour behind", s, 0, epoch.Add(-time.Hour))
	l.adds("a record", s, 0, "eeee02aaaaaaaa"+event)
	clockAdvanced(t, r.n, "10s")
	l.showsTime("set", r, -time.Hour)
	records := []string{datedRecord(1, epoch.Add(-time.Hour), event)}
	for n, on := range []string{"true", "true", "false"} { // the second changes nothing
		setsNTP(t, r, on)
		l.showsTime("NTP set to "+on, r, 0)
		l.adds("a record", s, 0, "eeee02aaaaaaaa"+event)
		records = append(records, datedRecord(uint16(n+2), epoch.Add(time.Duration(n+1)*10*time.Second), event))
		l.wantRecords("NTP set to "+on, s, records...)
		clockAdvanced(t, r.n, "10s")
		l.showsTime("10 s on", r, 0)
	}
}

// Wherever NTP comes to be on, the clock is the node's: as the node starts, over a restore, where a factory default has it as
// captured and where a PATCH takes the member away. Where it is off what a client set stays.
func TestIPMINTPComesOn(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "stored", capturedNTP("true")))
	l := lanOf(t, r)
	l.showsTime("at the start", r, 0)
	behind := func() {
		t.Helper()
		setsNTP(t, r, "false")
		l.setsTime("NTP off", l.operates(), 0, r.n.clk.Now().Add(-time.Hour))
	}
	behind()
	off := snapshotOf(t, r.n)
	reset := func(act string) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/"+act, `{"controller":"bmc"}`)
		bmcBooted(t, r.n)
	}
	reset("reset")
	l.showsTime("after a reset", r, -time.Hour)
	reset("factory-default")
	l.showsTime("after a factory default", r, 0)

	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", off)
	l.showsTime("restored with NTP off", r, -time.Hour)
	const was = `"value":false`
	if strings.Count(off, was) != 1 || !strings.Contains(off, `"clockAhead":-`) {
		t.Fatalf("the snapshot holds no setting of NTP or no clock: %s", off)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", strings.Replace(off, was, `"value":true`, 1))
	l.showsTime("restored with NTP on", r, 0)
	l.setsTime("restored with NTP on", l.operates(), 0xd5, epoch)
}
