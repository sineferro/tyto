// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

// The sensor and the storage functions, their commands, and what the counted machine serves by them.
const (
	sensorFn          = 0x04
	storageFn         = 0x0a
	getThresholds     = 0x27
	getReading        = 0x2d
	getRepository     = 0x20
	reserveRepository = 0x22
	getRecord         = 0x23

	countedSet    = "platforms/counted/controllers/bmc/L1.yaml"
	countedFamily = "families/counted.yaml"
	countedForm   = "    invalidSensor: {value: {raw: 0x7f, unavailable: true}, from: manual}\n"

	cardTemp  = 0x30
	inletTemp = 0x31
	cardHere  = 0x40
	hostPower = 0x41

	told = 0xc0 // of a reading: events are sent and the sensor is scanned

	upperNonCritical, upperCritical = 0xc0 | 1<<3, 0xc0 | 1<<3 | 1<<4
	within, lowerNonCritical        = 0xc0, 0xc0 | 1
)

// reading is Get Sensor Reading of one of the controller's sensors.
func (l *lan) reading(s *ipmiclient.Session, number uint8) []byte {
	l.t.Helper()
	return l.answers("a reading", s, 0, sensorFn, getReading, number)
}

// wantStatus checks the comparison status of a sensor whose reading is valid.
func (l *lan) wantStatus(what string, s *ipmiclient.Session, number, want uint8) {
	l.t.Helper()
	if got := l.reading(s, number); len(got) != 3 || got[1] != told || got[2] != want {
		l.t.Errorf("%s: sensor %#x answers % x, want it valid with the status %02x", what, number, got, want)
	}
}

const countedSensors = "/redfish/v1/Chassis/1/Sensors/"

// temperature is what Redfish shows of a sensor of the counted machine.
func temperature(t *testing.T, r *replay, name string) float64 {
	t.Helper()
	literal := servedLiteral(t, r, countedSensors+name, "/Reading")
	v, err := strconv.ParseFloat(literal, 64)
	if err != nil {
		t.Fatalf("%s reads %s", name, literal)
	}
	return v
}

func holds(t *testing.T, r *replay, signal, value string) {
	t.Helper()
	operated(t, r.n, "hold", `{"signal":"`+signal+`","value":"`+value+`"}`)
}

// alike holds both temperatures over IPMI to those over Redfish, and gives the raw values.
func alike(t *testing.T, r *replay, l *lan, s *ipmiclient.Session) (card, inlet uint8) {
	t.Helper()
	for _, c := range []struct {
		name   string
		number uint8
		raw    *uint8
		step   float64
		from   func(raw uint8) float64
	}{
		{"CardTemp", cardTemp, &card, 0.5, func(raw uint8) float64 { return float64(raw) / 2 }},
		{"Inlet", inletTemp, &inlet, 0.25, func(raw uint8) float64 { return float64(int8(raw))/4 + 0.1 }},
	} {
		got := l.reading(s, c.number)
		shown := temperature(t, r, c.name)
		if len(got) != 3 || got[1] != told {
			t.Fatalf("%s reads % x, and over Redfish %v", c.name, got, shown)
		}
		*c.raw = got[0]
		if over := c.from(got[0]); math.Abs(over-shown) > c.step {
			t.Errorf("%s is %v over IPMI and %v over Redfish, want them within %v", c.name, over, shown, c.step)
		}
	}
	return card, inlet
}

