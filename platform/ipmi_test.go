// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/ipmi/records"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
)

// ipmiWith is the base BMC set with its IPMI keys.
func ipmiWith(keys string) string { return bmcWith("{}\nipmi: " + keys) }

const saidSwitch = "/ipmi/enabledAt: no place, which is a path and the pointer of a member"

const (
	saidAccumulate = "/ipmi/sol/accumulate: no multiple of 5ms from 5ms to 1275ms"
	saidRetry      = "/ipmi/sol/retryInterval: no multiple of 10ms from 0s to 2550ms"
)

const saidValues = "/ipmi/identify: no value for lit or for off, or one value for both"

// indicator is a place that shows the identify state.
const indicator = "\"/redfish/v1/Systems/1#/LocationIndicatorActive\""

const (
	wrongType = "has a value of the wrong type"
	saidLit   = "an identify value that is no boolean and no text of 1 to 64 bytes"
	saidLAN   = "the value of a parameter that is no text and no whole number"
)

const misread = "a number that is neither decimal digits nor 0x and hexadecimal digits"

var ipmiCases = []struct {
	name, keys string
	said       string // after the file, and empty where the tree loads
}{
	{"nothing stated", "{}", ""},
	{"a channel of nothing", "{channel: {}}", ""},
	{"the highest of each", "{channel: {number: 11, limit: oem}}", ""},
	{"a switch", "{enabledAt: \"/redfish/v1/Managers/1/NetworkProtocol#/IPMI/ProtocolEnabled\"}", ""},
	{"a switch of nothing", "{enabledAt: \"\"}", saidSwitch},
	{"a switch at no pointer", "{enabledAt: /redfish/v1/Managers/1}", saidSwitch},
	{"a switch at a whole resource", "{enabledAt: \"/redfish/v1/Managers/1#\"}", saidSwitch},
	{"a switch at no path", "{enabledAt: \"#/IPMI\"}", saidSwitch},
	{"a switch at a place by its name", "{enabledAt: \"{manager}#/IPMI\"}", saidSwitch},
	{"a switch above the root", "{enabledAt: \"/redfish/v1/../v1#/IPMI\"}", saidSwitch},
	{"a switch of null", "{enabledAt: ~}", "/ipmi: a null, which would read as left out"},
	{"a null", "~", "/ipmi: a null, which would read as left out"},
	{"a null within", "{channel: {limit: ~}}", "/ipmi: a null, which would read as left out"},
	{"a channel of zero", "{channel: {number: 0}}", "/ipmi/channel/number: a channel number outside 1 to 11"},
	{"a channel no LAN has", "{channel: {number: 12}}", "/ipmi/channel/number: a channel number outside 1 to 11"},
	{"a limit of no level", "{channel: {limit: none}}", "/ipmi/channel/limit: a level no session has"},
	{"a channel past a byte", "{channel: {number: 257}}", "/ipmi/channel/number: " + wrongType},
	{"a limit there is not", "{channel: {limit: zqcanary}}", "/ipmi/channel/limit: " + wrongType},
	{"a restore policy", "{restorePolicyAt: \"/redfish/v1/Systems/1#/PowerRestorePolicy\"}", ""},
	{"a restore policy of null", "{restorePolicyAt: ~}", "/ipmi: a null, which would read as left out"},
	{"a restore policy at no pointer", "{restorePolicyAt: /redfish/v1/Systems/1}",
		"/ipmi/restorePolicyAt: no place, which is a path and the pointer of a member"},
	{"an indicator", "{identify: {at: " + indicator + ", lit: true, off: false}}", ""},
	{"an indicator of texts", "{identify: {at: " + indicator + ", lit: Lit, off: Off}}", ""},
	{"an indicator of a text and a boolean", "{identify: {at: " + indicator + ", lit: Lit, off: false}}",
		"/ipmi/identify: a text and a boolean, which no one property holds"},
	{"an indicator at the switch", "{enabledAt: " + indicator + ", identify: {at: " + indicator + ", lit: true, off: false}}",
		"/ipmi/identify/at: the place of another key"},
	{"an indicator at the restore policy", "{restorePolicyAt: " + indicator + ", identify: {at: " + indicator +
		", lit: Lit, off: Off}}", "/ipmi/identify/at: the place of another key"},
	{"an indicator of nothing", "{identify: {}}", "/ipmi/identify/at: no place, which is a path and the pointer of a member"},
	{"an indicator at no place", "{identify: {at: /redfish/v1, lit: true, off: false}}",
		"/ipmi/identify/at: no place, which is a path and the pointer of a member"},
	{"an indicator never lit", "{identify: {at: " + indicator + ", off: false}}", saidValues},
	{"an indicator never off", "{identify: {at: " + indicator + ", lit: true}}", saidValues},
	{"an indicator of one value", "{identify: {at: " + indicator + ", lit: Lit, off: Lit}}", saidValues},
	{"an indicator of a number", "{identify: {at: " + indicator + ", lit: 1, off: 0}}", "/ipmi/identify/lit: " + saidLit},
	{"an indicator of an empty text", "{identify: {at: " + indicator + ", lit: Lit, off: \"\"}}",
		"/ipmi/identify/off: " + saidLit},
	{"an indicator of the longest text", "{identify: {at: " + indicator + ", lit: " + strings.Repeat("x", 64) + ", off: Off}}",
		""},
	{"an indicator of a text too long", "{identify: {at: " + indicator + ", lit: " + strings.Repeat("x", 65) + ", off: Off}}",
		"/ipmi/identify/lit: " + saidLit},
	{"an indicator of a list", "{identify: {at: " + indicator + ", lit: [true], off: false}}", "/ipmi/identify/lit: " + saidLit},
	{"controls", "{control: {down: shutdown, up: button, cycle: ac-cycle, hardReset: restart, diagnostic: host-reset, " +
		"soft: off}}", ""},
	{"a control of null", "{control: {cycle: ~}}", "/ipmi: a null, which would read as left out"},
	{"a control of no act", "{control: {hardReset: zqcanary}}", "/ipmi/control/hardReset: no act that a reset does"},
	{"a control of nothing", "{control: {up: \"\"}}", "/ipmi/control/up: no act that a reset does"},
	{"a control there is not", "{control: {reset: off}}", "a value"},
	{"a boot store without the capability", "{boot: {store: joined}}",
		"/ipmi/boot: a store for a set without the boot-override capability"},
	{"a boot store there is not", "{boot: {store: both}}", "/ipmi/boot/store: neither joined nor split"},
	{"a boot store of none", "{boot: {}}", "/ipmi/boot/store: neither joined nor split"},
	{"a split store that no boot is said to take", "{boot: {store: split}}",
		"/ipmi/boot/consumes: neither ipmi nor redfish, where the stores are split"},
	{"a split store that a boot takes elsewhere", "{boot: {store: split, consumes: both}}",
		"/ipmi/boot/consumes: neither ipmi nor redfish, where the stores are split"},
	{"a choice between joined stores", "{boot: {store: joined, consumes: ipmi}}",
		"/ipmi/boot/consumes: a choice between stores that are joined"},
	{"serial over LAN", "{sol: {}}", ""},
	{"serial over LAN, stated whole", "{sol: {computer: host, enabled: false, level: oem, accumulate: 1275ms, " +
		"sendThreshold: 255, retries: 0, retryInterval: 0s, bitRate: 9600}}", ""},
	{"serial over LAN of null", "{sol: ~}", "/ipmi: a null, which would read as left out"},
	{"serial over LAN at a level that activates nothing", "{sol: {level: callback}}", "/ipmi/sol/level: a level under user"},
	{"serial over LAN at no level", "{sol: {level: none}}", "/ipmi/sol/level: a level under user"},
	{"no accumulation", "{sol: {accumulate: 0s}}", saidAccumulate},
	{"a long accumulation", "{sol: {accumulate: 1280ms}}", saidAccumulate},
	{"an accumulation between two", "{sol: {accumulate: 7ms}}", saidAccumulate},
	{"a threshold of none", "{sol: {sendThreshold: 0}}", "/ipmi/sol/sendThreshold: a number outside 1 to 255"},
	{"a threshold past a byte", "{sol: {sendThreshold: 256}}", "/ipmi/sol/sendThreshold: a number outside 1 to 255"},
	{"more retries than there are", "{sol: {retries: 8}}", "/ipmi/sol/retries: a number outside 0 to 7"},
	{"fewer retries than none", "{sol: {retries: -1}}", "/ipmi/sol/retries: " + misread},
	{"a retry interval between two", "{sol: {retryInterval: 15ms}}", saidRetry},
	{"a long retry interval", "{sol: {retryInterval: 2560ms}}", saidRetry},
	{"a bit rate there is not", "{sol: {bitRate: 4800}}",
		"/ipmi/sol/bitRate: none of the rates that IPMI has a number for, 9600 to 115200"},
	{"a null boot store", "{boot: ~}", "/ipmi: a null, which would read as left out"},
	{"a key there is not", "{records: {}}", "a value"},
	{"a channel in octal", "{channel: {number: 010}}", "/ipmi/channel/number: " + misread},
	{"a record in octal", "{sdr: [{id: 1, full: {}}, {id: 010}]}", "/ipmi/sdr/1/id: " + misread},
	{"a sensor in octal", "{sdr: [{full: {number: 010}}]}", "/ipmi/sdr/0/full/number: " + misread},
	{"an entity in octal", "{sdr: [{compact: {entity: {id: 010}}}]}", "/ipmi/sdr/0/compact/entity/id: " + misread},
	{"a threshold in octal", "{sdr: [{full: {thresholds: {upperCritical: 010}}}]}",
		"/ipmi/sdr/0/full/thresholds/upperCritical: " + misread},
	{"states in octal", "{sdr: [{reading: {states: {here: 010}}}]}", "/ipmi/sdr/0/reading/states: " + misread},
	{"a reading in octal", "{sdr: [{reading: {value: 010}}]}", "/ipmi/sdr/0/reading/value: " + misread},
	{"a factor in octal", "{sdr: [{full: {m: 010}}]}", "/ipmi/sdr/0/full/m: " + misread},
	{"an offset below zero in octal", "{sdr: [{full: {b: -010}}]}", "/ipmi/sdr/0/full/b: " + misread},
	{"an exponent in octal", "{sdr: [{full: {resultExponent: -07}}]}", "/ipmi/sdr/0/full/resultExponent: " + misread},
	{"factors below zero, and an id of digits", "{sdr: [{id: 1, full: {owner: 0x20, number: 1, eventType: 1, m: -5, b: -0x10, " +
		"bExponent: -1, resultExponent: -2, idString: 010}}]}", ""},
	{"a device in octal", "{fru: [{id: 010}]}", "/ipmi/fru/0/id: " + misread},
	{"a chassis type in octal", "{fru: [{id: 1, chassis: {type: 010}}]}", "/ipmi/fru/0/chassis/type: " + misread},
	{"a device of digits", "{fru: [{id: 1, board: {serialNumber: {value: 010}}, multiRecords: [{type: 8, data: 0102}]}]}", ""},
	{"a parameter in octal", "{lan: {arpControl: {value: 010}}}", "/ipmi/lan/arpControl/value: " + misread},
	{"a threshold of characters in octal", "{sol: {sendThreshold: 010}}", "/ipmi/sol/sendThreshold: " + misread},
	{"a key twice", "{channel: {}, channel: {}}", "a key twice"},
}

