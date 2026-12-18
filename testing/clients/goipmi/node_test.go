// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/bougou/go-ipmi/pkg/client"
	"github.com/bougou/go-ipmi/pkg/command/app"
	"github.com/bougou/go-ipmi/pkg/command/chassis"
	"github.com/bougou/go-ipmi/pkg/command/transport"
	"github.com/bougou/go-ipmi/pkg/types"
)

// TestNode has go-ipmi's own client log in once to a node that the tests of testing/clients serve, at GOIPMI_NODE as the
// user GOIPMI_USER of the password GOIPMI_PASSWORD, an administrator. GOIPMI_ADMIN is the address of the node's operator, who
// is the host at its console.
func TestNode(t *testing.T) {
	text, served := os.LookupEnv("GOIPMI_NODE")
	if !served {
		t.Skip("no node is served")
	}
	at, err := netip.ParseAddrPort(text)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.NewClient(at.Addr().String(), int(at.Port()), os.Getenv("GOIPMI_USER"), os.Getenv("GOIPMI_PASSWORD"))
	if err != nil {
		t.Fatal(err)
	}
	c = c.WithCipherSuiteID(17).WithTimeout(10 * time.Second).WithRetry(0)
	if err := c.Connect20(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s, err := c.GetCurrentSessionInfo(t.Context()); err != nil || s.CurrentActiveSessions != 1 ||
		s.OperatingPrivilegeLevel != types.PrivilegeLevelAdministrator {
		t.Errorf("Get Session Info: %+v, %v", s, err)
	}
	walkSensors(t, c)
	walkDevices(t, c)
	walkChassis(t, c)
	walkTable(t, c)
	walkLAN(t, c)
	walkSEL(t, c)
	walkSerial(t, c)
	// Which ends the session, so that nothing is left to close.
	if err := c.ColdReset(t.Context()); err != nil {
		t.Errorf("Cold Reset: %v", err)
	}
}

// operate has the node's operator do act, and gives the answer.
func operate(t *testing.T, act string, body map[string]string) []byte {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		"http://"+os.Getenv("GOIPMI_ADMIN")+"/admin/v1/machine/"+act, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv("TYTO_ADMIN_TOKEN"))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode/100 != 2 {
		t.Fatalf("%s = %d, %v", act, resp.StatusCode, err)
	}
	return got
}

// answering is a user at a console, who types reply once the host has written prompt.
type answering struct {
	prompt, reply string
	seen          []byte
	types         *io.PipeWriter
}

func (a *answering) Write(b []byte) (int, error) {
	if a.seen = append(a.seen, b...); string(a.seen) == a.prompt {
		go func() {
			_, _ = io.WriteString(a.types, a.reply)
			a.types.Close()
		}()
	}
	return len(b), nil
}