func TestIPMISensors(t *testing.T) {
	t.Parallel()
	t.Run("T-IPMI-030", func(t *testing.T) {
		t.Parallel()
		t.Run("every record", everyRecord)
		t.Run("a repository of none", noRecords)
	})
	t.Run("T-IPMI-031", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "counted"))
		l := lanOf(t, r)
		s := l.in(replayAccount)
		var cards, inlets []uint8
		for _, at := range [][2]string{{"0", "-31.9"}, {"12.3", "-0.2"}, {"37.75", "0.1"}, {"61.5", "12.47"},
			{"127.5", "31.85"}} {
			holds(t, r, "card1.temp0", at[0])
			holds(t, r, "chassis.inlet0", at[1])
			card, inlet := alike(t, r, l, s)
			cards, inlets = append(cards, card), append(inlets, inlet)
		}
		if want := []uint8{0, 25, 76, 123, 255}; !slices.Equal(cards, want) {
			t.Errorf("the card's raw values are %d, want %d", cards, want)
		}
		if want := []uint8{0x80, 0xff, 0, 49, 127}; !slices.Equal(inlets, want) {
			t.Errorf("the inlet's raw values are %d, want %d", inlets, want)
		}
	})
	t.Run("T-IPMI-032", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "counted"))
		l := lanOf(t, r)
		s := l.in(replayAccount)
		cards, inlets := map[uint8]bool{}, map[uint8]bool{}
		for range 20 {
			card, inlet := alike(t, r, l, s)
			cards[card], inlets[inlet] = true, true
			advanced(t, r.n, "7s")
		}
		if len(cards) < 3 || len(inlets) < 3 {
			t.Errorf("over 20 readings the card has %d values and the inlet %d, want them to move", len(cards), len(inlets))
		}
	})
	t.Run("T-IPMI-033", sensorStatus)
	t.Run("T-IPMI-034", func(t *testing.T) {
		t.Parallel()
		for name, c := range map[string]struct {
			changes []machines.Change
			raw     uint8
			says    uint8
		}{
			"a family that states its form": {nil, 0x7f, 0xa0},
			"one that states none":          {[]machines.Change{machines.Replace(countedFamily, countedForm, "")}, 0, 0xe0},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := modelServed(t, levelRig(t, "counted", c.changes...))
				l := lanOf(t, r)
				s := l.in(replayAccount)
				alike(t, r, l, s)
				powered(t, r, "ForceOff")
				advanced(t, r.n, "2s")
				if got := r.fetch(t, "GET", countedSensors+"CardTemp").Status; got != 404 {
					t.Fatalf("off, Redfish answers the card's sensor with %d, want 404", got)
				}
				if got, want := l.reading(s, cardTemp), []byte{c.raw, c.says, 0xc0}; !bytes.Equal(got, want) {
					t.Errorf("off, the card's sensor answers % x, want % x", got, want)
				}
				if got := l.reading(s, inletTemp); got[1] != told {
					t.Errorf("off, the sensor of the inlet, which has power, answers % x", got)
				}
				powered(t, r, "On")
				advanced(t, r.n, "2s")
				alike(t, r, l, s)
			})
		}
	})
}

// countedRecords are the records of the counted machine, worked out by hand from the tables of the IPMI specification.
var countedRecords = []string{
	"1000510134" + "200030" + "0701" + "00" + "14" + "01" + "01" + "0000" + "0030" + "1800" + "00" + "01" + "00" + "00" +
		"05" + "00" + "00" + "00" + "00" + "f0" + "00" + "000000" + "ff00" + "00645a" + "000000" + "0404" + "0000" + "00" +
		"c9" + "436172642054656d70",
	"2000510135" + "200031" + "0701" + "00" + "04" + "01" + "01" + "0010" + "0000" + "0100" + "80" + "01" + "00" + "00" +
		"19" + "00" + "0a" + "00" + "00" + "e0" + "00" + "000000" + "0000" + "000000" + "0000e0" + "0000" + "0000" + "00" +
		"ca" + "496e6c65742054656d70",
	"210051021f" + "200040" + "0b01" + "00" + "00" + "25" + "6f" + "0000" + "0000" + "0300" + "c00000" + "0000" + "0000" +
		"000000" + "00" + "c4" + "43617264",
	"2200510225" + "200041" + "0000" + "00" + "00" + "22" + "6f" + "0000" + "0000" + "4100" + "c00000" + "0000" + "0000" +
		"000000" + "00" + "ca" + "486f737420506f776572",
	"300051021f" + "200050" + "0000" + "00" + "00" + "21" + "6f" + "0000" + "0000" + "0400" + "c00000" + "0280" + "0000" +
		"000000" + "00" + "c4" + "536c6f74",
	"3100510220" + "200060" + "0000" + "00" + "00" + "07" + "6f" + "0000" + "0000" + "0100" + "c00000" + "0000" + "0000" +
		"000000" + "00" + "c5" + "5370617265",
	"4000510312" + "200070" + "0000" + "12" + "6f" + "0000" + "00" + "00" + "c6" + "4576656e7473",
	"0001511110" + "20" + "00" + "80" + "00" + "00" + "10" + "00" + "0701" + "00" + "c5" + "426f617264",
	"0002511215" + "20" + "00" + "00" + "83" + "000000" + "0601" + "00" + "ca" + "436f6e74726f6c6c6572",
	"000351c0040102a5a5",
}

