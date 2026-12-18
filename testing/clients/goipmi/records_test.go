// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/bougou/go-ipmi/pkg/types"
	"github.com/sineferro/tyto/internal/ipmi/records"
)

// same compares one thing that both sides say.
func same[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("go-ipmi reads %s as %v, want %v", what, got, want)
	}
}

func parse(t *testing.T, id uint16, r records.Record) *types.SDR {
	t.Helper()
	b, err := records.Encode(id, r)
	if err != nil {
		t.Fatal(err)
	}
	s, err := types.ParseSDR(b, 0xffff)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "the id", s.RecordHeader.RecordID, id)
	same(t, "the version", s.RecordHeader.SDRVersion, 0x51)
	same(t, "the length", int(s.RecordHeader.RecordLength), len(b)-5)
	return s
}

// TestRecords has go-ipmi read records that internal/ipmi/records writes.
func TestRecords(t *testing.T) {
	// Every flag alone, so that no two are swapped.
	for n := range 8 {
		r := &records.Full{Sensor: records.Sensor{
			Key: records.Key{Owner: 0x20, Channel: 3, LUN: 1, Number: 0x5a}, Entity: records.Entity{ID: 7,
				Instance: 0x21, Container: n == 0},
			Initialization: records.Initialization{Settable: n == 7, Scanning: n == 6, Events: n == 5,
				Thresholds: n == 4, Hysteresis: n == 3, SensorType: n == 2, EventsEnabled: n == 1, ScanningEnabled: n == 0},
			Capabilities: records.Capabilities{IgnoreIfAbsent: n == 0, AutoRearm: n == 1, HysteresisSupport: 2,
				ThresholdAccess: 1, EventControl: 3},
			Type: 1, EventType: 1, AssertionMask: 1 << n, DeassertionMask: 0x1000 << (n % 3),
			ReadingMask: 0x0100 << (n % 6),
			Units:       records.Units{Percentage: n == 0, Rate: 3, Relation: 1, Base: 1, Modifier: 0x14},
			Direction:   2, PositiveHysteresis: 2, NegativeHysteresis: 3, OEM: 0x77, IDString: "Inlet Temp"},
			Factors: records.Factors{Format: 2, Linearization: 8, M: -300, B: 257, BExponent: 5, ResultExponent: -3,
				Tolerance: 21, Accuracy: 0x2a9, AccuracyExponent: 1},
			NominalSpecified: n == 0, NormalMaximumSpecified: n == 1, NormalMinimumSpecified: n == 2,
			Nominal: 0x40, NormalMaximum: 0x50, NormalMinimum: 0x30, Maximum: 0x7e, Minimum: 0x82,
			Thresholds: records.Thresholds{UpperNonRecoverable: 1, UpperCritical: 2, UpperNonCritical: 3,
				LowerNonRecoverable: 4, LowerCritical: 5, LowerNonCritical: 6}}
		g := parse(t, 0x1234, r).Full
		same(t, "generator", uint16(g.GeneratorID), 0x3120)
		same(t, "number", uint8(g.SensorNumber), 0x5a)
		same(t, "entity", uint8(g.SensorEntityID), 7)
		same(t, "instance", uint8(g.SensorEntityInstance), 0x21)
		same(t, "container", g.SensorEntityIsLogical, n == 0)
		same(t, "initialization", g.SensorInitialization, types.SensorInitialization{Settable: n == 7, InitScanning: n == 6,
			InitEvents: n == 5, InitThresholds: n == 4, InitHysteresis: n == 3, InitSensorType: n == 2,
			EventGenerationEnabled: n == 1, SensorScanningEnabled: n == 0})
		same(t, "capabilities", g.SensorCapabilities, types.SensorCapabilities{IgnoreSensorIfNoEntity: n == 0,
			AutoRearm:        n == 1,
			HysteresisAccess: 2, ThresholdAccess: 1, EventMessageControl: 3})
		same(t, "types", [2]uint8{uint8(g.SensorType), uint8(g.SensorEventReadingType)}, [2]uint8{1, 1})
		th := g.Mask.Threshold
		same(t, "low-going non-critical event", th.LNC.Low_Assert, n == 0)
		same(t, "upper non-critical high event", th.UNC.High_Assert, n == 7)
		same(t, "upper returned", [3]bool{th.UNC.StatusReturned, th.UCR.StatusReturned, th.UNR.StatusReturned},
			[3]bool{n%3 == 0, n%3 == 1, n%3 == 2})
		same(t, "settable", [6]bool{th.LNC.Settable, th.LCR.Settable, th.LNR.Settable, th.UNC.Settable,
			th.UCR.Settable, th.UNR.Settable},
			[6]bool{n%6 == 0, n%6 == 1, n%6 == 2, n%6 == 3, n%6 == 4, n%6 == 5})
		same(t, "units", g.SensorUnit, types.SensorUnit{AnalogDataFormat: 2, RateUnit: 3, ModifierRelation: 1,
			Percentage: n == 0, BaseUnit: 1, ModifierUnit: 0x14})
		same(t, "linearization", uint8(g.LinearizationFunc), 8)
		same(t, "factors", g.ReadingFactors, types.ReadingFactors{M: -300, Tolerance: 21, B: 257, Accuracy: 0x2a9,
			Accuracy_Exp: 1, R_Exp: -3, B_Exp: 5})
		same(t, "direction", g.SensorDirection, 2)
		same(t, "specified", [3]bool{g.NominalReadingSpecified, g.NormalMaxSpecified, g.NormalMinSpecified},
			[3]bool{n == 0, n == 1, n == 2})
		same(t, "nominal", [5]uint8{g.NominalReadingRaw, g.NormalMaxRaw, g.NormalMinRaw, g.SensorMaxReadingRaw,
			g.SensorMinReadingRaw}, [5]uint8{0x40, 0x50, 0x30, 0x7e, 0x82})
		same(t, "thresholds", [6]uint8{g.UNR_Raw, g.UCR_Raw, g.UNC_Raw, g.LNR_Raw, g.LCR_Raw, g.LNC_Raw}, [6]uint8{1,
			2, 3, 4, 5, 6})
		same(t, "hysteresis", [2]uint8{g.PositiveHysteresisRaw, g.NegativeHysteresisRaw}, [2]uint8{2, 3})
		same(t, "id", string(g.IDStringBytes), "Inlet Temp")

		c := &records.ControllerLocator{Address: 0x20, Channel: 12, SystemPowerNotification: n == 7,
			DevicePowerNotification: n == 6,
			LogsAgentErrors:         n == 3, LogAccessErrors: n == 2, ChassisDevice: n == 7, Bridge: n == 6,
			EventGenerator: n == 5, EventReceiver: n == 4,
			InventoryDevice: n == 3, LogDevice: n == 2, RepositoryDevice: n == 1, SensorDevice: n == 0,
			Entity: records.Entity{ID: 7, Instance: 1}, IDString: "Board Controller"}
		m := parse(t, 1, c).MgmtControllerDeviceLocator
		same0 := string(m.DeviceIDBytes)
		m.DeviceIDBytes = nil
		same(t, "controller id", same0, "Board Controller")
		same(t, "controller", fmt.Sprintf("%+v", *m), fmt.Sprintf("%+v",
			types.SDRMgmtControllerDeviceLocator{DeviceSlaveAddress: 0x20, ChannelNumber: 12,
				ACPISystemPowerStateNotificationRequired: n == 7, ACPIDevicePowerStateNotificationRequired: n == 6,
				ControllerLogsInitializationAgentErrors: n == 3, LogInitializationAgentErrors: n == 2,
				DeviceCap_ChassisDevice: n == 7,
				DeviceCap_Bridge:        n == 6, DeviceCap_IPMBEventGenerator: n == 5, DeviceCap_IPMBEventReceiver: n == 4,
				DeviceCap_FRUInventoryDevice: n == 3,
				DeviceCap_SELDevice:          n == 2, DeviceCap_SDRRepoDevice: n == 1, DeviceCap_SensorDevice: n == 0,
				EntityID: 7, EntityInstance: 1, DeviceIDTypeLength: 0xd0}))
	}
	k := &records.Compact{Sensor: records.Sensor{Key: records.Key{Owner: 0x41, LUN: 3, Number: 0x80},
		Entity: records.Entity{ID: 0x1d, Instance: 0x60},
		Type:   8, EventType: 0x6f, AssertionMask: 0x410f, DeassertionMask: 0x4002, ReadingMask: 0x4103,
		Units:     records.Units{Rate: 6, Relation: 2, Base: 0x12, Modifier: 0x13},
		Direction: 1, PositiveHysteresis: 4, NegativeHysteresis: 5, IDString: "PSU"}, FRULUN: 2,
		Sharing: records.Sharing{ModifierType: 1, Count: 3, EntityIncrements: true, ModifierOffset: 26}}
	g := parse(t, 2, k).Compact
	same(t, "compact generator", uint16(g.GeneratorID), 0x0b41)
	same(t, "compact units", g.SensorUnit, types.SensorUnit{AnalogDataFormat: 3, RateUnit: 6, ModifierRelation: 2,
		BaseUnit: 0x12, ModifierUnit: 0x13})
	same(t, "compact sharing", fmt.Sprint(g.SensorDirection, g.IDStringInstanceModifierType, g.ShareCount,
		g.EntityInstanceSharing, g.IDStringInstanceModifierOffset), "1 1 3 true 26")
	same(t, "compact hysteresis", [2]uint8{g.PositiveHysteresisRaw, g.NegativeHysteresisRaw}, [2]uint8{4, 5})
	same(t, "compact id", string(g.IDStringBytes), "PSU")
	e := parse(t, 3, &records.EventOnly{Key: records.Key{Owner: 0x21, Channel: 7, LUN: 2, Number: 1}, FRULUN: 1,
		Entity: records.Entity{ID: 0x22, Instance: 5},
		Type:   0x0f, EventType: 0x6f, Direction: 2, Sharing: records.Sharing{Count: 1, ModifierOffset: 5}, OEM: 0x99}).EventOnly
	same(t, "event-only", fmt.Sprint(uint16(e.GeneratorID), uint8(e.SensorNumber), uint8(e.SensorEntityID),
		uint8(e.SensorEntityInstance), uint8(e.SensorType), uint8(e.SensorEventReadingType),
		e.SensorDirection, e.ShareCount, e.IDStringInstanceModifierOffset, e.OEM, len(e.IDStringBytes)),
		"30241 1 34 5 15 111 2 1 5 153 0")
	d := parse(t, 4, &records.FRULocator{AccessAddress: 0x20, Device: 3, Logical: true, LUN: 2, Bus: 5, Channel: 9,
		DeviceType: 0x10, DeviceTypeModifier: 1,
		Entity: records.Entity{ID: 10, Instance: 0x61}, IDString: "Fan \u00e9"}).FRUDeviceLocator
	same(t, "FRU locator", fmt.Sprint(d.DeviceAccessAddress, d.FRUDeviceID_SlaveAddress, d.IsLogicalFRUDevice,
		d.AccessLUN, d.PrivateBusID, d.ChannelNumber,
		uint8(d.DeviceType), d.DeviceTypeModifier, d.FRUEntityID, d.FRUEntityInstance), "32 3 true 2 5 9 16 1 10 97")
	same(t, "FRU locator id", string(d.DeviceIDBytes), "Fan \xe9")
}