// walkSerial reads and sets how serial over LAN is served, and has the host and a user at its console write to each other, with
// the client's own commands and its own stream.
func walkSerial(t *testing.T, c *client.Client) {
	t.Helper()
	const channel, id = 1, 2
	ctx := t.Context()
	if s, err := c.GetChannelPayloadSupport(ctx, channel); err != nil || !s.PayloadTypeIPMI || !s.PayloadTypeSOL ||
		s.PayloadTypeOEM {
		t.Errorf("Get Channel Payload Support: %+v, %v", s, err)
	}
	if v, err := c.GetChannelPayloadVersion(ctx, channel, types.PayloadTypeSOL); err != nil || v.MajorVersion != 1 ||
		v.MinorVersion != 0 {
		t.Errorf("Get Channel Payload Version: %+v, %v", v, err)
	}
	if a, err := c.GetUserPayloadAccess(ctx, channel, id); err != nil || !a.PayloadTypeSOL {
		t.Errorf("Get User Payload Access: %+v, %v", a, err)
	}
	if err := c.SetSOLConfigParamFor(ctx, channel, &types.SOLConfigParam_Character{AccumulateInterval5Millis: 2,
		SendThreshold: 64}); err != nil {
		t.Errorf("Set SOL Configuration Parameters: %v", err)
	}
	p, err := c.GetSOLConfigParams(ctx, channel)
	if err != nil || !p.SOLEnable.EnableSOLPayload || !p.SOLAuthentication.ForceEncryption ||
		p.SOLAuthentication.PrivilegeLevel != uint8(types.PrivilegeLevelUser) || p.Character.AccumulateInterval5Millis != 2 ||
		p.Character.SendThreshold != 64 || p.SOLRetry.RetryCount != 7 || p.NonVolatileBitRate.BitRate != 10 {
		t.Errorf("Get SOL Configuration Parameters: %v, %v", p, err)
	}
	active := func(want bool) {
		t.Helper()
		s, err := c.GetPayloadActivationStatus(ctx, types.PayloadTypeSOL)
		if err != nil || s.Instance01Activated != want {
			t.Errorf("Get Payload Activation Status: %+v, %v, want it active: %v", s, err, want)
		}
	}
	active(false)
	in, typed := io.Pipe()
	out := &answering{prompt: "login: ", reply: "root\r", types: typed}
	err = c.SOLActivate(ctx, in, out, &client.SOLActivateOptions{
		OnActivated: func(_ uint8, _ io.Reader, _ io.Writer, res *transport.ActivatePayloadResponse) {
			if res.TestModeEnabled || res.InboundPayloadSize != 255 || res.OutboundPayloadSize != 255 ||
				res.PayloadVLANID != 0xffff {
				t.Errorf("Activate Payload: %+v", res)
			}
			active(true)
			operate(t, "console-write", map[string]string{"computer": "host", "text": out.prompt})
		},
		OnDeactivated: func(uint8, io.Reader, io.Writer, *transport.ActivatePayloadResponse) {},
	})
	if err != nil || string(out.seen) != out.prompt {
		t.Errorf("the console shows %d characters, %v, want the %d of the host", len(out.seen), err, len(out.prompt))
	}
	active(false)
	var read struct{ Text string }
	if err := json.Unmarshal(operate(t, "console", map[string]string{"computer": "host"}), &read); err != nil ||
		read.Text != out.reply {
		t.Errorf("the host reads %d characters, %v, want the %d typed", len(read.Text), err, len(out.reply))
	}
}

// walkSensors finds the records that the node is served with, and reads their sensors, with the client's own commands.
func walkSensors(t *testing.T, c *client.Client) {
	t.Helper()
	ctx := t.Context()
	if i, err := c.GetSDRRepoInfo(ctx); err != nil || i.RecordCount != 5 || !i.SDROperationSupport.SupportReserveSDRRepo {
		t.Errorf("Get SDR Repository Info: %+v, %v", i, err)
	}
	list, err := c.GetSDRs(ctx)
	if err != nil || len(list) != 5 {
		t.Fatalf("the records are %v, %v, want 5", list, err)
	}
	if full, compact := list[0].Full, list[1].Compact; full == nil || string(full.IDStringBytes) != "Board Temp" ||
		compact == nil || string(compact.IDStringBytes) != "Host Power" {
		t.Errorf("the sensors' records are %+v and %+v", full, compact)
	}
	if fru, controller := list[3].FRUDeviceLocator, list[4].MgmtControllerDeviceLocator; fru == nil ||
		string(fru.DeviceIDBytes) != "Board" || controller == nil || string(controller.DeviceIDBytes) != "Controller" {
		t.Errorf("the locators' records are %+v and %+v", fru, controller)
	}
	sensors, err := c.GetSensors(ctx)
	if err != nil || len(sensors) != 3 {
		t.Fatalf("the sensors are %v, %v, want 3", sensors, err)
	}
	if s := sensors[0]; s.Value != 50 || s.Threshold.UNC != 45 || s.Threshold.UCR != 55 || s.Threshold.PositiveHysteresisRaw != 4 ||
		s.Threshold.ThresholdStatus != types.SensorThresholdStatus_UNC || !s.ReadingAvailable {
		t.Errorf("the temperature is %+v", s)
	}
	if s := sensors[1]; !s.Discrete.ActiveStates.State_0 || s.Discrete.ActiveStates.State_6 || !s.ReadingAvailable {
		t.Errorf("the host's power is %+v", s)
	}
	if sensors[2].ReadingAvailable {
		t.Errorf("the sensor of no reading is %+v", sensors[2])
	}
}