func everyRecord(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	if got := l.answers("the repository", s, 0, storageFn, getRepository); len(got) != 14 || got[1] != 10 || got[2] != 0 {
		t.Errorf("the repository is % x, want one of 10 records", got)
	}
	reserve := func() []byte { return l.answers("a reservation", s, 0, storageFn, reserveRepository) }
	get := func(reservation, id []byte, offset, count int) []byte {
		t.Helper()
		got := l.answers("a record", s, 0, storageFn, getRecord,
			slices.Concat(reservation, id, []byte{byte(offset), byte(count)})...)
		if len(got) < 2 {
			t.Fatalf("a record is % x", got)
		}
		return got
	}
	id, none := []byte{0, 0}, []byte{0, 0}
	for n, stated := range countedRecords {
		want, err := hex.DecodeString(stated)
		if err != nil {
			t.Fatal(err)
		}
		whole := get(none, id, 0, 0xff)
		if !bytes.Equal(whole[2:], want) {
			t.Errorf("record %d is\n% x, want\n% x", n, whole[2:], want)
		}
		reservation := reserve()
		var joined []byte
		for len(joined) < len(want) {
			joined = append(joined, get(reservation, id, len(joined), 7)[2:]...)
		}
		if !bytes.Equal(joined, want) {
			t.Errorf("record %d in parts is\n% x, want\n% x", n, joined, want)
		}
		reserve()
		l.answers("a part under the old reservation", s, 0xc5, storageFn, getRecord,
			slices.Concat(reservation, id, []byte{5, 1})...)
		id = whole[:2]
	}
	if !bytes.Equal(id, []byte{0xff, 0xff}) {
		t.Errorf("after the last record comes % x, want ffff", id)
	}
}

func noRecords(t *testing.T) {
	t.Parallel()
	l := lanOf(t, modelServed(t, levelRig(t, "surface")))
	s := l.in(replayAccount)
	if got := l.answers("the repository", s, 0, storageFn, getRepository); len(got) != 14 || got[1] != 0 || got[2] != 0 {
		t.Errorf("the repository is % x, want an empty one", got)
	}
	l.answers("its first record", s, 0xcb, storageFn, getRecord, 0, 0, 0, 0, 0, 0xff)
	l.answers("a sensor", s, 0xcb, sensorFn, getReading, cardTemp)
}

