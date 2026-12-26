// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/quantity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/ingest/generate"
)

func TestStatedIdentity(t *testing.T) {
	const (
		first, second = "/redfish/v1/Systems/1/EthernetInterfaces/P1", "/redfish/v1/Chassis/1/NetworkAdapters/N1"
		mac, other    = "02:00:5E:00:20:01", "02:00:5E:00:20:02"
	)
	served := func(at1, at2 string) []quantity.Resource {
		return resources(map[string]string{
			first:  `{"@odata.type":"#EthernetInterface.v1_12_4.EthernetInterface","MACAddress":` + at1 + `,"Name":"port"}`,
			second: `{"@odata.type":"#NetworkAdapter.v1_12_0.NetworkAdapter","PartNumber":"N-100","Name":"` + at2 + `"}`}, nil)
	}
	rows := []platform.StatedRow{stated(first+"#/MACAddress", "q:card1.mac.P1"), stated(second+"#/Name", "q:card1.mac.P1"),
		stated(second+"#/PartNumber", "q:card1.part-number"), stated(first+"#/Name", "q:card1.other")}
	t.Run("the state holds what names a part, once for all its places, and no other text of a row", func(t *testing.T) {
		b, err := generate.Generate(served(`"`+mac+`"`, mac), rows, nums)
		want := map[statekey.Key]string{statekey.MAC("card1", "P1"): mac, statekey.PartNumber("card1"): "N-100"}
		if err != nil || !maps.Equal(b.State, want) {
			t.Errorf("Generate = %v, %v; want %v", b.State, err, want)
		}
	})
	t.Run("one number in two notations is one, held as the first place has it", func(t *testing.T) {
		for key, two := range map[statekey.Key][2]string{
			statekey.MAC("card1", "P1"):   {"02-00-5e-00-20-01", mac},
			statekey.GUID("card1", "P1"):  {"0x02005E0300002001", "0200:5e03:0000:2001"},
			statekey.UUID("card1"):        {"2B0C7A51-6D3E-4F82-9A17-C45E08D1F36B", "{2b0c7a516d3e4f829a17c45e08d1f36b}"},
			statekey.MAC("card1", "both"): {"02:00:5e:00:20:0A", "02:00:5E:00:20:0a"},
		} {
			rows := []platform.StatedRow{stated(first+"#/MACAddress", key.String()), stated(second+"#/Name", key.String())}
			b, err := generate.Generate(served(`"`+two[1]+`"`, two[0]), rows, nums)
			if err != nil || b.State[key] != two[0] {
				t.Errorf("%s = %q, %v; want %q", key, b.State[key], err, two[0])
			}
		}
	})
	t.Run("a serial number and a part number are their texts", func(t *testing.T) {
		for _, key := range []string{"q:card1.serial", "q:card1.part-number"} {
			rows := []platform.StatedRow{stated(first+"#/MACAddress", key), stated(second+"#/Name", key)}
			_, err := generate.Generate(served(`"`+mac+`"`, strings.ToLower(mac)), rows, nums)
			if !errors.Is(err, quantity.ErrQuantity) {
				t.Errorf("%s of two texts: %v, want %v", key, err, quantity.ErrQuantity)
			}
		}
	})
	t.Run("blanks at the ends of a serial number and a part number are none of them", func(t *testing.T) {
		const number = "SN-0001"
		for _, texts := range [][2]string{{number, number + "     "}, {number + "     ", number}, {" " + number, number + " "}} {
			numbers := fmt.Sprintf(`"SerialNumber":%q,"PartNumber":%[1]q}`, texts[0])
			others := fmt.Sprintf(`"SerialNumber":%q,"PartNumber":%[1]q}`, texts[1])
			rs := resources(map[string]string{first: `{"@odata.type":"#Processor.v1_20_0.Processor",` + numbers,
				second: `{"@odata.type":"#NetworkAdapter.v1_12_0.NetworkAdapter",` + others}, nil)
			b, err := generate.Generate(rs, []platform.StatedRow{
				stated(first+"#/SerialNumber", "q:card1.serial"), stated(second+"#/SerialNumber", "q:card1.serial"),
				stated(first+"#/PartNumber", "q:card1.part-number"), stated(second+"#/PartNumber", "q:card1.part-number")}, nums)
			want := map[statekey.Key]string{statekey.Serial("card1"): number, statekey.PartNumber("card1"): number}
			if err != nil || !maps.Equal(b.State, want) {
				t.Errorf("Generate of %q = %q, %v; want %q", texts, b.State, err, want)
			}
		}
	})
	t.Run("a null is nothing to hold", func(t *testing.T) {
		b, err := generate.Generate(served("null", mac), rows[:1], nums)
		if err != nil || len(b.State) != 0 {
			t.Errorf("Generate = %v, %v", b.State, err)
		}
	})
	t.Run("two places of a name with two texts are refused, quoting neither", func(t *testing.T) {
		_, err := generate.Generate(served(`"`+mac+`"`, other), rows, nums)
		if !errors.Is(err, quantity.ErrQuantity) || strings.Contains(err.Error(), "5E") {
			t.Errorf("Generate = %v, want %v", err, quantity.ErrQuantity)
		}
	})
}