func TestIPMISet(t *testing.T) {
	for _, c := range slices.Concat(ipmiCases, lanCases) {
		t.Run(c.name, func(t *testing.T) {
			p, err := platform.Load(tree(map[string]string{bmcSet: ipmiWith(c.keys)}), b1)
			if c.said == "" {
				if err != nil || p.Sets["bmc"].IPMI == nil {
					t.Fatalf("Load = %v, want a set that serves IPMI", err)
				}
				return
			}
			want := "platform: " + bmcSet + " is not valid platform data: " + c.said
			if c.said == "a value" { // of a type the decoder refuses, which it says nothing more of
				want = "platform: " + bmcSet + " is not valid platform data"
			}
			if !errors.Is(err, platform.ErrMalformed) || err.Error() != want {
				t.Errorf("Load = %v, want %q", err, want)
			}
		})
	}
	t.Run("what is stated is read", func(t *testing.T) {
		i := load(t, tree(map[string]string{bmcSet: ipmiWith("{channel: {number: 8, limit: operator}}")}), b1).Sets["bmc"].IPMI
		if i.Channel.Number == nil || *i.Channel.Number != 8 || i.Channel.Limit != profile.Operator {
			t.Errorf("ipmi %+v", i)
		}
		if path, pointer := platform.PlaceOf(i.EnabledAt); path != "" || pointer != "" {
			t.Errorf("a switch at %q#%q where none is stated", path, pointer)
		}
		stated := ipmiWith("{enabledAt: \"/redfish/v1/Managers/1#/IPMI/On\"}")
		i = load(t, tree(map[string]string{bmcSet: stated}), b1).Sets["bmc"].IPMI
		if path, pointer := platform.PlaceOf(i.EnabledAt); path != "/redfish/v1/Managers/1" || pointer != "/IPMI/On" {
			t.Errorf("a switch at %q#%q", path, pointer)
		}
	})
	t.Run("the indicator and the controls are read", func(t *testing.T) {
		i := load(t, tree(map[string]string{bmcSet: ipmiWith("{identify: {at: " + indicator + ", lit: Lit, off: Off}, " +
			"control: {cycle: ac-cycle, soft: off}, restorePolicyAt: \"/redfish/v1/Systems/1#/PowerRestorePolicy\"}")}), b1).
			Sets["bmc"].IPMI
		if d := *i.Identify; d.Lit != `"Lit"` || d.Off != `"Off"` {
			t.Errorf("identify %+v", d)
		}
		if path, pointer := platform.PlaceOf(i.RestorePolicyAt); path != "/redfish/v1/Systems/1" ||
			pointer != "/PowerRestorePolicy" {
			t.Errorf("a restore policy at %q#%q", path, pointer)
		}
		want := []platform.ControlRow{{Name: "down", Act: "off"}, {Name: "up", Act: "on"},
			{Name: "cycle", Act: "ac-cycle", Stated: true}, {Name: "hardReset", Act: "host-reset"},
			{Name: "diagnostic", Act: "nmi"}, {Name: "soft", Act: "off", Stated: true}}
		if got := i.Control.Rows(); !slices.Equal(got, want) {
			t.Errorf("controls %+v, want %+v", got, want)
		}
		if got := (platform.IPMIControl{}).Rows(); got[2].Act != "dc-cycle" || got[5].Act != "shutdown" {
			t.Errorf("controls %+v where none is stated", got)
		}
	})
	t.Run("a boot store is read where the set takes the override", func(t *testing.T) {
		for keys, want := range map[string]platform.IPMIBoot{"{store: joined}": {Store: platform.BootJoined},
			"{store: split, consumes: redfish}": {Store: platform.BootSplit, Consumes: platform.BootRedfish}} {
			set := bmcWith("{boot-override: {}}\nipmi: {boot: " + keys + "}")
			if got := load(t, tree(map[string]string{bmcSet: set}), b1).Sets["bmc"].IPMI.Boot; got == nil || *got != want {
				t.Errorf("%s is read as %+v", keys, got)
			}
		}
	})
	t.Run("serial over LAN is read", func(t *testing.T) {
		for keys, want := range map[string]uint8{"{}": 0,
			"{enabled: false, level: operator, accumulate: 50ms, sendThreshold: 96, retries: 2, retryInterval: 500ms, " +
				"bitRate: 115200}": 10} {
			i := load(t, tree(map[string]string{bmcSet: ipmiWith("{sol: " + keys + "}")}), b1).Sets["bmc"].IPMI
			if i.SOL == nil {
				t.Fatalf("%s is read as no serial over LAN", keys)
			}
			if got := i.SOL.Rate(); got != want {
				t.Errorf("%s is read at the rate %d, want %d", keys, got, want)
			}
		}
	})
	t.Run("serial over LAN is of a computer that there is", func(t *testing.T) {
		const words = ": /ipmi/sol/computer: no computer of the hardware"
		for computer, loads := range map[string]bool{"host": true, "zqcanary": false, `""`: false} {
			_, err := platform.Load(tree(map[string]string{bmcSet: ipmiWith("{sol: {computer: " + computer + "}}")}), b1)
			refused := errors.Is(err, platform.ErrReference) && strings.HasSuffix(err.Error(), words)
			if loads != (err == nil) || loads == refused {
				t.Errorf("the computer %s: %v, want it loaded: %v", computer, err, loads)
			}
		}
	})
	t.Run("a firmware is one that a component has", func(t *testing.T) {
		const words = ": /ipmi/firmware: no firmware of a component"
		for key, loads := range map[string]bool{"psu.fw": true, "bridge/x3.fw": true, "bridge/x4.fw": false, `""`: false,
			"psu": false, "psu.zqcanary": false} {
			_, err := platform.Load(tree(map[string]string{bmcSet: ipmiWith("{firmware: " + key + "}")}), b1)
			refused := errors.Is(err, platform.ErrReference) && strings.HasSuffix(err.Error(), words)
			if loads != (err == nil) || loads == refused {
				t.Errorf("the firmware %s: %v, want it loaded: %v", key, err, loads)
			}
		}
	})
	t.Run("a stand-in serves none of what the set it takes its templates from does", func(t *testing.T) {
		lender := ipmiWith("{channel: {number: 8}}")
		fsys := tree(map[string]string{bmcSet: lender, bmc8Set: standIn(),
			"bundles/b5.yaml": bundle("bmc: STD-1.0.2, rly: REL-1.0")})
		if s := load(t, fsys, platform.Selection{Bundle: "b5"}).Sets["bmc"]; s.CaptureSet != bmcID || s.IPMI != nil {
			t.Errorf("templates from %q, ipmi %+v", s.CaptureSet, s.IPMI)
		}
	})
	t.Run("a set that states none serves none", func(t *testing.T) {
		if i := load(t, tree(nil), b1).Sets["bmc"].IPMI; i != nil {
			t.Errorf("ipmi %+v", i)
		}
	})
	t.Run("a set seen only through a join may not state it", func(t *testing.T) {
		_, err := platform.Load(tree(map[string]string{rlySet: with(rlySet, "capturedIn:", "ipmi: {}\ncapturedIn:")}), b1)
		if !errors.Is(err, platform.ErrMalformed) || !strings.HasPrefix(err.Error(), "platform: "+rlySet) ||
			!strings.Contains(err.Error(), "/ipmi: ") {
			t.Errorf("Load = %v, want the set refused at its ipmi", err)
		}
	})
}