func TestReadings(t *testing.T) {
	for format := range uint8(3) {
		for l := range uint8(12) {
			for _, f := range []records.Factors{{M: 1}, {M: -300, B: 257, BExponent: 2, ResultExponent: -3}, {M: 511,
				B: -512, BExponent: -8, ResultExponent: -8},
				{M: 7, B: 100, BExponent: 1, ResultExponent: -1}} {
				f.Format, f.Linearization = format, l
				for raw := range 256 {
					want := types.ConvertReading(uint8(raw), types.SensorAnalogUnitFormat(format),
						types.ReadingFactors{M: f.M, B: f.B, B_Exp: f.BExponent, R_Exp: f.ResultExponent},
						types.LinearizationFunc(l))
					got, err := f.Reading(uint8(raw))
					if finite := !math.IsNaN(want) && !math.IsInf(want,
						0); finite != (err == nil) || finite && math.Abs(got-want) > 1e-11*math.Abs(want) {
						t.Errorf("%+v raw %#x: go-ipmi %v, %v %v", f, raw, want, got, err)
					}
				}
			}
		}
	}
}

func TestFRU(t *testing.T) {
	made := time.Date(2024, 5, 17, 13, 45, 0, 0, time.UTC)
	f := records.FRU{
		Chassis: &records.Chassis{Type: 0x17, PartNumber: "ch-100", SerialNumber: "C0001", Custom: []string{"rack A"}},
		Board: &records.Board{Manufactured: made, Manufacturer: "Example", ProductName: "Main board", SerialNumber: "B0002",
			PartNumber: "bd-200", FileID: "b.1",
			Custom: []string{"first", "second"}},
		Product: &records.Product{Language: 25, Manufacturer: "Example", Name: "Caf\u00e9 node", PartNumber: "pr-300",
			Version: "r2", SerialNumber: "P0003", AssetTag: "tag 9", FileID: "f.1"},
		MultiRecords: []records.MultiRecord{{Type: 0xc0, Data: []byte{1, 2, 3}}, {Type: 0xd1}}}
	b, err := records.EncodeFRU(f)
	if err != nil {
		t.Fatal(err)
	}
	g, err := types.ParseFRU(b)
	if err != nil {
		t.Fatal(err)
	}
	s := func(fields ...any) string { return fmt.Sprintf("%s", fields) }
	c := g.ChassisInfoArea
	same(t, "chassis", s(c.PartNumber, c.SerialNumber, c.Custom[0].Data), "[ch-100 C0001 rack A]")
	same(t, "chassis type", uint8(c.ChassisType), 0x17)
	p := g.BoardInfoArea
	same(t, "board", s(p.Manufacturer, p.ProductName, p.SerialNumber, p.PartNumber, p.FRUFileID, p.Custom[0].Data,
		p.Custom[1].Data), "[Example Main board B0002 bd-200 b.1 first second]")
	same(t, "date", p.MfgDateTime.Equal(made), true)
	q := g.ProductInfoArea
	same(t, "product", s(q.Manufacturer, q.Name, q.PartModel, q.Version, q.SerialNumber, q.AssetTag, q.FRUFileID),
		"[Example Caf\xe9 node pr-300 r2 P0003 tag 9 f.1]")
	same(t, "multi", fmt.Sprint(len(g.MultiRecords), g.MultiRecords[0].RecordData,
		uint8(g.MultiRecords[1].RecordType), g.MultiRecords[1].EndOfList), "2 [1 2 3] 209 true")

	if again, err := types.PackFRUInventory(g); err != nil || string(again) != string(b) {
		t.Errorf("go-ipmi writes it as %x, %v, want %x", again, err, b)
	}
}
