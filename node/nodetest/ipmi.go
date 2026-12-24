// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/ipmi/records"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

// The numbers of the commands that a console of the tests sends.
const (
	StorageFn     = 0x0a // the storage function
	getInventory  = 0x10
	ReadInventory = 0x11
	getLogTime    = 0x48
	setLogTime    = 0x49

	GetLAN    = 0x02 // of the transport function
	SetSerial = 0x21

	SetChannelAccess = 0x40 // these of the application function
	GetChannelAccess = 0x41
	SetUserName      = 0x45
	GetUserName      = 0x46

	CountedOEM  = 0x32 // the function of the counted machine's own
	RackCommand = 0x11 // under CountedOEM: 0 and it is read, 1 and a text of 16 bytes and it is set
)

// The numbers of the commands that faults are armed on, all of the function 6.
const (
	SessionLevel = 0x3b
	SessionInfo  = 0x3d
)

// IPMIOperator is an account of no more than the operator level.
var IPMIOperator = controller.Account{UserName: "oper", Password: "oper-pw-0123", RoleID: "Operator"}

// IPMIServed is a node that may serve IPMI, at a nil address where it serves none.
type IPMIServed interface {
	Served
	IPMIAddr() net.Addr
}

// LAN is a console of the IPMI that a node serves. A package that sees node embeds it in one of its own, for the checks that
// only its tests make.
type LAN struct {
	T   *testing.T
	Ctx context.Context
	C   *ipmiclient.Client
	Clk *clock.Driven // the console's
}

// LANOf is a console of the node, at an address of its own. Its clock stands still, since its fence tells silence: the node
// answers the ping that follows a request once it is done with the request.
func LANOf(t *testing.T, n IPMIServed) *LAN {
	t.Helper()
	return LANOn(t, IPMIDialled(t, n))
}

// LANOn is LANOf on a socket of the caller's.
func LANOn(t *testing.T, conn net.Conn) *LAN {
	t.Helper()
	clk := clock.NewDriven(time.Unix(0, 0))
	c := ipmiclient.New(conn, clk, []byte("console"))
	c.Fence = true
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(func() { cancel(); c.Close() })
	return &LAN{T: t, Ctx: ctx, C: c, Clk: clk}
}

// IPMIDialled is a socket connected to the node's IPMI address.
func IPMIDialled(t *testing.T, n IPMIServed) net.Conn {
	t.Helper()
	at := n.IPMIAddr()
	if at == nil {
		t.Fatal("the node has no address for IPMI")
	}
	c, err := net.Dial(at.Network(), at.String())
	testkit.Must(t, err)
	return c
}

// Login is the login of the account at the level of a user or below.
func (l *LAN) Login(a controller.Account) (*ipmiclient.Session, error) {
	return l.C.Login(l.Ctx, ipmiclient.Login{Suite: CipherSuite(17), Role: 0x15, User: a.UserName, Password: a.Password})
}

// In is the login of the account, which must hold, at the level of a user or below.
func (l *LAN) In(a controller.Account) *ipmiclient.Session {
	l.T.Helper()
	s, err := l.Login(a)
	if err != nil {
		l.T.Fatalf("the login of %s: %v", a.UserName, err)
	}
	return s
}

// As is a session of the account at a level.
func (l *LAN) As(a controller.Account, level proto.Privilege) *ipmiclient.Session {
	l.T.Helper()
	s := l.In(a)
	if got, err := s.SetPrivilege(l.Ctx, level); err != nil || got != level {
		l.T.Fatalf("level %d of %s: %d, %v", level, a.UserName, got, err)
	}
	return s
}

// Operates is a login at the level that reads the boot options.
func (l *LAN) Operates() *ipmiclient.Session { return l.As(ReplayAccount, proto.PrivilegeOperator) }

// Answers is Runs of any command.
func (l *LAN) Answers(what string, s *ipmiclient.Session, code, netFn, command uint8, data ...byte) []byte {
	l.T.Helper()
	m, err := s.Command(l.Ctx, netFn, command, data...)
	var got ipmiclient.CompletionError
	if err != nil && !errors.As(err, &got) || uint8(got) != code {
		l.T.Errorf("%s: %v, want the completion code %02x", what, err, code)
	}
	return m.Data
}

