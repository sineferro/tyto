// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

// The rig of nodetest for IPMI, as this package's.
const (
	countedOEM       = nodetest.CountedOEM
	getChannelAccess = nodetest.GetChannelAccess
	getLAN           = nodetest.GetLAN
	getUserName      = nodetest.GetUserName
	rackCommand      = nodetest.RackCommand
	readInventory    = nodetest.ReadInventory
	sessionInfo      = nodetest.SessionInfo
	sessionLevel     = nodetest.SessionLevel
	setChannelAccess = nodetest.SetChannelAccess
	setSerial        = nodetest.SetSerial
	setUserName      = nodetest.SetUserName
	storageFn        = nodetest.StorageFn
)

var (
	cardPulled        = nodetest.CardPulled
	cardReseated      = nodetest.CardReseated
	cipherSuite       = nodetest.CipherSuite
	faultsCleared     = nodetest.FaultsCleared
	hostWrites        = nodetest.HostWrites
	ipmiDialled       = nodetest.IPMIDialled
	ipmiOperator      = nodetest.IPMIOperator
	ipmiSet           = nodetest.IPMISet
	loopbacks4        = nodetest.Loopbacks4
	managerTime       = nodetest.ManagerTime
	nameRequest       = nodetest.NameRequest
	nowOf             = nodetest.NowOf
	rakpRefused       = nodetest.RAKPRefused
	resetAs           = nodetest.ResetAs
	setsNTP           = nodetest.SetsNTP
	shownEntries      = nodetest.ShownEntries
	shownText         = nodetest.ShownText
	tokenStatus       = nodetest.TokenStatus
	wantDate          = nodetest.WantDate
	wantFaultsApplied = nodetest.WantFaultsApplied
	wantIPMI          = nodetest.WantIPMI
	wantReached       = nodetest.WantReached
	wantShown         = nodetest.WantShown
	wantStamp         = nodetest.WantStamp
	withPassword      = nodetest.WithPassword
)

type shownEntry = nodetest.ShownEntry

// Commands of the storage function.
const (
	getLogEntry = 0x43
	addLogEntry = 0x44
)

// The device and chassis commands, and the controls of Chassis Control.
const (
	getDeviceID = 0x01
	coldReset   = 0x02
	warmReset   = 0x03
	getWatchdog = 0x25

	chassisStatus   = 0x01
	chassisControl  = 0x02
	chassisIdentify = 0x04

	chassisDown       = 0
	chassisUp         = 1
	chassisCycle      = 2
	resetsChassis     = 3
	chassisDiagnostic = 4
	chassisSoft       = 5
)

// What the first byte of boot flags says.
const (
	onceUEFI  = 0xa0
	always    = 0xc0 // and legacy
	bootSpent = 0x20 // UEFI, and no longer valid
)

// The boot commands, their parameters, and the completion codes of their own.
const (
	setBootOptions = 0x08
	getBootOptions = 0x09

	bootProgress    = 0
	bootClearing    = 3
	bootAcknowledge = 4
	bootFlags       = 5

	unserved = 0x80

	bootSet      = "platforms/boot/controllers/bmc/L1.yaml"
	bootHardware = "platforms/boot/hardware.yaml"
)

// The user and channel commands.
const (
	setUserAccess   = 0x43
	getUserAccess   = 0x44
	setUserPassword = 0x47
)

// The second byte of boot flags, by the device they select.
const (
	toNone = 0x00
	toPXE  = 0x04
	toDisk = 0x08
	toBIOS = 0x18
)

// lan is a console of the IPMI that a node serves, with the checks of these tests.
type lan struct{ *nodetest.LAN }

func lanOf(t *testing.T, r *replay) *lan { t.Helper(); return &lan{nodetest.LANOf(t, r.n)} }

func lanOn(t *testing.T, conn net.Conn) *lan { t.Helper(); return &lan{nodetest.LANOn(t, conn)} }

func patientOf(t *testing.T, r *replay) *nodetest.Patient {
	t.Helper()
	return nodetest.PatientOn(t, ipmiDialled(t, r.n))
}

