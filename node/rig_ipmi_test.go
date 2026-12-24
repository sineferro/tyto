// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/ipmiclient"

	proto "github.com/sineferro/roost/ipmi"
)

// Commands of the storage and the transport functions, and the function of the counted machine's own.
const (
	countedOEM  = 0x32
	storageFn   = 0x0a
	getLAN      = 0x02
	getLogEntry = 0x43
	addLogEntry = 0x44
)

// ipmiOperator is an account of no more than the operator level.
var ipmiOperator = controller.Account{UserName: "oper", Password: "oper-pw-0123", RoleID: "Operator"}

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
	chassisReset      = 3
	chassisDiagnostic = 4
	chassisSoft       = 5
)

// What the first byte of boot flags says.
const (
	onceUEFI  = 0xa0
	always    = 0xc0 // and legacy
	bootSpent = 0x20 // UEFI, and no longer valid
)

// The numbers of the commands that faults are armed on, all of the function 6.
const (
	sessionLevel = 0x3b
	sessionInfo  = 0x3d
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
	setChannelAccess = 0x40
	getChannelAccess = 0x41
	setUserAccess    = 0x43
	getUserAccess    = 0x44
	setUserName      = 0x45
	getUserName      = 0x46
	setUserPassword  = 0x47
)

// The second byte of boot flags, by the device they select.
const (
	toNone = 0x00
	toPXE  = 0x04
	toDisk = 0x08
	toBIOS = 0x18
)

// lan is a console of the IPMI that a node serves.
type lan struct {
	t   *testing.T
	ctx context.Context
	c   *ipmiclient.Client
	clk *clock.Driven // the console's
}

// adds is an Add SEL Entry of a record in hex, with the code wanted, and gives the id.
func (l *lan) adds(what string, s *ipmiclient.Session, code uint8, record string) uint16 {
	l.t.Helper()
	b, err := hex.DecodeString(record)
	testkit.Must(l.t, err)
	id := l.answers(what, s, code, storageFn, addLogEntry, b...)
	if code != 0 {
		return 0
	}
	return binary.LittleEndian.Uint16(id)
}

// answers is runs of any command.
func (l *lan) answers(what string, s *ipmiclient.Session, code, netFn, command uint8, data ...byte) []byte {
	l.t.Helper()
	m, err := s.Command(l.ctx, netFn, command, data...)
	var got ipmiclient.CompletionError
	if err != nil && !errors.As(err, &got) || uint8(got) != code {
		l.t.Errorf("%s: %v, want the completion code %02x", what, err, code)
	}
	return m.Data
}

// as is a session of the account at a level.
func (l *lan) as(a controller.Account, level proto.Privilege) *ipmiclient.Session {
	l.t.Helper()
	s := l.in(a)
	if got, err := s.SetPrivilege(l.ctx, level); err != nil || got != level {
		l.t.Fatalf("level %d of %s: %d, %v", level, a.UserName, got, err)
	}
	return s
}

// chassis is runs of a Chassis command.
func (l *lan) chassis(what string, s *ipmiclient.Session, code, command uint8, data ...byte) []byte {
	l.t.Helper()
	return l.answers(what, s, code, ipmitable.NetFnChassis, command, data...)
}

// clears is a Clear SEL under a reservation, with the code wanted.
func (l *lan) clears(what string, s *ipmiclient.Session, code uint8, reservation []byte) {
	l.t.Helper()
	l.answers(what, s, code, storageFn, clearLog, append(bytes.Clone(reservation), 'C', 'L', 'R', 0xaa)...)
}

func (l *lan) ended(what string, s *ipmiclient.Session) {
	l.t.Helper()
	if _, err := s.Command(l.ctx, 0x06, 0x3d, 0); !errors.Is(err, ipmiclient.ErrSilent) {
		l.t.Errorf("%s: a command in a session that has ended: %v, want no answer", what, err)
	}
}

// enrols makes an enabled operator over IPMI.
func (l *lan) enrols(s *ipmiclient.Session, id uint8, a controller.Account) {
	l.t.Helper()
	l.runs("a name", s, 0, setUserName, nameRequest(id, a.UserName)...)
	l.runs("its password", s, 0, setUserPassword, setting(id, a.Password)...)
	l.runs("its level", s, 0, setUserAccess, 0x91, id, 3)
	l.runs("enabled", s, 0, setUserPassword, id, 1)
}

// in is the login of the account, which must hold, at the level of a user or below.
func (l *lan) in(a controller.Account) *ipmiclient.Session {
	l.t.Helper()
	s, err := l.login(a)
	if err != nil {
		l.t.Fatalf("the login of %s: %v", a.UserName, err)
	}
	return s
}