func sensorStatus(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	for number, want := range map[uint8][]byte{cardTemp: {0x18, 0, 0, 0, 90, 100, 0}, inletTemp: {1, 0xe0, 0, 0, 0, 0, 0}} {
		if got := l.answers("thresholds", s, 0, sensorFn, getThresholds, number); !bytes.Equal(got, want) {
			t.Errorf("the thresholds of sensor %#x are % x, want % x", number, got, want)
		}
	}
	// The upper thresholds are at 45 and 50 degrees, and let go 2 degrees below.
	for _, at := range []struct {
		value  string
		status uint8
	}{{"44.5", within}, {"45", upperNonCritical}, {"49.5", upperNonCritical}, {"50", upperCritical}, {"48", upperCritical},
		{"47.5", upperNonCritical}, {"43", upperNonCritical}, {"42.5", within}, {"44.5", within}, {"90", upperCritical},
		{"20", within}} {
		holds(t, r, "card1.temp0", at.value)
		alike(t, r, l, s)
		l.wantStatus("held at "+at.value, s, cardTemp, at.status)
	}
	// The lower one is at -7.9 degrees, and has no hysteresis.
	for _, at := range []struct {
		value  string
		status uint8
	}{{"-7.65", within}, {"-7.9", lowerNonCritical}, {"-20", lowerNonCritical}, {"-7.65", within}} {
		holds(t, r, "chassis.inlet0", at.value)
		alike(t, r, l, s)
		l.wantStatus("held at "+at.value, s, inletTemp, at.status)
	}
}

// The status is of the values that the signal had, and not of those that someone read: of two nodes alike, one is read at
// each second and the other at the end of each span alone, and they answer the same.
func TestIPMIStatusUnwatched(t *testing.T) {
	t.Parallel()
	near := []machines.Change{machines.Replace(countedSet, "upperNonCritical: 90", "upperNonCritical: 81"),
		machines.Replace(countedSet, "positiveHysteresis: 4", "positiveHysteresis: 2")}
	var nodes [2]*replay
	var lans [2]*lan
	var in [2]*ipmiclient.Session
	for i := range nodes {
		nodes[i] = modelServed(t, levelRig(t, "counted", near...))
		lans[i] = lanOf(t, nodes[i])
		in[i] = lans[i].in(replayAccount)
	}
	remembered, let := 0, 0
	for range 25 {
		for range 20 {
			advanced(t, nodes[0].n, "1s")
			lans[0].reading(in[0], cardTemp)
		}
		advanced(t, nodes[1].n, "20s")
		watched, unwatched := lans[0].reading(in[0], cardTemp), lans[1].reading(in[1], cardTemp)
		if !bytes.Equal(watched, unwatched) {
			t.Fatalf("watched the sensor answers % x, and unwatched % x", watched, unwatched)
		}
		switch raised := unwatched[2]&(1<<3) != 0; {
		case raised && unwatched[0] < 81:
			remembered++
		case !raised && unwatched[0] >= 79:
			let++
		}
	}
	if remembered == 0 || let == 0 {
		t.Errorf("within the hysteresis the threshold was held %d times and let go %d, want both", remembered, let)
	}
}