// walkDevices finds the FRU inventory devices that the node is served with, by what the controller says it has and by their
// locators, and reads each, with the client's own commands.
func walkDevices(t *testing.T, c *client.Client) {
	t.Helper()
	list, err := c.GetFRUs(t.Context())
	if err != nil || len(list) != 2 {
		t.Fatalf("the devices are %v, %v, want 2", list, err)
	}
	if p := list[0].ProductInfoArea; p == nil || string(p.Name) != "Node" || string(p.Version) != "System" || len(p.Custom) != 1 ||
		p.Custom[0].String() != "On" {
		t.Errorf("the controller's own product is %+v", p)
	}
	if list[1].DeviceName != "Board" {
		t.Errorf("the device of the locator is %q", list[1].DeviceName)
	}
	if a := list[1].ChassisInfoArea; a == nil || a.ChassisType != 0x17 || string(a.SerialNumber) != "CHS-0001" {
		t.Errorf("its chassis is %+v", a)
	}
	if b := list[1].BoardInfoArea; b == nil || string(b.Manufacturer) != "Synthetic" || string(b.ProductName) != "Board" ||
		string(b.SerialNumber) != "BRD-0001" || string(b.PartNumber) != "BRD-200" ||
		!b.MfgDateTime.Equal(time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)) {
		t.Errorf("its board is %+v", b)
	}
	if m := list[1].MultiRecords; len(m) != 1 || m[0].RecordType != 0xc0 || !bytes.Equal(m[0].RecordData, []byte{1, 2, 3}) {
		t.Errorf("its records are %+v", m)
	}
	if none, err := c.GetFRU(t.Context(), 2, "none"); err != nil || !none.DeviceNotPresent {
		t.Errorf("a device there is none of: %+v, %v, want it not present", none, err)
	}
}

// walkChassis reads the device, the watchdog and the chassis, and controls the chassis, with the client's own commands.
func walkChassis(t *testing.T, c *client.Client) {
	t.Helper()
	ctx := t.Context()
	if d, err := c.GetDeviceID(ctx); err != nil || d.MajorIPMIVersion != 2 || d.MinorIPMIVersion != 0 ||
		!d.AdditionalDeviceSupport.SupportChassis {
		t.Errorf("Get Device ID: %+v, %v", d, err)
	}
	if w, err := c.GetWatchdogTimer(ctx); err != nil || w.TimerIsStarted || w.PresentCountdown != 0 {
		t.Errorf("Get Watchdog Timer: %+v, %v", w, err)
	}
	flags := types.BootOptionParam_BootFlags{BootFlagsValid: true, BIOSBootType: types.BIOSBootTypeEFI,
		BootDeviceSelector: types.BootDeviceSelectorForcePXE}
	if err := c.SetBootParamBootFlags(ctx, &flags); err != nil {
		t.Errorf("Set System Boot Options: %v", err)
	}
	var got types.BootOptionParam_BootFlags
	if err := c.GetSystemBootOptionsParamFor(ctx, &got); err != nil || got != flags {
		t.Errorf("Get System Boot Options: %+v, %v, want %+v", got, err, flags)
	}
	for _, set := range []struct {
		interval uint8
		force    bool
		want     chassis.ChassisIdentifyState
	}{{200, false, chassis.ChassisIdentifyStateTemporaryOn}, {0, true, chassis.ChassisIdentifyStateIndefiniteOn},
		{0, false, chassis.ChassisIdentifyStateOff}} {
		if _, err := c.ChassisIdentify(ctx, set.interval, set.force); err != nil {
			t.Errorf("Chassis Identify: %v", err)
		}
		if s, err := c.GetChassisStatus(ctx); err != nil || !s.PowerIsOn || !s.ChassisIdentifySupported ||
			s.ChassisIdentifyState != set.want || s.LastPowerOnByCommand {
			t.Errorf("Get Chassis Status: %+v, %v, want the identify state %d", s, err, set.want)
		}
	}
	if _, err := c.ChassisControl(ctx, chassis.ChassisControlPowerCycle); err != nil {
		t.Errorf("Chassis Control: %v", err)
	}
	if s, err := c.GetChassisStatus(ctx); err != nil || !s.PowerIsOn || !s.LastPowerOnByCommand {
		t.Errorf("Get Chassis Status after a power cycle: %+v, %v", s, err)
	}
}