// ipmiWords are a refusal's fixed words, after the place in the set where they name one.
var ipmiWords = regexp.MustCompile(`^[a-z ,]+(: (/ipmi(/enabledAt|/restorePolicyAt|/firmware|/identify(/at|/lit|/off)?|` +
	`/control(/[a-zA-Z]+)?|/lan(/[a-zA-Z]+(/at|/enabledAt|/value|/settable)?)?|/channel(/number|/limit)?|` +
	`/boot(/store|/consumes)?|` +
	`/sdr(/[0-9]+(/[a-zA-Z]+){0,4})?|/fru(/[0-9]+(/[a-zA-Z0-9]+){0,4})?|/sol(/[a-zA-Z]+)?)?: )?[a-zA-Z0-9 ,-]+)*$`)

// FuzzIPMISet holds the guard to its word: a set's IPMI keys load with a channel and a limit that a LAN may have, or are
// refused in fixed words that quote none of the file.
func FuzzIPMISet(f *testing.F) {
	for _, c := range slices.Concat(ipmiCases, lanCases) {
		f.Add(c.keys)
	}
	const sensor = "{id: 1, full: {owner: 0x20, number: 1, eventType: 1, m: 1}, reading: {source: 'q:a.b'}}"
	for _, records := range []string{sensor, sensor + ", " + sensor, "{raw: 000351c0040102a5a5}", "{raw: 00035}",
		"{id: 2, full: {}}",
		"{id: 2, compact: {owner: 0x20, eventType: 0x6f, shareCount: 2}, reading: {source: 'c:a', states: {present: 1}}}"} {
		f.Add("sdr: [" + records + "]")
	}
	for _, keys := range []string{"{}", "{computer: host, level: operator, accumulate: 5ms, retries: 0, retryInterval: 0s}",
		"{enabled: false, sendThreshold: 255, bitRate: 38400}", "{computer: a}", "{accumulate: 0s}", "{bitRate: 1}"} {
		f.Add("{sol: " + keys + "}")
	}
	const texts = "{id: 1, part: a, board: {manufactured: 2024-05-17, serialNumber: {source: 'q:a.b'}, custom: [{value: ab}]}}"
	for _, devices := range []string{texts, texts + ", " + texts, "{id: 0, raw: " + recordDevice + "}", "{id: 2, raw: 01}",
		"{id: 2, product: {language: 25, version: {source: '/a#/b'}}, multiRecords: [{type: 1, data: 'ff'}]}",
		"{id: 3, chassis: {type: 1, partNumber: {value: a}}}"} {
		f.Add("{fru: [" + devices + "]}")
	}
	f.Fuzz(func(t *testing.T, keys string) {
		p, err := platform.Load(tree(map[string]string{bmcSet: ipmiWith(keys)}), b1)
		if err != nil {
			said, named := strings.CutPrefix(err.Error(), "platform: "+bmcSet+" ")
			if !named || !ipmiWords.MatchString(said) {
				t.Fatalf("refused as %v, want the file named and fixed words", err)
			}
			return
		}
		i := p.Sets["bmc"].IPMI
		if i == nil {
			return
		}
		if n := i.Channel.Number; n != nil && (*n < 1 || *n > 11) || i.Channel.Limit == profile.NoAccess {
			t.Fatalf("loaded the channel %+v", i.Channel)
		}
		ids := map[uint16]bool{}
		stored, err := i.Records()
		for _, r := range stored {
			if ids[r.ID] || len(r.Bytes) < 5 || len(r.Bytes) != 5+int(r.Bytes[4]) {
				t.Fatalf("loaded the record %d of %d bytes, among %d", r.ID, len(r.Bytes), len(stored))
			}
			ids[r.ID] = true
		}
		if err != nil || len(stored) != len(i.SDR) {
			t.Fatalf("loaded %d records and serves %d, %v", len(i.SDR), len(stored), err)
		}
		if s := i.SOL; s != nil {
			wired := p.Hardware.Wiring["bmc"].Power
			if s.Computer != nil {
				wired = *s.Computer
			}
			_, ok := p.Hardware.Computers[wired]
			if !ok || s.Accumulate != nil &&
				(*s.Accumulate < ipmi.SOLAccumulateUnit || *s.Accumulate > 255*ipmi.SOLAccumulateUnit) ||
				s.SendThreshold != nil && (*s.SendThreshold < 1 || *s.SendThreshold > 255) ||
				s.Retries != nil && *s.Retries > ipmi.MaxSOLRetries ||
				s.Level != 0 && (s.Level.Privilege() < ipmi.PrivilegeUser || s.Level.Privilege() > ipmi.PrivilegeOEM) ||
				s.Rate() != 0 && (s.Rate() < 6 || s.Rate() > 10) {
				t.Fatalf("loaded serial over LAN as %+v at the rate %d", s, s.Rate())
			}
		}
		devices, err := i.Devices()
		if err != nil || len(devices) != len(i.FRU) {
			t.Fatalf("loaded %d devices and serves %d, %v", len(i.FRU), len(devices), err)
		}
		held := map[uint8]bool{0xff: true}
		for _, d := range devices {
			if held[d.ID] {
				t.Fatalf("loaded the device %d again, or the reserved one", d.ID)
			}
			held[d.ID] = true
			for _, text := range []string{"", "a", strings.Repeat("x", 63), strings.Repeat("x", 64)} {
				b := d.Image(func(string) string { return text })
				_, err := records.DecodeFRU(b)
				if len(b) > 0xffff || err != nil && (!d.Raw() || !errors.Is(err, ipmi.ErrUnserved)) {
					t.Fatalf("serves a device of %d bytes that cannot be read: %v", len(b), err)
				}
			}
		}
	})
}