// What the status remembers is gone with a reading that is not valid, and with a reset of the controller. It holds
// over a snapshot's restore and a move to another level, and a controller that boots remembers nothing.
func TestIPMIStatusForgets(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		act  func(t *testing.T, r *replay)
		want uint8
	}{
		"nothing": {func(*testing.T, *replay) {}, upperNonCritical},
		"a move to another level": {func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		}, upperNonCritical},
		"a reading that is not valid": {func(t *testing.T, r *replay) {
			powered(t, r, "ForceOff")
			advanced(t, r.n, "2s")
			powered(t, r, "On")
			advanced(t, r.n, "2s")
		}, within},
		"a reset": {func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			booted(t, r.n)
		}, within},
		"a boot past the threshold": {func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			advanced(t, r.n, "1s")
			holds(t, r, "card1.temp0", "46")
			advanced(t, r.n, "1s")
			holds(t, r, "card1.temp0", "44")
			booted(t, r.n)
		}, within},
		"a move to another level in a boot past the threshold": {func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			holds(t, r, "card1.temp0", "46")
			holds(t, r, "card1.temp0", "44")
			booted(t, r.n)
		}, within},
		"a restore": {func(t *testing.T, r *replay) {
			snap := snapshotOf(t, r.n)
			holds(t, r, "card1.temp0", "40")
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
			advanced(t, r.n, "1s")
		}, upperNonCritical},
		"a restore of none past a threshold": {func(t *testing.T, r *replay) {
			holds(t, r, "card1.temp0", "40")
			holds(t, r, "card1.temp0", "44")
			snap := snapshotOf(t, r.n)
			holds(t, r, "card1.temp0", "45")
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		}, within},
		"a restore in a boot": {func(t *testing.T, r *replay) {
			snap := snapshotOf(t, r.n)
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
			advanced(t, r.n, "90s")
		}, upperNonCritical},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "counted", countedApart()...))
			holds(t, r, "card1.temp0", "45")
			holds(t, r, "card1.temp0", "44")
			l := lanOf(t, r)
			l.wantStatus("before", l.in(replayAccount), cardTemp, upperNonCritical)
			c.act(t, r)
			l = lanOf(t, r)
			l.wantStatus("after it", l.in(replayAccount), cardTemp, c.want)
			holds(t, r, "card1.temp0", "45")
			holds(t, r, "card1.temp0", "44")
			l.wantStatus("past the threshold again", l.in(replayAccount), cardTemp, upperNonCritical)
		})
	}
}

// Sensors of states follow a part's presence and the power that Redfish shows, and one of a constant value follows nothing.
func TestIPMIStateSensors(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, "  sdr:\n", "  sdr:\n    - id: 1\n"+
		"      full: {owner: 0x20, number: 0x61, eventType: 1, m: 1, deassertionMask: 0x3000,\n"+
		"        thresholds: {upperNonCritical: 90, upperCritical: 100}}\n      reading: {value: 100}\n")))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	shows := func(what string, power uint8, card uint8) {
		t.Helper()
		for number, states := range map[uint8]uint8{hostPower: power, cardHere: card, 0x50: 4, 0x51: 4} {
			if got, want := l.reading(s, number), []byte{0, told, states, 0x80}; !bytes.Equal(got, want) {
				t.Errorf("%s: sensor %#x answers % x, want % x", what, number, got, want)
			}
		}
		if got := l.reading(s, 0x61); !bytes.Equal(got, []byte{100, told, upperCritical}) {
			t.Errorf("%s: a sensor of a raw value answers % x, want it past both thresholds", what, got)
		}
		if got := l.reading(s, 0x60); !bytes.Equal(got, []byte{0x7f, 0xa0, 0, 0x80}) {
			t.Errorf("%s: a sensor without a reading answers % x", what, got)
		}
	}
	shows("on", 1, 1)
	powered(t, r, "ForceOff")
	advanced(t, r.n, "2s")
	shows("off", 0x40, 1)
	powered(t, r, "On")
	advanced(t, r.n, "2s")
	operated(t, r.n, "remove", `{"component":"card1"}`)
	shows("without the card", 1, 2)
}

// fixedRate adds to the counted tree a signal fixed in exponent form.
var fixedRate = machines.Replace("platforms/counted/hardware.yaml", "signals:\n",
	"signals:\n  chassis.rate0: {from: \" 1.5e-254\"}\n")

