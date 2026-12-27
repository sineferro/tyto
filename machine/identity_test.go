// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// numbered is the powered rig whose parts have these numbers beside the GPU's serial number, by their names after "q:".
func numbered(numbers map[string]string) rigOpts {
	s := powered()
	s[gpuSerial] = valid("SN-0000")
	for id, text := range numbers {
		s[statekey.Quantity(id)] = valid(text)
	}
	return rigOpts{state: s, seed: 7}
}

func numberOf(m *machine.Core, id string) string {
	v, _ := m.View().Value(statekey.Quantity(id))
	return v.Text
}

// A place that pads a number goes on padding it, to its width, and cuts none that is longer.
func TestWrittenAsPadded(t *testing.T) {
	for _, c := range []struct{ like, text, want string }{
		{"SN-1    ", "SN-2", "SN-2    "}, {"SN-1    ", "SN-20", "SN-20   "}, {"SN-1    ", "S", "S       "},
		{"SN-1    ", "SN-20000000", "SN-20000000"}, {"    SN-1", "SN-20", "   SN-20"}, {" SN-1  ", "SN-20", " SN-20 "},
		{"SN-1", "S2", "S2"}, {"SN-1", "SN-2  ", "SN-2"}, {"SN-1  ", " SN-1", "SN-1  "}, {"", "SN-2", "SN-2"},
		{"    ", "SN", "SN  "},
	} {
		for _, k := range []statekey.Key{statekey.Serial("card1"), statekey.Quantity("/redfish/v1/Chassis/1#/SerialNumber")} {
			if got := machine.WrittenAs(k, c.like, c.text); got != c.want {
				t.Errorf("%q as %q is %q, want %q", c.text, c.like, got, c.want)
			}
		}
	}
}