// servedAt are the bundles that have the BMC serve IPMI, each with the set it selects.
func servedAt(p *platform.Platform) string {
	var out []string
	for b, s := range p.IPMISets("bmc") {
		out = append(out, b+" "+s.ID)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// Whether a controller serves IPMI at all is the whole tree's to say, and the same at each of its bundles.
func TestServesIPMI(t *testing.T) {
	for _, c := range []struct {
		name          string
		first, second string // the BMC's set at b1 and at b2
		want          string // the bundles that serve it, as the tree loaded whole has them
		alone         string // and as b1 loaded without the tree's other bundles does
	}{
		{"at no bundle", base[bmcSet], standIn(), "", ""},
		{"at the first", ipmiWith("{}"), standIn(), "b1 bmc/STD-1.0.1", "b1 bmc/STD-1.0.1"},
		{"at the second", base[bmcSet], standInWith("{}\nipmi: {}"), "b2 bmc/STD-1.0.2", ""},
		{"at both", ipmiWith("{}"), standInWith("{}\nipmi: {}"), "b1 bmc/STD-1.0.1, b2 bmc/STD-1.0.2", "b1 bmc/STD-1.0.1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := map[string]string{bmcSet: c.first, bmc8Set: c.second,
				"bundles/b2.yaml": bundle("bmc: STD-1.0.2, rly: REL-2.0")}
			pls, err := platform.LoadBundles(tree(files), []string{"b1", "b2"})
			if err != nil {
				t.Fatal(err)
			}
			for i, p := range pls {
				if got := p.ServesIPMI("bmc"); got != (c.want != "") || servedAt(p) != c.want {
					t.Errorf("bundle %d says %v, at %q, want %q", i+1, got, servedAt(p), c.want)
				}
				if p.ServesIPMI("rly") || p.ServesIPMI("none") {
					t.Errorf("bundle %d says that another controller serves IPMI", i+1)
				}
			}
			alone, err := platform.Load(tree(files), b1)
			if err != nil {
				t.Fatal(err)
			}
			if got := alone.ServesIPMI("bmc"); got != (c.alone != "") || servedAt(alone) != c.alone {
				t.Errorf("a bundle loaded alone says %v, at %q, want %q", got, servedAt(alone), c.alone)
			}
		})
	}
}
