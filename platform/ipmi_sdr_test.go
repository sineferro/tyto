// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi/records"
	"github.com/sineferro/tyto/platform"
)

// The fields of a sensor with thresholds, of one with states and of one another owner answers for, a number to follow.
const (
	analog   = "owner: 0x20, eventType: 1, m: 1, number: "
	discrete = "owner: 0x20, eventType: 0x6f, number: "
	foreign  = "owner: 0x2c, eventType: 1, m: 1, number: "
)

// An OEM record of id 1, and a full one of id 2 whose id string is in a form that tyto does not write.
const (
	oemRecord = "0100 51 c0 04 0a0b0c 01"
	bcdRecord = "0200 51 01 2c 200001 0701 0000 01 01 0000 0000 0000 00 01 00 00 01 00 00 00 00 00 00 " +
		"00 00 00 00 00 00 00 00 00 00 00 00 00 0000 00 41 12"
)

// comparedRecord is a full one whose masks compare a threshold that it does not say is settable or readable.
const comparedRecord = "0100 51 01 2b 200001 0701 0000 01 01 0010 0000 0000 00 01 00 00 01 00 00 00 00 00 00 " +
	"00 00 00 00 00 00 00 00 00 00 00 00 00 0000 00 c0"

const uncompared = "left out, where the masks have a reading compared with it"

func squeezed(text string) string { return strings.ReplaceAll(text, " ", "") }