// level is the privilege level that Get Session Info gives of the session.
func (l *lan) level(s *ipmiclient.Session) proto.Privilege {
	l.t.Helper()
	m, err := s.Command(l.ctx, 6, sessionInfo, 0)
	if err != nil || len(m.Data) < 5 {
		l.t.Fatalf("Get Session Info: %d bytes, %v", len(m.Data), err)
	}
	return proto.Privilege(m.Data[4] & 0x0f)
}

func (l *lan) login(a controller.Account) (*ipmiclient.Session, error) {
	return l.c.Login(l.ctx, ipmiclient.Login{Suite: cipherSuite(17), Role: 0x15, User: a.UserName, Password: a.Password})
}

// operates is a login at the level that reads the boot options.
func (l *lan) operates() *ipmiclient.Session { return l.as(replayAccount, proto.PrivilegeOperator) }

func (l *lan) pings(what string) {
	l.t.Helper()
	if _, err := l.c.Ping(l.ctx); err != nil {
		l.t.Errorf("%s: a ping: %v", what, err)
	}
}

// records are those of the log, each read whole by the id that the one before gives, in hex.
func (l *lan) records(s *ipmiclient.Session) []string {
	l.t.Helper()
	if l.logInfo(s).entries == 0 {
		l.answers("the first of an empty log", s, 0xcb, storageFn, getLogEntry, 0, 0, 0, 0, 0, 0xff)
		l.answers("the last of an empty log", s, 0xcb, storageFn, getLogEntry, 0, 0, 0xff, 0xff, 0, 0xff)
		return nil
	}
	var out []string
	for id := []byte{0, 0}; !bytes.Equal(id, []byte{0xff, 0xff}); {
		b := l.answers("a record", s, 0, storageFn, getLogEntry, 0, 0, id[0], id[1], 0, 0xff)
		if len(b) != 18 || len(out) > 4096 {
			l.t.Fatalf("record %d is % x", len(out), b)
		}
		id, out = b[:2], append(out, hex.EncodeToString(b[2:]))
	}
	return out
}

// refused is how the setup of a session as the account ends where the console goes on to RAKP Message 3 though it could
// not verify Message 2.
func (l *lan) refused(a controller.Account) (rakp1, rakp3 error) {
	l.t.Helper()
	u, err := l.c.Setup(ipmiclient.Login{Suite: cipherSuite(17), Role: 0x14, User: a.UserName, Password: a.Password})
	testkit.Must(l.t, err)
	if _, err = u.Open(l.ctx); err != nil {
		l.t.Fatalf("Open Session: %v", err)
	}
	_, rakp1 = u.RAKP1(l.ctx)
	if errors.Is(rakp1, rmcp.ErrIntegrity) {
		_, rakp3 = u.RAKP3(l.ctx)
	}
	return rakp1, rakp3
}

func (l *lan) reserves(s *ipmiclient.Session) []byte {
	l.t.Helper()
	return l.answers("a reservation", s, 0, storageFn, reserveLog)
}

// revision is the firmware revision of Get Device ID.
func (l *lan) revision(s *ipmiclient.Session) [2]byte {
	l.t.Helper()
	got := l.runs("Get Device ID", s, 0, getDeviceID)
	if len(got) < 11 {
		l.t.Fatalf("Get Device ID gives % x", got)
	}
	return [2]byte(got[2:4])
}

// runs is what an App command of the session answers, which must be answered with the completion code.
func (l *lan) runs(what string, s *ipmiclient.Session, code, command uint8, data ...byte) []byte {
	l.t.Helper()
	return l.answers(what, s, code, proto.NetFnApp, command, data...)
}

// sets has the administrator's session set a parameter, which must be answered with the completion code.
func (l *lan) sets(what string, s *ipmiclient.Session, code, number uint8, data ...byte) {
	l.t.Helper()
	l.answers(what, s, code, ipmitable.NetFnTransport, setLAN, append([]byte{0x0e, number}, data...)...)
}

func (l *lan) setsFlags(what string, s *ipmiclient.Session, first, device byte) {
	l.t.Helper()
	l.chassis(what, s, 0, setBootOptions, bootFlags, first, device, 0, 0, 0)
}

func (l *lan) setsTime(what string, s *ipmiclient.Session, code uint8, at time.Time) {
	l.t.Helper()
	stamp := uint32(at.Unix()) //nolint:gosec // a test's time
	l.answers(what, s, code, storageFn, setLogTime, binary.LittleEndian.AppendUint32(nil, stamp)...)
}