// Runs is what an App command of the session answers, which must be answered with the completion code.
func (l *LAN) Runs(what string, s *ipmiclient.Session, code, command uint8, data ...byte) []byte {
	l.T.Helper()
	return l.Answers(what, s, code, proto.NetFnApp, command, data...)
}

// Works checks that a command runs in the session, and Ended that the node knows the session no more.
func (l *LAN) Works(what string, s *ipmiclient.Session) {
	l.T.Helper()
	if _, err := s.Command(l.Ctx, proto.NetFnApp, SessionInfo, 0); err != nil {
		l.T.Errorf("%s: a command in the session: %v", what, err)
	}
}

// Ended checks that a command in the session gets no answer.
func (l *LAN) Ended(what string, s *ipmiclient.Session) {
	l.T.Helper()
	if _, err := s.Command(l.Ctx, proto.NetFnApp, SessionInfo, 0); !errors.Is(err, ipmiclient.ErrSilent) {
		l.T.Errorf("%s: a command in a session that has ended: %v, want no answer", what, err)
	}
}

// Pings checks that a ping is answered.
func (l *LAN) Pings(what string) {
	l.T.Helper()
	if _, err := l.C.Ping(l.Ctx); err != nil {
		l.T.Errorf("%s: a ping: %v", what, err)
	}
}

// Level is the privilege level that Get Session Info gives of the session.
func (l *LAN) Level(s *ipmiclient.Session) proto.Privilege {
	l.T.Helper()
	m, err := s.Command(l.Ctx, proto.NetFnApp, SessionInfo, 0)
	if err != nil || len(m.Data) < 5 {
		l.T.Fatalf("Get Session Info: %d bytes, %v", len(m.Data), err)
	}
	return proto.Privilege(m.Data[4] & 0x0f)
}

// UserID is the user id that Get Session Info gives of the session.
func (l *LAN) UserID(s *ipmiclient.Session) uint8 {
	l.T.Helper()
	m, err := s.Command(l.Ctx, proto.NetFnApp, SessionInfo, 0)
	if err != nil || len(m.Data) < 4 {
		l.T.Fatalf("Get Session Info: %d bytes, %v", len(m.Data), err)
	}
	return m.Data[3]
}

// refused is how the setup of a session as the account ends where the console goes on to RAKP Message 3 though it could
// not verify Message 2.
func (l *LAN) refused(a controller.Account) (rakp1, rakp3 error) {
	l.T.Helper()
	u, err := l.C.Setup(ipmiclient.Login{Suite: CipherSuite(17), Role: 0x14, User: a.UserName, Password: a.Password})
	testkit.Must(l.T, err)
	if _, err = u.Open(l.Ctx); err != nil {
		l.T.Fatalf("Open Session: %v", err)
	}
	_, rakp1 = u.RAKP1(l.Ctx)
	if errors.Is(rakp1, rmcp.ErrIntegrity) {
		_, rakp3 = u.RAKP3(l.Ctx)
	}
	return rakp1, rakp3
}

// WantRefused checks how the setup of a session as the account ends, by the answers to RAKP Message 1 and to Message 3.
func (l *LAN) WantRefused(what string, a controller.Account, rakp1, rakp3 error) {
	l.T.Helper()
	if one, three := l.refused(a); !errors.Is(one, rakp1) || !errors.Is(three, rakp3) {
		l.T.Errorf("%s: RAKP 2 %v and RAKP 4 %v, want %v and %v", what, one, three, rakp1, rakp3)
	}
}

// Unanswered is how a call of the console that gets no answer ends. Its wait is over once the console has armed it and sent
// what it sends, and read has returned, which tells that the node has read it.
func (l *LAN) Unanswered(read func(), call func() error) error {
	l.T.Helper()
	l.C.Fence = false
	defer func() { l.C.Fence = true }()
	ended := make(chan error, 1)
	go func() { ended <- call() }()
	testkit.Must(l.T, l.Clk.BlockUntil(1, SurfaceWait))
	read()
	l.Clk.Advance(l.C.Wait)
	return Within(l.T, ended)
}