// walkTable makes an account, reads it back and deletes it, and sets the channel's limit, with the client's own commands.
func walkTable(t *testing.T, c *client.Client) {
	t.Helper()
	const channel, id, name, password = 1, 3, "walked", "walked-pw-01"
	ctx := t.Context()
	if i, err := c.GetChannelInfo(ctx, channel); err != nil || i.ActualChannelNumber != channel || i.ActiveSessionCount != 1 {
		t.Errorf("Get Channel Info: %+v, %v", i, err)
	}
	step := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err := c.SetUsername(ctx, id, name)
	step("Set User Name", err)
	_, err = c.SetUserPassword(ctx, id, password, true)
	step("Set User Password", err)
	_, err = c.SetUserAccess(ctx, &app.SetUserAccessRequest{EnableChanging: true, EnableIPMIMessaging: true,
		ChannelNumber: channel, UserID: id, MaxPrivLevel: uint8(types.PrivilegeLevelOperator)})
	step("Set User Access", err)
	step("enabling the user", c.EnableUser(ctx, id))
	_, err = c.TestUserPassword(ctx, id, password, true)
	step("a test of the password", err)
	if _, err := c.TestUserPassword(ctx, id, "another-pw-01", true); err == nil {
		t.Error("a test of another password succeeds")
	}
	if n, err := c.GetUsername(ctx, id); err != nil || n.Username != name {
		t.Errorf("Get User Name: %+v, %v", n, err)
	}
	if a, err := c.GetUserAccess(ctx, channel, id); err != nil || a.EnabledUserIDsCount != 2 || !a.IPMIMessagingEnabled ||
		a.MaxPrivLevel != types.PrivilegeLevelOperator {
		t.Errorf("Get User Access: %+v, %v", a, err)
	}
	_, err = c.SetUsername(ctx, id, "")
	step("deleting the user", err)
	if n, err := c.GetUsername(ctx, id); err != nil || n.Username != "" {
		t.Errorf("Get User Name of the deleted user: %+v, %v", n, err)
	}

	kept := uint8(types.ChannelAccessOption_NonVolatile)
	_, err = c.SetChannelAccess(ctx, &app.SetChannelAccessRequest{ChannelNumber: channel, PrivilegeOption: kept,
		MaxPrivilegeLevel: uint8(types.PrivilegeLevelOperator)})
	step("Set Channel Access", err)
	for option, want := range map[types.ChannelAccessOption]types.PrivilegeLevel{
		types.ChannelAccessOption_NonVolatile: types.PrivilegeLevelOperator,
		types.ChannelAccessOption_Volatile:    types.PrivilegeLevelAdministrator,
	} {
		if a, err := c.GetChannelAccess(ctx, channel, option); err != nil || a.MaxPrivilegeLevel != want {
			t.Errorf("Get Channel Access of the setting %d: %+v, %v", option, a, err)
		}
	}
}

// walkLAN reads the whole of the LAN configuration, which the node is served with the address of, sets that address and reads it
// again, with the client's own commands.
func walkLAN(t *testing.T, c *client.Client) {
	t.Helper()
	const channel = 1
	ctx := t.Context()
	p, err := c.GetLanConfigParams(ctx, channel)
	if err != nil {
		t.Fatalf("Get LAN Configuration Parameters: %v", err)
	}
	if got := p.IP.IP.String(); got != "192.0.2.10" || p.VLANID.ID != 42 || !p.VLANID.Enabled ||
		p.MAC.MAC.String() != "02:00:5e:00:00:11" || p.IPSource.Source != types.IPAddressSourceStatic ||
		p.CommunityString.CommunityString.String() != "public" || !p.ARPControl.ARPResponseEnabled {
		t.Errorf("the LAN configuration is %+v", p.ToLanConfig())
	}
	if ids := p.CipherSuitesID.IDs; p.CipherSuitesSupport.Count != 2 || ids[0] != types.CipherSuiteID3 ||
		ids[1] != types.CipherSuiteID17 {
		t.Errorf("the suites are %v of %d, want 3 and 17", ids, p.CipherSuitesSupport.Count)
	}
	if b := p.BadPasswordThreshold; b.Threshold != 3 || b.AttemptCountResetIntervalSec != 30 {
		t.Errorf("the threshold of bad passwords is %+v", b)
	}
	begin := types.LanConfigParam_SetInProgress{Value: types.SetInProgress_SetInProgress}
	address := types.LanConfigParam_IP{IP: net.IPv4(198, 51, 100, 20).To4()}
	end := types.LanConfigParam_SetInProgress{Value: types.SetInProgress_SetComplete}
	for _, set := range []types.LanConfigParameter{&begin, &address, &end} {
		if err := c.SetLanConfigParamFor(ctx, channel, set); err != nil {
			t.Errorf("Set LAN Configuration Parameters of %T: %v", set, err)
		}
	}
	var got types.LanConfigParam_IP
	if err := c.GetLanConfigParamFor(ctx, channel, &got); err != nil || !got.IP.Equal(address.IP) {
		t.Errorf("the address reads back as %v, %v", got.IP, err)
	}
	mask := types.LanConfigParam_SubnetMask{SubnetMask: net.IPv4(255, 0, 0, 0).To4()}
	if err := c.SetLanConfigParamFor(ctx, channel, &mask); err == nil {
		t.Error("the mask, which is not settable, is set")
	}
}