func (l *lan) time(s *ipmiclient.Session) time.Time {
	l.t.Helper()
	return time.Unix(int64(binary.LittleEndian.Uint32(l.answers("the time", s, 0, storageFn, getLogTime))), 0).UTC()
}

// unanswered is how a call of the console that gets no answer ends. Its wait is over once the console has armed it and sent
// what it sends, and read has returned, which tells that the node has read it.
func (l *lan) unanswered(read func(), call func() error) error {
	l.t.Helper()
	l.c.Fence = false
	defer func() { l.c.Fence = true }()
	ended := make(chan error, 1)
	go func() { ended <- call() }()
	testkit.Must(l.t, l.clk.BlockUntil(1, surfaceWait))
	read()
	l.clk.Advance(l.c.Wait)
	return nodetest.Within(l.t, ended)
}

// userID is the user id that Get Session Info gives of the session.
func (l *lan) userID(s *ipmiclient.Session) uint8 {
	l.t.Helper()
	m, err := s.Command(l.ctx, 0x06, 0x3d, 0)
	if err != nil || len(m.Data) < 4 {
		l.t.Fatalf("Get Session Info: %d bytes, %v", len(m.Data), err)
	}
	return m.Data[3]
}

func (l *lan) wantChassis(what string, s *ipmiclient.Session, want ...byte) {
	l.t.Helper()
	if got := l.chassis(what, s, 0, chassisStatus); !bytes.Equal(got, want) {
		l.t.Errorf("%s: the chassis status is % x, want % x", what, got, want)
	}
}

// wantFlags checks the first two bytes of the boot flags, which are all that say anything here.
func (l *lan) wantFlags(what string, s *ipmiclient.Session, first, device byte) {
	l.t.Helper()
	l.wantOption(what, s, bootFlags, first, device, 0, 0, 0)
}

// wantLAN checks parameters of the LAN configuration, each by its number.
func (l *lan) wantLAN(what string, s *ipmiclient.Session, want map[uint8][]byte) {
	l.t.Helper()
	for number, data := range want {
		got := l.answers(fmt.Sprintf("%s: parameter %d", what, number), s, 0, ipmitable.NetFnTransport, getLAN, 0x0e,
			number, 0, 0)
		if !bytes.Equal(got, append([]byte{0x11}, data...)) {
			l.t.Errorf("%s: parameter %d is % x, want 11 % x", what, number, got, data)
		}
	}
}