// What a reading names must be of the machine, at the check of a roost and at a start alike.
func TestIPMIReadingsRefused(t *testing.T) {
	t.Parallel()
	const temp, card, power = `"q:card1.temp0"}`, `"c:card1", states: {present: 1, absent: 2}}`,
		`host.power, states: {"on": 1, "off": 0x40}}`
	for _, c := range []struct {
		was, stated string
		at          string
		want        error
	}{
		{temp, `"q:chassis.rate0"}`, "/ipmi/sdr/0/reading/source", errFixed},
		{temp, `"q:card1.temp9"}`, "/ipmi/sdr/0/reading/source", errNoSource},
		{card, `"c:card9", states: {present: 1}}`, "/ipmi/sdr/2/reading/source", errNoPart},
		{card, `"c:card1", states: {gone: 1}}`, "/ipmi/sdr/2/reading/states", errNoWord},
		{power, `card9.power, states: {"on": 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `host.link-set, states: {"4": 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `host.bios.active, states: {"1.0": 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `card9.boot-enabled, states: {once: 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `nothing, states: {"on": 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `host.power, states: {"On": 1}}`, "/ipmi/sdr/3/reading/states", errNoWord},
	} {
		at := "controllers/bmc/L1.yaml: " + c.at
		cfg := levelRig(t, "counted", machines.Replace(countedSet, "reading: {source: "+c.was, "reading: {source: "+c.stated),
			fixedRate)
		_, started := cfg.New(t, clock.NewDriven(epoch))
		for what, err := range map[string]error{"a check": cfg.Check(t), "a start": started} {
			var r *ReadingError
			if !errors.As(err, &r) || r.Error() != at+": "+c.want.Error() {
				t.Errorf("%s of %s: %v, want %v at %s", what, c.stated, err, c.want, at)
			}
		}
	}
}

// The first second that the controller has booted by is judged with nothing of the boot: the signal was past the threshold up to
// then, and is now within a hysteresis wide enough to hold it there.
func TestIPMIStatusBooted(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, "positiveHysteresis: 4", "positiveHysteresis: 20")))
	boot := r.n.model.bootTime("bmc")
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	holds(t, r, "card1.temp0", "46")
	testkit.Must(t, r.n.clk.Advance(boot-time.Second))
	operated(t, r.n, "release", `{"signal":"card1.temp0"}`)
	advanced(t, r.n, "1s")
	l := lanOf(t, r)
	s := l.in(replayAccount)
	if raw := l.reading(s, cardTemp)[0]; raw < 70 || raw >= 90 {
		t.Fatalf("released, the sensor reads %d, want it below the threshold within the hysteresis", raw)
	}
	l.wantStatus("booted", s, cardTemp, within)
	holds(t, r, "card1.temp0", "45")
	holds(t, r, "card1.temp0", "36")
	l.wantStatus("past the threshold since", s, cardTemp, upperNonCritical)
}

// A move to another level carries the status to the same sensor alone: one that reads another thing, by other factors or
// against other thresholds, is judged afresh.
func TestIPMIStatusOfAnother(t *testing.T) {
	t.Parallel()
	const l2 = "platforms/counted/controllers/bmc/L2.yaml"
	for name, c := range map[string]struct {
		was, now string
		want     uint8
		both     string // what both levels read in place of the card
	}{
		"the same sensor, of another name": {"idString: Card Temp", "idString: Card", upperNonCritical, ""},
		"a sensor of another source": {`reading: {source: "q:card1.temp0"}`, `reading: {source: "q:chassis.inlet0"}`,
			within, ""},
		"one of other factors":     {"m: 5, resultExponent: -1", "m: 50, resultExponent: -2", within, ""},
		"one of other thresholds":  {"upperCritical: 100", "upperCritical: 101", within, ""},
		"one of another raw value": {"value: 90", "value: 88", within, `reading: {value: 90}`},
		"one of another number":    {"number: 0x30", "number: 0x2f", 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const source = `reading: {source: "q:card1.temp0"}`
			changes := append(countedApart(), machines.Replace(l2, c.was, c.now))
			if c.both != "" {
				changes = append([]machines.Change{machines.Replace(countedSet, source, c.both)}, changes...)
			}
			r := modelServed(t, levelRig(t, "counted", changes...))
			holds(t, r, "card1.temp0", "45")
			holds(t, r, "card1.temp0", "44")
			holds(t, r, "chassis.inlet0", "44")
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			l := lanOf(t, r)
			s := l.in(replayAccount)
			if c.want == 0 {
				l.answers("the sensor of the level before", s, 0xcb, sensorFn, getReading, cardTemp)
				l.wantStatus(name, s, 0x2f, within)
				return
			}
			l.wantStatus(name, s, cardTemp, c.want)
		})
	}
}

// A machine without sensors has nothing follow it.
func TestIPMISensorHook(t *testing.T) {
	t.Parallel()
	if h := modelServed(t, levelRig(t, "surface")).n.current().IPMI().SensorHook(); h != nil {
		t.Errorf("a machine without sensors is followed by %T", h)
	}
}

// A stale surface answers with the readings it went stale with, while the controller's status goes on.
func TestIPMIReadingsStale(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, "\nipmi:\n",
		"\n  surface-life: {ipmi: {restart: 30s}}\nipmi:\n")))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	holds(t, r, "card1.temp0", "44")
	ipmiSet(t, r.n, "stale", 204)
	holds(t, r, "card1.temp0", "45")
	l.wantStatus("stale", s, cardTemp, within)
	if got := l.reading(s, cardTemp); got[0] != 88 {
		t.Errorf("stale, the sensor reads %d, want the 88 that it read before", got[0])
	}
	holds(t, r, "card1.temp0", "44.5")
	ipmiSet(t, r.n, "up", 204)
	l.wantStatus("up again", s, cardTemp, upperNonCritical)
}

// The sensors read what the controller believes, as Redfish does, also in the step that has it believe something else.
func TestIPMISensorsBelieve(t *testing.T) {
	t.Parallel()
	const set = "platforms/desync/controllers/bmc/L1.yaml"
	r := modelServed(t, levelRig(t, "desync", machines.Replace(set, "ipmi: {}\n", "ipmi:\n  sdr:\n    - id: 1\n"+
		"      compact: {owner: 0x20, number: 0x41, type: 0x22, eventType: 0x6f}\n"+
		"      reading: {source: host.power, states: {\"on\": 1, \"off\": 2}}\n    - id: 2\n"+
		"      compact: {owner: 0x20, number: 0x42, type: 0x1e, eventType: 0x6f}\n"+
		"      reading: {source: host.boot-enabled, states: {disabled: 1, once: 2}}\n"),
		machines.Replace(set, "{effect: power-on, outcome: dropped}\n", "{effect: power-on, outcome: dropped}\n"+
			"      - {effect: boot-override, outcome: dropped, reports: asked}\n")))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	both := func(what, state string, bit uint8) {
		t.Helper()
		if got, reads := powerState(t, r), l.reading(s, hostPower); got != state || len(reads) != 4 || reads[2] != bit {
			t.Errorf("%s: Redfish shows %s and the sensor % x, want %s and the states %02x", what, got, reads, state, bit)
		}
	}
	powered(t, r, "ForceOff")
	advanced(t, r.n, "2s")
	both("off", "Off", 2)
	adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"power-on"}`)
	powered(t, r, "On")
	both("a power-on lost", "Off", 2)
	advanced(t, r.n, "2s")
	both("a power-on lost a while ago", "Off", 2)
	powered(t, r, "On")
	advanced(t, r.n, "2s")
	both("on", "On", 1)

	if got := l.reading(s, 0x42); got[1] != 0xe0 {
		t.Errorf("a sensor of an override that nothing set answers % x, want no valid reading", got)
	}
	adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"boot-override"}`)
	got := r.fetch(t, "PATCH", theSystem, `{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"}}`)
	if got.Status/100 != 2 {
		t.Fatalf("the override = %d %s", got.Status, got.Body)
	}
	shown, reads := servedLiteral(t, r, theSystem, "/Boot/BootSourceOverrideEnabled"), l.reading(s, 0x42)
	if shown != `"Once"` || len(reads) != 4 || reads[2] != 2 {
		t.Errorf("an override lost and believed: Redfish shows %s and the sensor % x, want it once on both", shown, reads)
	}
}