// walkSEL adds to the event log, reads it, sets its clock and clears it, with the client's own commands.
func walkSEL(t *testing.T, c *client.Client) {
	t.Helper()
	ctx := t.Context()
	if d, err := c.GetDeviceID(ctx); err != nil || !d.AdditionalDeviceSupport.SupportSEL {
		t.Errorf("Get Device ID: %+v, %v, want an event log", d, err)
	}
	later := time.Now().Add(1000 * time.Hour)
	if _, err := c.SetSELTime(ctx, later); err != nil {
		t.Errorf("Set SEL Time: %v", err)
	}
	near := func(at time.Time) bool { return at.Sub(later).Abs() < time.Minute }
	if now, err := c.GetSELTime(ctx); err != nil || !near(now.Time) {
		t.Errorf("Get SEL Time: %v, %v, want %v", now, err, later)
	}
	fan := types.SEL{RecordType: 2, Standard: &types.SELStandard{GeneratorID: 0x0020, EvMRev: 4,
		SensorType: types.SensorTypeFan, SensorNumber: 0x31, EventDir: types.EventDirDeassertion, EventReadingType: 1,
		EventData: types.EventData{EventData1: 0x52, EventData2: 10, EventData3: 11}}}
	oem := types.SEL{RecordID: 7, RecordType: 0xe5, OEMNonTimestamped: &types.SELOEMNonTimestamped{OEM: [13]byte{1, 2, 3}}}
	if added, err := c.AddSELEntry(ctx, &fan); err != nil || added.RecordID != 1 {
		t.Errorf("Add SEL Entry: %+v, %v, want the id 1", added, err)
	}
	if added, err := c.AddSELEntry(ctx, &oem); err != nil || added.RecordID != oem.RecordID {
		t.Errorf("Add SEL Entry of a record of an OEM's, which is dropped: %+v, %v", added, err)
	}
	if i, err := c.GetSELInfo(ctx); err != nil || i.SELVersion != 0x51 || i.Entries != 1 || i.FreeBytes != 0xffff ||
		!near(i.RecentAdditionTime) || !i.OperationSupport.ReserveSEL || i.OperationSupport.Overflow {
		t.Errorf("Get SEL Info: %+v, %v", i, err)
	}
	list, err := c.GetSELEntries(ctx, 0)
	if err != nil || len(list) != 1 || list[0].Standard == nil {
		t.Fatalf("the records are %+v, %v", list, err)
	}
	got := *list[0].Standard
	if !near(got.Timestamp) {
		t.Errorf("the event is dated %v, want %v", got.Timestamp, later)
	}
	if got.Timestamp = (time.Time{}); got != *fan.Standard {
		t.Errorf("the record is %+v, want the one added", got)
	}
	reserved, err := c.ReserveSEL(ctx)
	if err != nil {
		t.Fatalf("Reserve SEL: %v", err)
	}
	if _, err := c.ClearSEL(ctx, reserved.ReservationID); err != nil {
		t.Errorf("Clear SEL: %v", err)
	}
	if list, err := c.GetSELEntries(ctx, 0); err != nil || len(list) != 1 || list[0].RecordID != 2 || list[0].Standard == nil ||
		list[0].Standard.SensorType != types.SensorTypeEventLoggingDisabled {
		t.Errorf("after a clear the records are %+v, %v, want what the log states for one", list, err)
	}
}