var sdrCases = []struct {
	name, records string
	said          string // after /ipmi/sdr/, and empty where the tree loads
}{
	{"each form", "{id: 1, full: {" + analog + "1}}, {id: 2, compact: {" + discrete + "2}}, {id: 3, eventOnly: {" + discrete +
		"3}}, {id: 4, fruLocator: {accessAddress: 0x20, logical: true}}, {id: 5, controllerLocator: {address: 0x20}}, " +
		"{raw: c000" + squeezed(oemRecord)[4:] + "}", ""},
	{"no form", "{id: 1}", "0: not one form of a record"},
	{"two forms", "{id: 1, full: {}, compact: {}}", "0: not one form of a record"},
	{"a key there is not", "{id: 1, full: {zqcanary: 1}}", "a value"},
	{"no id", "{full: {" + analog + "1}}", "0/id: left out"},
	{"an id for the first", "{id: 0, full: {}}", "0/id: a record id of 0000h or FFFFh, which ask for the first and the last"},
	{"an id for the last", "{id: 0xffff, full: {}}",
		"0/id: a record id of 0000h or FFFFh, which ask for the first and the last"},
	{"a field of no such value", "{id: 1, full: {}}, {id: 2, full: {" + analog + "1, b: 512}}",
		"1/full: ipmi: value does not fit its field: B"},
	{"an id twice", "{id: 1, full: {" + analog + "1}}, {id: 1, full: {" + analog + "2}}", "1/full: the record id of another"},
	{"a sensor twice", "{id: 1, full: {" + analog + "1}}, {id: 2, eventOnly: {" + discrete + "1}}",
		"1/eventOnly/number: the sensor of another record"},
	{"a sensor that another shares", "{id: 1, compact: {" + discrete + "1, shareCount: 3}}, {id: 2, full: {" + analog + "3}}",
		"1/full/number: the sensor of another record"},
	{"the sensor after those another shares", "{id: 1, compact: {" + discrete + "1, shareCount: 3}}, {id: 2, full: {" +
		analog + "4}}", ""},
	{"one number on two LUNs and of two owners", "{id: 1, full: {" + analog + "1}}, {id: 2, full: {lun: 1, " + analog +
		"1}}, {id: 3, full: {" + foreign + "1}}", ""},
	{"shared to the last number", "{id: 1, compact: {" + discrete + "253, shareCount: 2}}", ""},
	{"shared past the last number", "{id: 1, compact: {" + discrete + "253, shareCount: 3}}",
		"0/compact/shareCount: a sensor number past 254"},

	{"raw that is read", "{raw: " + squeezed(bcdRecord) + "}", ""},
	{"raw beside an id", "{id: 1, raw: " + squeezed(oemRecord) + "}", "0/id: an id beside a raw record, which holds its own"},
	{"raw of the id of another", "{raw: " + squeezed(oemRecord) + "}, {id: 1, full: {}}", "1/full: the record id of another"},
	{"raw of no id", "{raw: 0000" + squeezed(oemRecord)[4:] + "}",
		"0/raw: a record id of 0000h or FFFFh, which ask for the first and the last"},
	{"raw of no hexadecimal", "{raw: zqcanary}", "0/raw: no bytes in hexadecimal"},
	{"raw cut short", "{raw: " + squeezed(oemRecord)[:16] + "}", "0/raw: ipmi: malformed: record length"},
	{"raw of nothing", "{raw: \"\"}", "0/raw: ipmi: malformed: record length"},
	{"raw of a header alone", "{raw: 000351c000}", "0/raw: a header alone, where a client may take the records to end"},
	{"raw of the longest", "{raw: 010051c0ff" + strings.Repeat("00", 255) + "}", ""},
	{"raw too long", "{raw: 010051c0ff" + strings.Repeat("00", 256) + "}", "0/raw: longer than a record can be"},

	{"each threshold that is compared", "{id: 1, full: {" + analog + "1, assertionMask: 0x7000, deassertionMask: 0x7000, " +
		"thresholds: {lowerNonCritical: 0, lowerCritical: 0, lowerNonRecoverable: 0, upperNonCritical: 0, upperCritical: 0, " +
		"upperNonRecoverable: 0}}}", ""},
	{"a threshold that is compared and left out", "{id: 2, full: {" + analog + "2}}, {id: 1, full: {" + analog +
		"1, deassertionMask: 0x3000, thresholds: {lowerNonCritical: 0, upperNonCritical: 9}}}",
		"1/full/thresholds/upperCritical: " + uncompared},
	{"masks of states", "{id: 1, full: {m: 1, " + discrete + "1, assertionMask: 0x7000, deassertionMask: 0x7000}}", ""},
	{"a threshold there is not", "{id: 1, full: {" + analog + "1, thresholds: {zqcanary: 1}}}", "a value"},
	{"raw of a threshold that is compared", "{raw: " + squeezed(comparedRecord) + "}", ""},

	{"a quantity", "{id: 1, full: {" + analog + "1}, reading: {source: \"q:a.b\"}}", ""},
	{"a quantity of a sensor without thresholds", "{id: 1, full: {m: 1, " + discrete + "1}, reading: {source: \"q:a.b\"}}", ""},
	{"states", "{id: 1, compact: {" + discrete + "1}, reading: {source: host.power, states: {\"on\": 0x7fff, \"off\": 0}}}", ""},
	{"a raw value", "{id: 1, full: {" + analog + "1}, reading: {value: 255}}", ""},
	{"stated states", "{id: 1, compact: {" + discrete + "1}, reading: {value: 0x7fff}}", ""},
	{"a reading of nothing", "{id: 1, full: {" + analog + "1}, reading: {}}", "0/reading: not one of a source and a value"},
	{"a source and a value", "{id: 1, full: {" + analog + "1}, reading: {source: \"q:a.b\", value: 1}}",
		"0/reading: not one of a source and a value"},
	{"a quantity with states", "{id: 1, full: {" + analog + "1}, reading: {source: \"q:a.b\", states: {a: 1}}}",
		"0/reading/states: states are of a source that is not a quantity, and of each such"},
	{"a presence without states", "{id: 1, compact: {" + discrete + "1}, reading: {source: \"c:card\"}}",
		"0/reading/states: states are of a source that is not a quantity, and of each such"},
	{"a value with states", "{id: 1, compact: {" + discrete + "1}, reading: {value: 1, states: {a: 1}}}",
		"0/reading/states: states are of a source that is not a quantity, and of each such"},
	{"states of a sensor with thresholds", "{id: 1, full: {" + analog + "1}, reading: {source: host.power, states: {a: 1}}}",
		"0/reading/states: states of a sensor with thresholds"},
	{"a state there is not", "{id: 1, compact: {" + discrete + "1}, reading: {source: host.power, states: {a: 0x8000}}}",
		"0/reading/states: a state past the fifteenth"},
	{"a raw value past a byte", "{id: 1, full: {" + analog + "1}, reading: {value: 256}}",
		"0/reading/value: past what the sensor can read"},
	{"stated states past the fifteenth", "{id: 1, compact: {" + discrete + "1}, reading: {value: 0x8000}}",
		"0/reading/value: past what the sensor can read"},
	{"a quantity for a compact record", "{id: 1, compact: {" + discrete + "1}, reading: {source: \"q:a.b\"}}",
		"0/reading/source: a quantity for a compact record, which has no factors"},
	{"factors that cannot be inverted", "{id: 1, full: {owner: 0x20, eventType: 1, number: 1}, reading: {source: \"q:a.b\"}}",
		"0/reading/source: ipmi: no conversion: no two readings"},
	{"factors without a formula", "{id: 1, full: {" + analog + "1, linearization: 0x70}, reading: {source: \"q:a.b\"}}",
		"0/reading/source: ipmi: no conversion: linearization without a formula"},
	{"a reading of another's sensor", "{id: 1, full: {" + foreign + "1}, reading: {source: \"q:a.b\"}}",
		"0/reading: a sensor of another owner than the controller, 0x20 on channel 0"},
	{"a reading on another channel", "{id: 1, full: {channel: 1, " + analog + "1}, reading: {source: \"q:a.b\"}}",
		"0/reading: a sensor of another owner than the controller, 0x20 on channel 0"},
	{"a reading of an event-only record", "{id: 1, eventOnly: {" + discrete + "1}, reading: {value: 1}}",
		"0/reading: a record of no sensor that this build reads"},
	{"a reading of a record that is not read", "{raw: " + squeezed(bcdRecord) + ", reading: {value: 1}}",
		"0/reading: a record of no sensor that this build reads"},
	{"a null", "{id: 1, full: ~}", "null"},
}