func TestReplaceIdentity(t *testing.T) {
	swap := func(serial string, stated map[statekey.Key]string) machine.Command {
		return cmd(operator, machine.Replace{Component: "gpu1", Serial: serial, Identity: stated})
	}
	stating := func(id, text string) map[statekey.Key]string {
		return map[statekey.Key]string{statekey.Quantity(id): text}
	}
	const uuid, port = "2b0c7a51-6d3e-4f82-9a17-c45e08d1f36b", "02:00:5E:00:20:01"
	t.Run("T-MODEL-470", func(t *testing.T) {
		const other = "02005e0300002009"
		const local = `02:5A:5A(:[0-9A-F]{2}){3}`
		for name, c := range map[string]struct{ id, was, want string }{ // want "" for one that stays
			"a UUID":                     {"uuid", uuid, `[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`},
			"one in upper case":          {"uuid", strings.ToUpper(uuid), `[0-9A-F]{8}(-[0-9A-F]{4}){3}-[0-9A-F]{12}`},
			"one with a word before it":  {"uuid", "ACC-" + uuid, `ACC-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`},
			"one after other digits":     {"mac.1", "Port 10 " + port, `Port 10 ` + local},
			"an address":                 {"mac.1", port, local},
			"one with hyphens":           {"mac.1", "02-00-5e-00-20-01", `02-5a-5a(-[0-9a-f]{2}){3}`},
			"one in both cases":          {"mac.1", "02:00:5e:00:20:0A", `02:5a:5a(:[0-9a-f]{2}){3}`},
			"one of digits alone":        {"mac.1", "02005e002001", `025a5a[0-9a-f]{6}`},
			"a GUID":                     {"guid", "02005e0300002001", `[0-9a-f]{16}`},
			"one in upper case, by 0x":   {"guid", "0x02005E0300002001", `0x[0-9A-F]{16}`},
			"one in groups":              {"guid.1", "0200:5e03:0000:2001", `[0-9a-f]{4}(:[0-9a-f]{4}){3}`},
			"what the model has":         {"part-number", "02005e002001", ""},
			"one in braces":              {"uuid", "{" + uuid + "}", `\{[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\}`},
			"one by its URN":             {"uuid", "urn:uuid:" + uuid, `urn:uuid:[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`},
			"a word":                     {"uuid", "N/A", ""},
			"a UUID's place, a GUID":     {"uuid", "02005e0300002001", ""},
			"nothing":                    {"mac.1", "", ""},
			"an address run into a word": {"mac.1", port + "x", ""},
			"zeros":                      {"mac.1", "00:00:00:00:00:00", ""},
			"ones":                       {"guid", "FFFFFFFFFFFFFFFF", ""},
			"digits of no such number":   {"guid", "02005e002001", ""},
		} {
			m := build(t, numbered(map[string]string{"gpu1." + c.id: c.was, "nic1." + c.id: c.was, "gpu1.guid.9": other}))
			mustDo(t, m, swap("SN-1", nil), machine.Applied)
			got := numberOf(m, "gpu1."+c.id)
			ok := got == c.was
			if c.want != "" {
				ok = !ok && regexp.MustCompile("^"+c.want+"$").MatchString(got)
			}
			if !ok {
				t.Errorf("%s: %q is %q in the new part, want %q", name, c.was, got, c.want)
			}
			if near := numberOf(m, "nic1."+c.id); near != c.was {
				t.Errorf("%s: that of another part is %q now", name, near)
			}
			if numberOf(m, "gpu1.guid.9") == other {
				t.Errorf("%s: the part's other number is the old one's", name)
			}
		}
	})
	numbers := map[string]string{"gpu1.uuid": uuid, "gpu1.mac.1": port, "gpu1.mac.2": "02:00:5E:00:20:02",
		"gpu1.guid": "02005e0300002000", "gpu1.guid.2": "02005e0300002000", // the part's own is its second port's too
		"gpu1.guid.1": "02005e0300002001", // made from the first port's address
		"nic1.mac.1":  "02:00:5E:00:20:03", "gpu1.temp0": "40"}
	replaced := func(t *testing.T, o rigOpts, serials ...string) map[string]string {
		t.Helper()
		m := build(t, o)
		for _, s := range serials {
			mustDo(t, m, swap(s, nil), machine.Applied)
		}
		out := map[string]string{}
		for id := range numbers {
			out[id] = numberOf(m, id)
		}
		return out
	}
	once := replaced(t, numbered(numbers), "SN-1")
	t.Run("the numbers of a new part are related as those of the old one", func(t *testing.T) {
		mac := identity.Digits(once["gpu1.mac.1"])
		if once["gpu1.guid.2"] != once["gpu1.guid"] || once["gpu1.guid.1"] != mac[:6]+"0300"+mac[6:] {
			t.Errorf("the new part has %v", once)
		}
	})
	t.Run("T-MODEL-471", func(t *testing.T) {
		if strings.HasPrefix(once["gpu1.mac.1"], "02:5A:5A:5A") {
			t.Errorf("%s is drawn from fewer digits than its last six", once["gpu1.mac.1"])
		}
		if again := replaced(t, numbered(numbers), "SN-1"); !maps.Equal(again, once) {
			t.Errorf("the same replacement gives %v and %v", once, again)
		}
		elsewhere := numbered(numbers)
		elsewhere.seed++
		for name, got := range map[string]map[string]string{"another serial number": replaced(t, numbered(numbers), "SN-2"),
			"another machine": replaced(t, elsewhere, "SN-1")} {
			for id, was := range numbers {
				own := strings.HasPrefix(id, "gpu1.") && id != "gpu1.temp0"
				if own == (got[id] == once[id]) || own == (got[id] == was) {
					t.Errorf("%s: %s is %q, was %q, and in the first %q", name, id, got[id], was, once[id])
				}
			}
		}
	})
	t.Run("a part put in again has the numbers that it had", func(t *testing.T) {
		for _, serials := range [][]string{{"SN-1", "SN-1"}, {"SN-1", "SN-2", "SN-1"}} {
			if got := replaced(t, numbered(numbers), serials...); !maps.Equal(got, once) {
				t.Errorf("after %v: %v, and first %v", serials, got, once)
			}
		}
		if got := replaced(t, numbered(numbers), "SN-1", "SN-0000"); !maps.Equal(got, numbers) {
			t.Errorf("the part of the start has %v, and had %v", got, numbers)
		}
		padded := numbered(numbers)
		padded.state[gpuSerial] = valid("SN-0000   ")
		if got := replaced(t, padded, "SN-1", "SN-0000"); !maps.Equal(got, numbers) {
			t.Errorf("the part of the start, whose serial number is padded there, has %v, and had %v", got, numbers)
		}
		m := build(t, numbered(numbers))
		mustDo(t, m, swap("SN-1", stating("gpu1.mac.1", "02:00:5E:AB:CD:EF")), machine.Applied)
		mustDo(t, m, swap("SN-1", nil), machine.Applied)
		if got := numberOf(m, "gpu1.mac.1"); got != once["gpu1.mac.1"] {
			t.Errorf("one stated for the part before is %s in the next, want %s", got, once["gpu1.mac.1"])
		}
	})
	t.Run("a serial number that reads as an address is the one stated", func(t *testing.T) {
		m := build(t, numbered(numbers))
		mustDo(t, m, swap("02005e00aaaa", nil), machine.Applied)
		mustDo(t, m, swap("02005e00bbbb", nil), machine.Applied)
		if got := numberOf(m, "gpu1.serial"); got != "02005e00bbbb" {
			t.Errorf("the serial number is %q", got)
		}
	})
	t.Run("an address that the machine has is not drawn, nor are its neighbours then", func(t *testing.T) {
		first := once["gpu1.mac.1"]
		held := maps.Clone(numbers)
		held["nic1.mac.1"] = strings.ToLower(strings.ReplaceAll(first, ":", "-"))
		if got := replaced(t, numbered(held), "SN-1"); got["gpu1.mac.1"] == first ||
			got["gpu1.mac.2"] == once["gpu1.mac.2"] || !strings.HasPrefix(got["gpu1.mac.2"], "02:5A:5A:") {
			t.Errorf("beside a part that has it: %v, and first %v", got, once)
		}
		m := build(t, numbered(numbers))
		mustDo(t, m, swap("SN-1", stating("gpu1.mac.2", first)), machine.Applied)
		if got := numberOf(m, "gpu1.mac.1"); got == first || numberOf(m, "gpu1.mac.2") != first {
			t.Errorf("both ports have %s, which the act states of the second", got)
		}
	})
	t.Run("what the act states is the new part's, its neighbours follow it, and the rest is drawn", func(t *testing.T) {
		m := build(t, numbered(numbers))
		const mine = "0200.5eab.cdef"
		given := stating("gpu1.mac.1", mine)
		mustDo(t, m, swap("SN-1", given), machine.Applied)
		clear(given)
		done, _, _ := m.Events(0)
		if a, _ := done[len(done)-1].Cause.Act.(machine.Replace); a.Identity[statekey.Quantity("gpu1.mac.1")] != mine {
			t.Errorf("the act told is %+v, and is another once its caller changes what it gave", a)
		}
		if events := done[len(done)-1].Events; !slices.IsSortedFunc(events[:len(events)-1], func(a, b machine.Event) int {
			return strings.Compare(a.Key.String(), b.Key.String())
		}) {
			t.Errorf("the numbers change in no order: %v", events)
		}
		want := maps.Clone(once)
		maps.Copy(want, map[string]string{"gpu1.mac.1": "02:00:5E:AB:CD:EF", "gpu1.mac.2": "02:00:5E:AB:CD:F0", // as the old one
			"gpu1.guid": "02005e0300abcdee", "gpu1.guid.2": "02005e0300abcdee", "gpu1.guid.1": "02005e0300abcdef"})
		for id := range numbers {
			if got := numberOf(m, id); got != want[id] {
				t.Errorf("%s is %q, want %q", id, got, want[id])
			}
		}
	})
	t.Run("a number that the part has at two places is stated for both", func(t *testing.T) {
		m := build(t, numbered(numbers))
		const mine = "02005e0300abcdef"
		mustDo(t, m, swap("SN-1", stating("gpu1.guid", mine)), machine.Applied)
		if got := numberOf(m, "gpu1.guid.2"); got != mine || numberOf(m, "gpu1.guid") != mine {
			t.Errorf("the other place has %s, want %s", got, mine)
		}
	})
	t.Run("an act that states what the part has not, or cannot have, is invalid", func(t *testing.T) {
		all := maps.Clone(numbers)
		all["gpu1.part-number"], all["gpu1.uuid"] = "GPU-100", "N/A"
		o := numbered(all)
		o.hw = rigHardware()
		o.hw.Signals = map[string]platform.Signal{"gpu1.guid.7": {From: "5"}}
		m := build(t, o)
		var acts []machine.Command
		for id, text := range map[string]string{"gpu1.part-number": "  ",
			"gpu1.guid.3": "02005e0300002001", "nic1.mac.1": port,
			"gpu1.serial": "SN-2", "gpu1.temp0": "41", "gpu1.guid.7": "02005e0300002001", "gpu1.uuid": "any text",
			"gpu1.guid": "02005e003001", "gpu1.guid.1": "03005e0300002001", "gpu1.guid.2": "01005efffe002002"} {
			acts = append(acts, swap("SN-1", stating(id, text)))
		}
		for _, text := range []string{"N/A", "03:00:5E:00:20:01", "00:00:00:00:00:00", "", "zz-02005e003001",
			"02:00:5E:00:30:01 02:00:5E:00:30:02"} {
			acts = append(acts, swap("SN-1", stating("gpu1.mac.1", text)))
		}
		for _, control := range []string{"A\nB", "A\x00", "\x7f", "A\u0085B"} {
			acts = append(acts, swap(control, nil), swap("SN-1", stating("gpu1.part-number", control)))
		}
		refusedAll(t, m, machine.Invalid, acts...)
		mustDo(t, m, swap("SN-1", stating("gpu1.uuid", uuid)), machine.Applied)
		if got := numberOf(m, "gpu1.guid.7"); got != "5" {
			t.Errorf("a signal of such a name reads %q after a replacement", got)
		}
	})
	t.Run("a number stated may leave out the word that the old one has before it, and no other", func(t *testing.T) {
		const next = "5e0c7a51-6d3e-4f82-9a17-c45e08d1f36b"
		for text, want := range map[string]machine.Outcome{next: machine.Applied, "GPU-" + next: machine.Applied,
			"NIC-" + next: machine.Invalid} {
			m := build(t, numbered(map[string]string{"gpu1.uuid": "GPU-" + uuid}))
			mustDo(t, m, swap("SN-1", stating("gpu1.uuid", text)), want)
			if got := numberOf(m, "gpu1.uuid"); want == machine.Applied && got != "GPU-"+next {
				t.Errorf("%s stated is %s", text, got)
			}
		}
	})
	t.Run("machines that start with fewer numbers, or none", func(t *testing.T) {
		m := build(t, numbered(numbers))
		first := saved(t, m)
		for name, o := range map[string]rigOpts{
			// Which is the same number.
			"some":                                  numbered(map[string]string{"gpu1.guid": "0200:5E03:0000:2000"}),
			"the address that another is made from": numbered(map[string]string{"gpu1.mac.1": port}),
			"the number made from an address":       numbered(map[string]string{"gpu1.guid.1": numbers["gpu1.guid.1"]}),
			"the part number alone": {seed: 7, state: map[statekey.Key]machine.Value{
				statekey.PartNumber("gpu1"): valid("GPU-100")}},
			"none": {state: map[statekey.Key]machine.Value{}, seed: 7},
		} {
			maps.Copy(o.state, powered())
			few := build(t, o)
			mustRestore(t, few, first)
			mustRestore(t, m, saved(t, few))
			there := map[string]string{}
			for id := range numbers {
				there[id] = numberOf(m, id)
			}
			if !maps.Equal(there, numbers) {
				t.Errorf("%s: of a part never replaced %v, want %v", name, there, numbers)
			}
			// Replaced there, back, there again and back.
			mustDo(t, few, swap("SN-1", nil), machine.Applied)
			for range 2 {
				mustRestore(t, m, saved(t, few))
				for id := range numbers {
					got := numberOf(m, id)
					if got != once[id] && identity.Digits(got) != identity.Digits(once[id]) {
						t.Errorf("%s: %s is %q, want %q", name, id, got, once[id])
					}
				}
				mustRestore(t, few, saved(t, m))
			}
		}
	})
	t.Run("a part number that the machine holds is stated where it began with none", func(t *testing.T) {
		m := build(t, numbered(nil))
		mustDo(t, m, swap("SN-1", stating("gpu1.part-number", "GPU-200")), machine.Invalid)
		mustRestore(t, m, saved(t, build(t, numbered(map[string]string{"gpu1.part-number": "GPU-100"}))))
		mustDo(t, m, swap("SN-1", stating("gpu1.part-number", "GPU-200")), machine.Applied)
		if got := numberOf(m, "gpu1.part-number"); got != "GPU-200" {
			t.Errorf("the part number is %q, want GPU-200", got)
		}
		long := strings.Repeat("x", statekey.MaxText+1)
		mustDo(t, m, swap("SN-2", stating("gpu1.part-number", long)), machine.Invalid)
		mustDo(t, m, swap("SN-2", stating("gpu1.part-number", "A\nB")), machine.Invalid)
	})
	t.Run("another serial number tells of no new part", func(t *testing.T) {
		m, o := build(t, numbered(numbers)), numbered(nil)
		o.state[gpuSerial] = valid("SN-9")
		mustRestore(t, m, saved(t, build(t, o)))
		for id, want := range map[string]string{"gpu1.serial": "SN-9", "gpu1.mac.1": port} {
			if got := numberOf(m, id); got != want {
				t.Errorf("%s is %q, want %q", id, got, want)
			}
		}
	})
	t.Run("the mark of a new part has no text, and is no other thing's", func(t *testing.T) {
		m := build(t, numbered(numbers))
		mustDo(t, m, swap("SN-1", nil), machine.Applied)
		for k, text := range map[string]string{"gpu1.renewed": "x", "host.renewed": ""} {
			_, err := m.Prepare(bytes.NewReader(mutate(t, saved(t, m), func(v map[string]any) {
				stateOf(v)[k] = map[string]any{"text": text, "validity": "valid"}
			})))
			if !errors.Is(err, machine.ErrSnapshot) {
				t.Errorf("%s of %q: %v, want %v", k, text, err, machine.ErrSnapshot)
			}
		}
	})
	t.Run("a part number that is stated stays until another is, or the part of the start is back", func(t *testing.T) {
		m := build(t, numbered(map[string]string{"gpu1.part-number": " GPU-100  "}))
		start := numberOf(m, "gpu1.serial")
		for _, c := range []struct {
			serial string
			stated map[statekey.Key]string
			want   string
		}{
			{"SN-1", stating("gpu1.part-number", "GPU-2"), " GPU-2    "},
			{"SN-2", nil, " GPU-2    "},
			{"SN-2", stating("gpu1.part-number", "GPU-3"), " GPU-3    "},
			{start, nil, " GPU-100  "},
			{start, stating("gpu1.part-number", "GPU-4"), " GPU-4    "},
		} {
			mustDo(t, m, swap(c.serial, c.stated), machine.Applied)
			if got := numberOf(m, "gpu1.part-number"); got != c.want {
				t.Errorf("%s with %v has the part number %q, want %q", c.serial, c.stated, got, c.want)
			}
		}
	})
	t.Run("the part number stays that of the part before, whatever this machine started with", func(t *testing.T) {
		m, o := build(t, numbered(map[string]string{"gpu1.part-number": "GPU-100"})),
			numbered(map[string]string{"gpu1.part-number": "GPU-200"})
		other := build(t, o)
		mustRestore(t, other, saved(t, m))
		mustDo(t, other, swap(" SN-1  ", nil), machine.Applied)
		number, serial := numberOf(other, "gpu1.part-number"), numberOf(other, "gpu1.serial")
		if number != "GPU-100" || serial != "SN-1" {
			t.Errorf("the new part has part number %q and serial number %q", number, serial)
		}
		refusedAll(t, other, machine.Invalid, swap("  ", nil))
	})
	t.Run("a number that a snapshot lacks is drawn from the seed of the snapshot", func(t *testing.T) {
		alone := build(t, numbered(map[string]string{"gpu1.guid": numbers["gpu1.guid"]}))
		mustDo(t, alone, swap("SN-1", nil), machine.Applied)
		o := numbered(numbers)
		o.seed++
		m := build(t, o)
		mustRestore(t, m, saved(t, alone))
		if got := numberOf(m, "gpu1.uuid"); got != once["gpu1.uuid"] {
			t.Errorf("the UUID is %q, want %q", got, once["gpu1.uuid"])
		}
	})
	t.Run("T-MODEL-472", func(t *testing.T) {
		m := build(t, numbered(numbers))
		older := mutate(t, saved(t, m), func(v map[string]any) {
			for id := range numbers {
				if id != "gpu1.temp0" {
					delete(stateOf(v), statekey.Quantity(id).String())
				}
			}
		})
		mustDo(t, m, swap("SN-1", nil), machine.Applied)
		newer := saved(t, m)
		for _, c := range []struct {
			name string
			blob []byte
			want map[string]string
		}{{"one of before the machine held them", older, numbers}, {"one of a part replaced", newer, once}} {
			mustRestore(t, m, c.blob)
			for _, id := range slices.Sorted(maps.Keys(numbers)) {
				if got := numberOf(m, id); got != c.want[id] {
					t.Errorf("%s: %s is %q, want %q", c.name, id, got, c.want[id])
				}
			}
		}
	})
}