// adds is an Add SEL Entry of a record in hex, with the code wanted, and gives the id.
func (l *lan) adds(what string, s *ipmiclient.Session, code uint8, record string) uint16 {
	l.T.Helper()
	b, err := hex.DecodeString(record)
	testkit.Must(l.T, err)
	id := l.Answers(what, s, code, storageFn, addLogEntry, b...)
	if code != 0 {
		return 0
	}
	return binary.LittleEndian.Uint16(id)
}

// chassis is runs of a Chassis command.
func (l *lan) chassis(what string, s *ipmiclient.Session, code, command uint8, data ...byte) []byte {
	l.T.Helper()
	return l.Answers(what, s, code, ipmitable.NetFnChassis, command, data...)
}

// clears is a Clear SEL under a reservation, with the code wanted.
func (l *lan) clears(what string, s *ipmiclient.Session, code uint8, reservation []byte) {
	l.T.Helper()
	l.Answers(what, s, code, storageFn, clearEntries, append(bytes.Clone(reservation), 'C', 'L', 'R', 0xaa)...)
}

// enrols makes an enabled operator over IPMI.
func (l *lan) enrols(s *ipmiclient.Session, id uint8, a controller.Account) {
	l.T.Helper()
	l.Runs("a name", s, 0, setUserName, nameRequest(id, a.UserName)...)
	l.Runs("its password", s, 0, setUserPassword, setting(id, a.Password)...)
	l.Runs("its level", s, 0, setUserAccess, 0x91, id, 3)
	l.Runs("enabled", s, 0, setUserPassword, id, 1)
}

// records are those of the log, each read whole by the id that the one before gives, in hex.
func (l *lan) records(s *ipmiclient.Session) []string {
	l.T.Helper()
	if l.logInfo(s).entries == 0 {
		l.Answers("the first of an empty log", s, 0xcb, storageFn, getLogEntry, 0, 0, 0, 0, 0, 0xff)
		l.Answers("the last of an empty log", s, 0xcb, storageFn, getLogEntry, 0, 0, 0xff, 0xff, 0, 0xff)
		return nil
	}
	var out []string
	for id := []byte{0, 0}; !bytes.Equal(id, []byte{0xff, 0xff}); {
		b := l.Answers("a record", s, 0, storageFn, getLogEntry, 0, 0, id[0], id[1], 0, 0xff)
		if len(b) != 18 || len(out) > 4096 {
			l.T.Fatalf("record %d is % x", len(out), b)
		}
		id, out = b[:2], append(out, hex.EncodeToString(b[2:]))
	}
	return out
}

func (l *lan) reserves(s *ipmiclient.Session) []byte {
	l.T.Helper()
	return l.Answers("a reservation", s, 0, storageFn, reserveLog)
}

// revision is the firmware revision of Get Device ID.
func (l *lan) revision(s *ipmiclient.Session) [2]byte {
	l.T.Helper()
	got := l.Runs("Get Device ID", s, 0, getDeviceID)
	if len(got) < 11 {
		l.T.Fatalf("Get Device ID gives % x", got)
	}
	return [2]byte(got[2:4])
}

// sets has the administrator's session set a parameter, which must be answered with the completion code.
func (l *lan) sets(what string, s *ipmiclient.Session, code, number uint8, data ...byte) {
	l.T.Helper()
	l.Answers(what, s, code, ipmitable.NetFnTransport, setLAN, append([]byte{0x0e, number}, data...)...)
}

func (l *lan) setsFlags(what string, s *ipmiclient.Session, first, device byte) {
	l.T.Helper()
	l.chassis(what, s, 0, setBootOptions, bootFlags, first, device, 0, 0, 0)
}

func (l *lan) wantChassis(what string, s *ipmiclient.Session, want ...byte) {
	l.T.Helper()
	if got := l.chassis(what, s, 0, chassisStatus); !bytes.Equal(got, want) {
		l.T.Errorf("%s: the chassis status is % x, want % x", what, got, want)
	}
}

// wantFlags checks the first two bytes of the boot flags, which are all that say anything here.
func (l *lan) wantFlags(what string, s *ipmiclient.Session, first, device byte) {
	l.T.Helper()
	l.wantOption(what, s, bootFlags, first, device, 0, 0, 0)
}