// WantSilent checks that the node reads whatever l sends and answers none of it: a ping, an Open Session and a command in the
// session s, or the first two where s is nil. A word on dropped tells that the node dropped each, and then the console that
// nothing came.
func (l *LAN) WantSilent(what string, s *ipmiclient.Session, dropped <-chan struct{}) {
	l.T.Helper()
	type call struct {
		name string
		do   func() error
	}
	calls := []call{{"a ping", func() error { _, err := l.C.Ping(l.Ctx); return err }},
		{"an Open Session", func() error {
			u, err := l.C.Setup(ipmiclient.Login{Suite: CipherSuite(17), Role: 0x14, User: ReplayAccount.UserName,
				Password: ReplayAccount.Password})
			if err == nil {
				_, err = u.Open(l.Ctx)
			}
			return err
		}}}
	if s != nil {
		calls = append(calls, call{"a command of a session",
			func() error { _, err := s.Command(l.Ctx, proto.NetFnApp, SessionInfo, 0); return err }})
	}
	for _, c := range calls {
		if err := l.Unanswered(func() { Within(l.T, dropped) }, c.do); err != ipmiclient.ErrSilent {
			l.T.Errorf("%s: %s ends %v, want no answer", what, c.name, err)
		}
	}
}

// Time is what the clock of the event log says.
func (l *LAN) Time(s *ipmiclient.Session) time.Time {
	l.T.Helper()
	return time.Unix(int64(binary.LittleEndian.Uint32(l.Answers("the time", s, 0, StorageFn, getLogTime))), 0).UTC()
}

// SetsTime sets that clock, which must be answered with the completion code.
func (l *LAN) SetsTime(what string, s *ipmiclient.Session, code uint8, at time.Time) {
	l.T.Helper()
	stamp := uint32(at.Unix()) //nolint:gosec // a test's time
	l.Answers(what, s, code, StorageFn, setLogTime, binary.LittleEndian.AppendUint32(nil, stamp)...)
}

// Ahead sets that clock so far ahead of the node's.
func (l *LAN) Ahead(n Served, by time.Duration) {
	l.T.Helper()
	l.SetsTime("the clock", l.Operates(), 0, NowOf(l.T, n).Add(by))
}

// ShowsTime checks that both surfaces show the machine's clock so far ahead of the node's.
func (l *LAN) ShowsTime(what string, n Served, r Replayed, ahead time.Duration) {
	l.T.Helper()
	want := NowOf(l.T, n).Add(ahead).UTC()
	if got := l.Time(l.Operates()); !got.Equal(want) {
		l.T.Errorf("%s: IPMI shows %v, want %v", what, got, want)
	}
	if got, want := ManagerTime(l.T, r), want.Format("2006-01-02T15:04:05-07:00"); got != want {
		l.T.Errorf("%s: Redfish shows %s, want %s", what, got, want)
	}
}

// WantLAN checks parameters of the LAN configuration, each by its number.
func (l *LAN) WantLAN(what string, s *ipmiclient.Session, want map[uint8][]byte) {
	l.T.Helper()
	for number, data := range want {
		got := l.Answers(fmt.Sprintf("%s: parameter %d", what, number), s, 0, ipmitable.NetFnTransport, GetLAN, 0x0e,
			number, 0, 0)
		if !bytes.Equal(got, append([]byte{0x11}, data...)) {
			l.T.Errorf("%s: parameter %d is % x, want 11 % x", what, number, got, data)
		}
	}
}

// WantRack checks the rack that the counted machine's own command gives.
func (l *LAN) WantRack(what string, s *ipmiclient.Session, want string) {
	l.T.Helper()
	if got := l.Answers(what, s, 0, CountedOEM, RackCommand, 0); string(got) != want+strings.Repeat("\x00", 16-len(want)) {
		l.T.Errorf("%s: the rack is %q, want %q", what, got, want)
	}
}