func TestKept(t *testing.T) {
	const uuid = "2b0c7a51-6d3e-4f82-9a17-c45e08d1f36b"
	state := map[statekey.Key]machine.Value{}
	for id, text := range map[string]string{"nic1.mac.1": "02:00:5e:00:20:01", "nic1.mac.2": "02:00:5e:00:20:02",
		"nic1.guid": "02005e0300002000", "nic1.guid.2": "02005e0300002002", "nic1.guid.7": "1122334455667701",
		"nic1.serial": "SN-1", "nic1.uuid": "N/A", "gpu1.guid.1": "02005e0300002001", "gpu1.guid.2": "02005e0300003001",
		"gpu1.uuid": uuid, "gpu1.serial": "SN-2"} {
		state[statekey.Quantity(id)] = valid(text)
	}
	parts := machine.PartsOf(&platform.Hardware{}, state)
	for name, c := range map[string]struct {
		id, text string
		with     string // what is stated of gpu1.guid.2
		kept     bool
	}{
		"another part's, in another form":            {id: "nic1.mac.1", text: "0200.5e00.3001", kept: true},
		"another part's that has one stated":         {id: "nic1.mac.1", text: "02:00:5e:00:30:01", with: "02005e0300004001"},
		"its own from the start, which another has":  {id: "nic1.mac.1", text: "02:00:5e:00:20:01"},
		"one that its other port moves away from":    {id: "nic1.mac.1", text: "02:00:5e:00:20:02"},
		"its other port's, which does not follow it": {id: "nic1.guid.2", text: "1122334455667701", kept: true},
		"its port's, which the card may have":        {id: "nic1.guid", text: "1122334455667701"},
		"another part's UUID":                        {id: "nic1.uuid", text: uuid},
		"another part's serial number":               {id: "nic1.serial", text: "SN-2"},
	} {
		k := statekey.Quantity(c.id)
		stated := map[statekey.Key]string{k: c.text}
		if c.with != "" {
			stated[statekey.Quantity("gpu1.guid.2")] = c.with
		}
		if got, kept := parts.Kept(stated); kept != c.kept || kept && got != k {
			t.Errorf("%s: %q, %v", name, got, kept)
		}
	}
}