func (l *lan) wantRecords(what string, s *ipmiclient.Session, want ...string) {
	l.t.Helper()
	if got := l.records(s); !slices.Equal(got, want) {
		l.t.Errorf("%s the records are\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func (l *lan) wantRefused(what string, a controller.Account, rakp1, rakp3 error) {
	l.t.Helper()
	if one, three := l.refused(a); !errors.Is(one, rakp1) || !errors.Is(three, rakp3) {
		l.t.Errorf("%s: RAKP 2 %v and RAKP 4 %v, want %v and %v", what, one, three, rakp1, rakp3)
	}
}

// works checks that a command runs in the session, and ended that the node knows the session no more.
func (l *lan) works(what string, s *ipmiclient.Session) {
	l.t.Helper()
	if _, err := s.Command(l.ctx, 0x06, 0x3d, 0); err != nil {
		l.t.Errorf("%s: a command in the session: %v", what, err)
	}
}

// patient is a console of r, and a session of it, whose calls wait for as long as an answer takes.
type patient struct {
	*lan
	s    *ipmiclient.Session
	sent chan struct{}
}

// asks sends a command and returns once the node is done with it, which the pong that beside gets tells.
func (c *patient) asks(beside *lan, command uint8, data ...byte) <-chan error {
	c.t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := c.s.Command(c.ctx, 6, command, data...)
		done <- err
	}()
	nodetest.Within(c.t, c.sent)
	beside.pings("after the command")
	return done
}

// shownEntry is an entry of the log as Redfish shows it.
type shownEntry struct {
	ID                                                               string `json:"Id"`
	Created                                                          time.Time
	EntryType, Severity, Message, GeneratorID, SensorType, EntryCode string
	MessageID, OemSensorType                                         string
	SensorNumber                                                     int
}

func cipherSuite(id uint8) proto.Suite {
	s, _ := proto.LookupSuite(id)
	return s
}

// datedRecord is a record of type 02h under an id, of an instant and of what follows.
func datedRecord(id uint16, at time.Time, rest string) string {
	b := binary.LittleEndian.AppendUint16(nil, id)
	b = binary.LittleEndian.AppendUint32(append(b, 2), uint32(at.Unix())) //nolint:gosec // a test's time
	return hex.EncodeToString(b) + rest
}

// dialled is a socket connected to the node's IPMI address.
func dialled(t *testing.T, n *Node) net.Conn {
	t.Helper()
	at := n.IPMIAddr()
	if at == nil {
		t.Fatal("the node has no address for IPMI")
	}
	c, err := net.Dial(at.Network(), at.String())
	testkit.Must(t, err)
	return c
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
	r.enrolled(t, made)
	changed = withPassword(replayAccount, "changed-pw-0123")
	if got := r.Fetch(t, "PATCH", accountsPath+"/1", `{"Password":"`+changed.Password+`"}`); got.Status/100 != 2 {
		t.Fatalf("a password change = %d", got.Status)
	}
	r.Account = changed
	return r, made, changed, []string{accountsPath + "/1", accountsPath + "/2"}
}

// lanOf is a console of the node, at an address of its own. Its clock stands still, since its fence tells silence: the node
// answers the ping that follows a request once it is done with the request.
func lanOf(t *testing.T, r *replay) *lan {
	t.Helper()
	return lanOn(t, dialled(t, r.n))
}

func lanOn(t *testing.T, conn net.Conn) *lan {
	t.Helper()
	clk := clock.NewDriven(time.Unix(0, 0))
	c := ipmiclient.New(conn, clk, []byte("console"))
	c.Fence = true
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(func() { cancel(); c.Close() })
	return &lan{t: t, ctx: ctx, c: c, clk: clk}
}

// loopbacks4 and loopbacks are the addresses a machine has itself at, of IPv4 and of each family it has. Linux alone has
// the second, and a route from it whose source is the first.
func loopbacks4() []string {
	if runtime.GOOS != "linux" {
		return []string{"127.0.0.1"}
	}
	return []string{"127.0.0.1", "127.0.0.2"}
}

// nameRequest is a request that names a user.
func nameRequest(id uint8, name string) []byte {
	return append([]byte{id}, append([]byte(name), make([]byte, 16-len(name))...)...)
}

func patientOf(t *testing.T, r *replay) *patient {
	t.Helper()
	return patientOn(t, dialled(t, r.n))
}

func patientOn(t *testing.T, conn net.Conn) *patient {
	t.Helper()
	c := sentConn{conn, make(chan struct{}, 64)}
	l := lanOn(t, c)
	s := l.in(replayAccount)
	l.c.Fence = false
	for len(c.sent) > 0 {
		<-c.sent
	}
	return &patient{l, s, c.sent}
}

func rakpRefused(answer uint8, s rmcp.Status) error {
	return ipmiclient.StatusError{Answer: answer, Status: s}
}

// shownEntries are those of the log, in the order of its collection.
func shownEntries(t *testing.T, r *replay) []shownEntry {
	t.Helper()
	var coll struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
	}
	testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", eventsAt).Body, &coll))
	var out []shownEntry
	for _, m := range coll.Members {
		got := r.Fetch(t, "GET", m.ID)
		var e shownEntry
		if got.Status != 200 || json.Unmarshal(got.Body, &e) != nil {
			t.Fatalf("GET %s = %d %s", m.ID, got.Status, got.Body)
		}
		out = append(out, e)
	}
	return out
}

// wantUnreachable checks that the node's IPMI port refuses datagrams, or drops them where no port is kept, and that nothing
// else can bind it.
func wantUnreachable(t *testing.T, what string, l *lan, at net.Addr) {
	t.Helper()
	if keepsPorts {
		// With no fence, whose own refusal may come after the call and then fail the next one, though the port is open by then.
		l.c.Fence = false
		defer func() { l.c.Fence = true }()
		if _, err := l.c.Ping(l.ctx); !errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("%s: a ping ends %v, want it refused", what, err)
		}
	} else {
		err := l.unanswered(func() {}, func() error { _, err := l.c.Ping(l.ctx); return err })
		if err != ipmiclient.ErrSilent {
			t.Errorf("%s: a ping ends %v, want it dropped", what, err)
		}
	}
	if pc, err := net.ListenPacket("udp", at.String()); err == nil {
		pc.Close()
		t.Errorf("%s: another socket could bind the port", what)
	}
}

func withPassword(a controller.Account, password string) controller.Account {
	a.Password = password
	return a
}

// withoutIPMI are the accounts that the node's status lists as without IPMI.
func withoutIPMI(n *Node) (out []string) {
	for _, d := range n.Validity().Divergences {
		if d.Kind == operator.NoIPMILogin {
			out = append(out, d.Where)
		}
	}
	return out
}