func (l *lan) wantRecords(what string, s *ipmiclient.Session, want ...string) {
	l.T.Helper()
	if got := l.records(s); !slices.Equal(got, want) {
		l.T.Errorf("%s the records are\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// datedRecord is a record of type 02h under an id, of an instant and of what follows.
func datedRecord(id uint16, at time.Time, rest string) string {
	b := binary.LittleEndian.AppendUint16(nil, id)
	b = binary.LittleEndian.AppendUint32(append(b, 2), uint32(at.Unix())) //nolint:gosec // a test's time
	return hex.EncodeToString(b) + rest
}

// withoutIPMI are the accounts that the node's status lists as without IPMI.
func withoutIPMI(n *node.Node) (out []string) {
	for _, d := range n.Validity().Divergences {
		if d.Kind == operator.NoIPMILogin {
			out = append(out, d.Where)
		}
	}
	return out
}

// ipmiLog is the log of the requests over IPMI, and redfishLog that of those over Redfish.
func ipmiLog(t *testing.T, n served) []controller.IPMILogEntry {
	t.Helper()
	return adminRows[controller.IPMILogEntry](t, n, "ipmi-requests")
}

func redfishLog(t *testing.T, n served) []controller.LogEntry {
	t.Helper()
	return adminRows[controller.LogEntry](t, n, "redfish-requests")
}

func adminRows[R any](t *testing.T, n served, of string) (rows []R) {
	t.Helper()
	testkit.Must(t, json.Unmarshal([]byte(nodetest.AdminRead(t, n, "/admin/v1/"+of)), &rows))
	return rows
}

// advanced has the operator advance the node's clock.
func advanced(t *testing.T, n served, by time.Duration) { t.Helper(); advancedBy(t, n, by.String()) }

// bootTime is how long the BMC of r boots.
func (r *replay) bootTime(t *testing.T) time.Duration { t.Helper(); return r.start.BootTime(t) }

// bmcBooted has the BMC of r boot to its end.
func bmcBooted(t *testing.T, r *replay) { t.Helper(); advanced(t, r.n, r.bootTime(t)) }

// bmcReset is the operator's reset of the node's BMC, and bmcDefaulted its return to the factory's defaults.
func bmcReset(t *testing.T, n served) {
	t.Helper()
	adminWant(t, n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
}

func bmcDefaulted(t *testing.T, n served) {
	t.Helper()
	adminWant(t, n, 204, "POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`)
}

// ipmiWritten is a node of two levels whose client made an account and changed the password of the configured one, as they
// log in now, and the path of each.
func ipmiWritten(t *testing.T, log *guardedBuffer, levels ...string) (r *replay, made, changed controller.Account,
	paths []string) {
	t.Helper()
	cfg := levelsAccounts(t, levels...)
	cfg.Log = log
	r = modelServed(t, cfg)
	made = controller.Account{UserName: "made", Password: "made-pw-0123", RoleID: "Operator"}
	r.Enrolled(t, made)
	changed = withPassword(replayAccount, "changed-pw-0123")
	if got := r.Fetch(t, "PATCH", accountsPath+"/1", `{"Password":"`+changed.Password+`"}`); got.Status/100 != 2 {
		t.Fatalf("a password change = %d", got.Status)
	}
	r.Account = changed
	return r, made, changed, []string{accountsPath + "/1", accountsPath + "/2"}
}

// partReplaced puts another part in the place of one.
func partReplaced(t *testing.T, r *replay, part, serial string) {
	t.Helper()
	operated(t, r.n, "replace", `{"component":"`+part+`","serial":"`+serial+`"}`)
}

func powerState(t *testing.T, r *replay) string {
	t.Helper()
	return strings.Trim(servedLiteral(t, r, theSystem, "/PowerState"), `"`)
}

// signalHeld has the operator hold a signal at value.
func signalHeld(t *testing.T, r *replay, signal, value string) {
	t.Helper()
	operated(t, r.n, "hold", `{"signal":"`+signal+`","value":"`+value+`"}`)
}

func sourcedRow(n *node.Node, row operator.Sourced) bool {
	return slices.Contains(n.Validity().Source, row)
}

func wantPatched(t *testing.T, r *replay, path, body string) {
	t.Helper()
	if got := r.Fetch(t, "PATCH", path, body); got.Status/100 != 2 {
		t.Fatalf("PATCH of %s = %d %s", path, got.Status, got.Body)
	}
}