// A number that two keys started with is, in a text, that of the key that has it in this form. Where two have it so and are not
// one now, the text tells of neither, and none is taken for the other through the address that both are made from.
func TestRenamesApart(t *testing.T) {
	keyed := func(numbers map[string]string) map[statekey.Key]string {
		out := map[statekey.Key]string{}
		for id, text := range numbers {
			out[statekey.Quantity(id)] = text
		}
		return out
	}
	begun := map[string]string{"nic1.mac.1": "02:00:5e:00:20:01", "nic1.guid.1": "02005e0300002001",
		"nic1.guid.2": "02005e0300007001", "psu1.guid.2": "02005e0300007001"}
	state := map[statekey.Key]machine.Value{}
	for k, text := range keyed(begun) {
		state[k] = valid(text)
	}
	renamed := machine.PartsOf(&platform.Hardware{}, state).Renames(keyed(map[string]string{"nic1.mac.1": "02:00:5e:00:30:01",
		"nic1.guid.1": "02005e0300004001", "nic1.guid.2": "02005e0300005001"}))
	for text, want := range map[string]string{"mac 02005E002001": "mac 02005E003001", "0x02005e0300002001": "0x02005e0300004001",
		"02005e0300007001": ""} {
		if got, _, ok := renamed(text); got != want || ok != (want != "") {
			t.Errorf("%s is written as %q, %v, want %q", text, got, ok, want)
		}
	}
}