// Device is the contents of a device as they are read by so many bytes at once.
func (l *LAN) Device(s *ipmiclient.Session, id uint8, by int) []byte {
	l.T.Helper()
	info := l.Answers("the size of a device", s, 0, StorageFn, getInventory, id)
	if len(info) != 3 || info[2] != 0 {
		l.T.Fatalf("the size of device %d is % x, want one that is read by bytes", id, info)
	}
	var out []byte
	for size := int(info[0]) | int(info[1])<<8; len(out) < size; {
		got := l.Part(s, id, len(out), by)
		if len(got) == 0 {
			l.T.Fatalf("a read at %d of %d gives nothing", len(out), size)
		}
		out = append(out, got...)
	}
	return out
}

// Part is one read of a device.
func (l *LAN) Part(s *ipmiclient.Session, id uint8, offset, count int) []byte {
	l.T.Helper()
	read := []byte{id, byte(offset), byte(offset >> 8), byte(count)} //nolint:gosec // a device is smaller than 64 KiB
	got := l.Answers("a part of a device", s, 0, StorageFn, ReadInventory, read...)
	if len(got) == 0 || int(got[0]) != len(got)-1 {
		l.T.Fatalf("a part of a device is % x, want it after its size", got)
	}
	return got[1:]
}

// Areas are the areas of a device.
func (l *LAN) Areas(s *ipmiclient.Session, id uint8) records.FRU {
	l.T.Helper()
	f, err := records.DecodeFRU(l.Device(s, id, 255))
	if err != nil {
		l.T.Fatalf("device %d: %v", id, err)
	}
	return f
}

// Absent checks that both commands say a device is not there.
func (l *LAN) Absent(what string, s *ipmiclient.Session, id, code uint8) {
	l.T.Helper()
	l.Answers(what+": its size", s, code, StorageFn, getInventory, id)
	l.Answers(what+": its first bytes", s, code, StorageFn, ReadInventory, id, 0, 0, 8)
}

// Activates has serial over LAN active in the session.
func (l *LAN) Activates(what string, s *ipmiclient.Session) *ipmiclient.SOL {
	l.T.Helper()
	p, err := s.Activate(l.Ctx)
	if err != nil {
		l.T.Fatalf("%s: Activate Payload: %v", what, err)
	}
	return p
}

// Patient is a console, and a session of it, whose calls wait for as long as an answer takes.
type Patient struct {
	*LAN
	S    *ipmiclient.Session
	Sent chan struct{} // a word for each datagram, once it is sent
}

// PatientOn is a patient console on a socket.
func PatientOn(t *testing.T, conn net.Conn) *Patient {
	t.Helper()
	c := sentConn{conn, make(chan struct{}, 64)}
	l := LANOn(t, c)
	s := l.In(ReplayAccount)
	l.C.Fence = false
	for len(c.sent) > 0 {
		<-c.sent
	}
	return &Patient{l, s, c.sent}
}

// Asks sends a command and returns once the node is done with it, which the pong that beside gets tells.
func (c *Patient) Asks(beside interface{ Pings(what string) }, command uint8, data ...byte) <-chan error {
	c.T.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := c.S.Command(c.Ctx, proto.NetFnApp, command, data...)
		done <- err
	}()
	Within(c.T, c.Sent)
	beside.Pings("after the command")
	return done
}

// sentConn tells of each datagram once it is sent.
type sentConn struct {
	net.Conn
	sent chan struct{}
}

func (c sentConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.sent <- struct{}{}
	return n, err
}

// CipherSuite is the suite of an id.
func CipherSuite(id uint8) proto.Suite {
	s, _ := proto.LookupSuite(id)
	return s
}

// RAKPRefused is the error of a login that the node refuses in answer with the status s.
func RAKPRefused(answer uint8, s rmcp.Status) error {
	return ipmiclient.StatusError{Answer: answer, Status: s}
}

// NameRequest is a request that names a user.
func NameRequest(id uint8, name string) []byte {
	return append([]byte{id}, append([]byte(name), make([]byte, 16-len(name))...)...)
}

// Loopbacks4 are the addresses a machine has itself at, of IPv4. Linux alone has the second, and a route from it whose source
// is the first.
func Loopbacks4() []string {
	if runtime.GOOS != "linux" {
		return []string{"127.0.0.1"}
	}
	return []string{"127.0.0.1", "127.0.0.2"}
}