func TestIPMIRecords(t *testing.T) {
	for _, c := range sdrCases {
		t.Run(c.name, func(t *testing.T) {
			p, err := platform.Load(tree(map[string]string{bmcSet: ipmiWith("{sdr: [" + c.records + "]}")}), b1)
			if c.said == "" {
				if err != nil || len(p.Sets["bmc"].IPMI.SDR) == 0 {
					t.Fatalf("Load = %v, want the records", err)
				}
				return
			}
			want := "platform: " + bmcSet + " is not valid platform data"
			switch c.said {
			case "a value": // of a type the decoder refuses, which it says nothing more of
			case "null":
				want += ": /ipmi: a null, which would read as left out"
			default:
				want += ": /ipmi/sdr/" + c.said
			}
			if !errors.Is(err, platform.ErrMalformed) || err.Error() != want {
				t.Errorf("Load = %v, want %q", err, want)
			}
		})
	}
	t.Run("a threshold compared and left out", func(t *testing.T) {
		for bit, key := range []string{"lowerNonCritical", "lowerCritical", "lowerNonRecoverable", "upperNonCritical",
			"upperCritical", "upperNonRecoverable"} {
			mask := []string{"assertionMask", "deassertionMask"}[bit/3]
			_, err := platform.Load(tree(map[string]string{bmcSet: ipmiWith(fmt.Sprintf("{sdr: [{id: 1, full: {%s1, %s: %#x}}]}",
				analog, mask, 0x1000<<(bit%3)))}), b1)
			if err == nil || !strings.HasSuffix(err.Error(), ": /ipmi/sdr/0/full/thresholds/"+key+": "+uncompared) {
				t.Errorf("Load = %v, want %s refused", err, key)
			}
		}
	})
	t.Run("the most there may be", func(t *testing.T) {
		list := func(n int) string {
			var b strings.Builder
			for i := range n {
				fmt.Fprintf(&b, "{id: %d, fruLocator: {accessAddress: 0x20, logical: true}}, ", i+1)
			}
			return ipmiWith("{sdr: [" + b.String() + "]}")
		}
		if _, err := platform.Load(tree(map[string]string{bmcSet: list(1024)}), b1); err != nil {
			t.Error(err)
		}
		_, err := platform.Load(tree(map[string]string{bmcSet: list(1025)}), b1)
		if err == nil || !strings.HasSuffix(err.Error(), ": /ipmi/sdr: over 1024 records") {
			t.Errorf("Load = %v, want one record too many refused", err)
		}
	})
}

// The records are given in order, those of fields as they encode and those raw as they are, with what their sensors read.
func TestIPMIRecordsStored(t *testing.T) {
	i := load(t, tree(map[string]string{bmcSet: ipmiWith("{sdr: [{raw: " + squeezed(bcdRecord) + "}, {id: 0x1234, full: {" +
		analog + "7, entity: {id: 3, instance: 1}, idString: Inlet, thresholds: {upperCritical: 90}}, reading: {value: 5}}, " +
		"{raw: " + squeezed(oemRecord) + "}]}")}), b1).Sets["bmc"].IPMI
	got, err := i.Records()
	if err != nil || len(got) != 3 {
		t.Fatalf("Records = %v, %v", got, err)
	}
	full := &records.Full{Factors: records.Factors{M: 1}, Thresholds: records.Thresholds{UpperCritical: 90}}
	full.Owner, full.EventType, full.Number, full.IDString = 0x20, 1, 7, "Inlet"
	full.Entity = records.Entity{ID: 3, Instance: 1}
	encoded, err := records.Encode(0x1234, full)
	if err != nil {
		t.Fatal(err)
	}
	for n, want := range []string{squeezed(bcdRecord), hex.EncodeToString(encoded), squeezed(oemRecord)} {
		if hex.EncodeToString(got[n].Bytes) != want {
			t.Errorf("record %d is % x, want %s", n, got[n].Bytes, want)
		}
	}
	if ids := []uint16{got[0].ID, got[1].ID, got[2].ID}; !slices.Equal(ids, []uint16{2, 0x1234, 1}) {
		t.Errorf("the ids are %x", ids)
	}
	if got[0].Record != nil || got[1].Record == nil || got[1].Reading == nil || *got[1].Reading.Value != 5 {
		t.Errorf("the records are read as %+v", got)
	}
}
