// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
	surf "github.com/sineferro/tyto/view/life"
)

const (
	surfaceSet     = "platforms/surface/controllers/bmc/L1.yaml"
	surfaceMachine = "machines/surface.yaml"
	protocolsPath  = "/redfish/v1/Managers/1/NetworkProtocol"
)

// ipmiLifed gives the IPMI of the surface machine's BMC a life, whose restart takes 30 seconds.
var ipmiLifed = machines.Replace(surfaceSet, "stuck, for: 1m}\n", "stuck, for: 1m}\n    ipmi: {restart: 30s}\n")

// switched gives the surface machine's BMC a setting that turns its IPMI over LAN on and off, enabled as the text says.
func switched(enabled string) []machines.Change {
	return []machines.Change{
		machines.Replace(surfaceSet, "ipmi: {}", "ipmi: {enabledAt: \""+protocolsPath+"#/IPMI/ProtocolEnabled\"}"),
		machines.Replace(surfaceSet, "  surface-life:", "  stored-settings: "+
			"{pointers: [{pointer: /IPMI/ProtocolEnabled, kind: boolean}]}\n  surface-life:"),
		machines.Replace(surfaceMachine, "      Systems: {\"@odata.id\": /redfish/v1/Systems}\n",
			"      Systems: {\"@odata.id\": /redfish/v1/Systems}\n      Managers: {\"@odata.id\": /redfish/v1/Managers}\n"),
		machines.Replace(surfaceMachine, "\nresources:\n", "\nresources:\n"+
			"  - path: /redfish/v1/Managers\n    style: bmc\n    allow: GET\n"+
			"    collection: {type: ManagerCollection, name: Managers, members: [/redfish/v1/Managers/1]}\n"+
			"  - path: /redfish/v1/Managers/1\n    style: bmc\n    allow: GET\n    build: Manager\n    version: v1_25_0\n"+
			"    body: {Name: Manager, NetworkProtocol: {\"@odata.id\": "+protocolsPath+"}}\n"+
			"  - path: "+protocolsPath+"\n    style: bmc\n    allow: GET, PATCH\n    build: ManagerNetworkProtocol\n"+
			"    version: v1_14_0\n    body: {Name: Protocols, IPMI: {ProtocolEnabled: "+enabled+"}}\n"),
	}
}

// works checks that a command runs in the session, and ended that the node knows the session no more.
func (l *lan) works(what string, s *ipmiclient.Session) {
	l.t.Helper()
	if _, err := s.Command(l.ctx, 0x06, 0x3d, 0); err != nil {
		l.t.Errorf("%s: a command in the session: %v", what, err)
	}
}

func (l *lan) ended(what string, s *ipmiclient.Session) {
	l.t.Helper()
	if _, err := s.Command(l.ctx, 0x06, 0x3d, 0); !errors.Is(err, ipmiclient.ErrSilent) {
		l.t.Errorf("%s: a command in a session that has ended: %v, want no answer", what, err)
	}
}

// keepsPorts says whether the port of a crashed surface is kept and refuses. Elsewhere the node takes what comes and drops it.
const keepsPorts = runtime.GOOS == "linux"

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

// ipmiSet sets the IPMI surface of the node's BMC to state and checks what the act answers.
func ipmiSet(t *testing.T, n *Node, state string, want int, because ...string) {
	t.Helper()
	body := `{"controller":"bmc","surface":"ipmi","state":"` + state + `"}`
	adminWant(t, n, want, "POST", "/admin/v1/surface/set", body, because...)
}

// tokened is the status of a read in the Redfish session of the token.
func tokened(t *testing.T, n *Node, token string) int {
	t.Helper()
	code, _ := nodetest.GetWith(t, n.RedfishAddr().String(), "/redfish/v1/Systems", token)
	return code
}

func TestIPMISurface(t *testing.T) {
	t.Parallel()
	cfg := levelRig(t, "surface", ipmiLifed)
	cfg.Accounts = append(cfg.Accounts, nodeAdmin)
	// open is a node with a session of each surface open.
	open := func(t *testing.T) (*replay, *lan, *ipmiclient.Session, string) {
		t.Helper()
		r := modelServed(t, cfg)
		l := lanOf(t, r)
		s, token := l.in(replayAccount), loginToken(t, r.n)
		l.works("as opened", s)
		return r, l, s, token
	}
	reads := func(t *testing.T, what string, n *Node, token string, want int) {
		t.Helper()
		if got := tokened(t, n, token); got != want {
			t.Errorf("%s: a read in the Redfish session = %d, want %d", what, got, want)
		}
	}
	for _, state := range []string{"restarting", "crashed"} {
		t.Run("a surface "+state+" refuses datagrams, and ends its own sessions alone", func(t *testing.T) {
			r, l, s, token := open(t)
			at := r.n.IPMIAddr()
			ipmiSet(t, r.n, state, 204)
			wantUnreachable(t, state, l, at)
			reads(t, state, r.n, token, 200)
			if state == "restarting" {
				adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"30s"}`)
			} else {
				ipmiSet(t, r.n, "up", 204)
			}
			l.ended("after the restart", s)
			l.works("after the restart", l.in(replayAccount))
			if got := r.n.IPMIAddr().String(); got != at.String() {
				t.Errorf("IPMI is at %s after the restart, want %s", got, at)
			}
		})
	}
	t.Run("a crash of the Redfish service ends no IPMI session", func(t *testing.T) {
		r, l, s, token := open(t)
		wantSet(t, r.n, "crashed", "")
		if c, err := tls.Dial("tcp", r.n.RedfishAddr().String(), &tls.Config{InsecureSkipVerify: true}); err == nil {
			c.Close()
			t.Error("a crashed Redfish service takes a connection")
		}
		l.works("while Redfish is crashed", s)
		wantSet(t, r.n, "up", "")
		l.works("after the crash", s)
		reads(t, "after the crash", r.n, token, 401)
	})
	t.Run("a reset of the controller ends the sessions of both, and a restore the IPMI ones", func(t *testing.T) {
		r, l, _, token := open(t)
		ipmiSet(t, r.n, "crashed", 204)
		ipmiSet(t, r.n, "up", 204)
		s := l.in(replayAccount)
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		testkit.Must(t, r.n.clk.Advance(time.Second*time.Duration(r.n.model.bootTime("bmc")/time.Second+1)))
		reads(t, "after the reset", r.n, token, 401)
		l.ended("after the reset", s)

		s = l.in(replayAccount)
		snap := snapshotOf(t, r.n)
		l.works("after a snapshot", s)
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		l.ended("after the restore", s)
		l.works("after the restore", l.in(replayAccount))
		if strings.Contains(strings.ToLower(snap), "session") {
			t.Error("the snapshot tells of sessions")
		}
	})
	t.Run("a reset that a platform's Redfish sessions survive ends the IPMI ones", func(t *testing.T) {
		cfg := levelRig(t, "surface", ipmiLifed,
			machines.Replace(surfaceSet, "  surface-life:", "  reset-keeps-sessions: {}\n  surface-life:"))
		cfg.Accounts = append(cfg.Accounts, nodeAdmin)
		r := modelServed(t, cfg)
		l := lanOf(t, r)
		boot := func() { testkit.Must(t, r.n.clk.Advance(r.n.model.bootTime("bmc"))) }
		s, token := l.in(replayAccount), loginToken(t, r.n)
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		boot()
		reads(t, "after the reset", r.n, token, 200)
		l.ended("after the reset", s)
		wantSet(t, r.n, "stuck", "")
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		boot()
		reads(t, "after a reset of a stuck service", r.n, token, 401)
	})
	t.Run("a reset of the controller ends a crash of the surface, the only one with a life", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "surface", machines.Replace(surfaceSet, "    redfish:\n      restart: 45s\n      "+
			"triggers:\n        - {when: {requests: 40, within: 1s}, state: stuck, for: 1m}\n", "    ipmi: {restart: 30s}\n")))
		l := lanOf(t, r)
		ipmiSet(t, r.n, "crashed", 204)
		if rows := nodetest.SurfaceRows(t, r.n); len(rows) != 1 || rows[0].Surface != "ipmi" || rows[0].State != "crashed" {
			t.Errorf("status lists surfaces %+v, want the IPMI one alone, crashed", rows)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		testkit.Must(t, r.n.clk.Advance(time.Second*time.Duration(r.n.model.bootTime("bmc")/time.Second+1)))
		l.in(replayAccount)
	})
	t.Run("the operator reads and sets it beside the Redfish service", func(t *testing.T) {
		r, _, _, _ := open(t)
		states := func() (out []string) {
			for _, s := range nodetest.SurfaceRows(t, r.n) {
				out = append(out, s.Controller+" "+s.Surface+" "+s.State+" "+s.By)
			}
			return out
		}
		ipmiSet(t, r.n, "stuck", 204)
		if got, want := states(), []string{"bmc redfish up ", "bmc ipmi stuck act"}; !reflect.DeepEqual(got, want) {
			t.Errorf("status lists %q, want %q", got, want)
		}
		adminWant(t, r.n, 400, "POST", "/admin/v1/surface/set", `{"controller":"bmc","surface":"web","state":"stuck"}`,
			"no-surface")
		if got := states()[1]; got != "bmc ipmi stuck act" {
			t.Errorf("a refused act leaves the surface %q", got)
		}
	})
	t.Run("a surface that the set gives no life cannot be set, and is served", func(t *testing.T) {
		r := surfaceAccounts(t)
		ipmiSet(t, r.n, "crashed", 409, "surface-absent")
		wantState(t, r.n, "up")
		lanOf(t, r).in(replayAccount)
	})
	t.Run("a surface that only another level serves is in conflict, and one that none serves is no surface", func(t *testing.T) {
		ipmiSet(t, modelServed(t, levelsAccounts(t, "L2")).n, "crashed", 409, "surface-absent")
		ipmiSet(t, modelServed(t, levelsAccounts(t)).n, "crashed", 400, "no-surface")
	})
}

func TestIPMIAddress(t *testing.T) {
	t.Parallel()
	starts := func(t *testing.T, cfg rig, edit func(*Config)) (*Node, error) {
		t.Helper()
		res, err := cfg.resolved(t)
		testkit.Must(t, err)
		c := cfg.config()
		edit(&c)
		n, err := New(res, c, clock.NewDriven(epoch))
		if err == nil {
			t.Cleanup(n.Close)
		}
		return n, err
	}
	surface := levelRig(t, "surface")
	t.Run("a node needs an address for the IPMI it serves, and only then has one", func(t *testing.T) {
		none := func(c *Config) { c.IPMIAddr = "" }
		if _, err := starts(t, surface, none); !errors.Is(err, ErrAddr) {
			t.Errorf("with no address: %v, want ErrAddr", err)
		}
		n, err := starts(t, levelRig(t, "levels"), none)
		testkit.Must(t, err)
		if at := n.IPMIAddr(); at != nil {
			t.Errorf("a platform that serves no IPMI has it at %s", at)
		}
		n, err = starts(t, surface, func(*Config) {})
		testkit.Must(t, err)
		if at := n.IPMIAddr(); at == nil || at.Network() != "udp" {
			t.Errorf("IPMI is at %v, want a UDP address", at)
		}
	})
	t.Run("a port that another socket has is refused", func(t *testing.T) {
		other, err := starts(t, surface, func(*Config) {})
		testkit.Must(t, err)
		if other.IPMIAddr() == nil {
			t.Fatal("the node has no address for IPMI")
		}
		_, err = starts(t, surface, func(c *Config) { c.IPMIAddr = other.IPMIAddr().String() })
		if !errors.Is(err, ErrListen) {
			t.Errorf("a second node on the port: %v, want ErrListen", err)
		}
	})
	t.Run("a node that does not start, or is closed unserved, lets go of every port", func(t *testing.T) {
		other, err := starts(t, surface, func(*Config) {})
		testkit.Must(t, err)
		n, err := starts(t, surface, func(*Config) {})
		testkit.Must(t, err)
		if n.IPMIAddr() == nil {
			t.Fatal("the node has no address for IPMI")
		}
		redfish, ipmi := n.RedfishAddr().String(), n.IPMIAddr().String()
		free := func(what string) {
			t.Helper()
			if ln, err := net.Listen("tcp", redfish); err != nil {
				t.Errorf("%s: the Redfish port: %v", what, err)
			} else {
				ln.Close()
			}
			if pc, err := net.ListenPacket("udp", ipmi); err != nil {
				t.Errorf("%s: the IPMI port: %v", what, err)
			} else {
				pc.Close()
			}
		}
		n.Close()
		free("closed")
		for what, taken := range map[string]func(*Config){
			"the IPMI port taken":     func(c *Config) { c.IPMIAddr = other.IPMIAddr().String() },
			"the operator port taken": func(c *Config) { c.AdminAddr = other.AdminAddr().String() },
		} {
			_, err := starts(t, surface, func(c *Config) {
				c.RedfishAddr, c.IPMIAddr = redfish, ipmi
				taken(c)
			})
			if !errors.Is(err, ErrListen) {
				t.Errorf("%s: %v, want ErrListen", what, err)
			}
			free(what)
		}
	})
	t.Run("replicas take the ports that follow the first's", func(t *testing.T) {
		bound := func(addr string) ([]*Node, error) {
			res, err := surface.resolved(t)
			testkit.Must(t, err)
			c := surface.config()
			c.IPMIAddr = addr
			return Bind(res, c, Replicas{Count: 2}, clock.NewDriven(epoch))
		}
		if ns, err := bound("127.0.0.1:65535"); !errors.Is(err, ErrPort) {
			t.Errorf("a second port past the last: %d nodes, %v, want ErrPort", len(ns), err)
		}
		if pc, err := net.ListenPacket("udp", "127.0.0.1:65535"); err == nil { // else another holds it already
			defer pc.Close()
		}
		if ns, err := bound("127.0.0.1:65535"); !errors.Is(err, ErrPort) {
			t.Errorf("a second port past the last, the first held: %d nodes, %v, want ErrPort", len(ns), err)
		}
		for range 100 { // the port after a free one may be another's
			pc, err := net.ListenPacket("udp", "127.0.0.1:0")
			testkit.Must(t, err)
			first := pc.LocalAddr().(*net.UDPAddr).AddrPort()
			pc.Close()
			ns, err := bound(first.String())
			if errors.Is(err, ErrListen) || errors.Is(err, ErrPort) {
				continue
			}
			testkit.Must(t, err)
			for _, n := range ns {
				defer n.Close()
			}
			a, b := fmt.Sprint(ns[0].IPMIAddr()), fmt.Sprint(ns[1].IPMIAddr())
			if a != first.String() || b != netip.AddrPortFrom(first.Addr(), first.Port()+1).String() {
				t.Errorf("the replicas serve IPMI at %s and %s, want %s and the next port", a, b, first)
			}
			return
		}
		t.Fatal("no two ports in a row are free")
	})
}

// An account that changes ends the IPMI sessions it opened, and no other's.
func TestIPMISessionsOfAccounts(t *testing.T) {
	t.Parallel()
	made := controller.Account{UserName: "made", Password: "made-pw-0123", RoleID: "Operator"}
	keeps := machines.Replace(surfaceSet, "  surface-life:", "  password-keeps-sessions: {}\n  surface-life:")
	for _, c := range []struct {
		name    string
		act     func(t *testing.T, r *replay)
		ends    bool
		changes []machines.Change
	}{
		{"deleted", func(t *testing.T, r *replay) { r.fetch(t, "DELETE", accountsPath+"/2", "") }, true, nil},
		{"deleted, and another made of its name and user id", func(t *testing.T, r *replay) {
			r.fetch(t, "DELETE", accountsPath+"/2", "")
			r.enrolled(t, made)
		}, true, nil},
		{"given another password", func(t *testing.T, r *replay) {
			r.fetch(t, "PATCH", accountsPath+"/2", `{"Password":"now-pw-0123"}`)
		}, true, nil},
		{"given another password, where Redfish's sessions outlive that", func(t *testing.T, r *replay) {
			made := *r
			made.account = controller.Account{}
			login := made.fetch(t, "POST", "/redfish/v1/SessionService/Sessions", `{"UserName":"made","Password":"made-pw-0123"}`)
			token, _ := wire.Get(login.Headers, "X-Auth-Token")
			r.fetch(t, "PATCH", accountsPath+"/2", `{"Password":"now-pw-0123"}`)
			if got := tokened(t, r.n, token); got != 200 {
				t.Errorf("a read in the account's Redfish session = %d, want 200", got)
			}
		}, true, []machines.Change{keeps}},
		{"given another password and the one it had", func(t *testing.T, r *replay) {
			r.fetch(t, "PATCH", accountsPath+"/2", `{"Password":"now-pw-0123"}`)
			r.fetch(t, "PATCH", accountsPath+"/2", `{"Password":"made-pw-0123"}`)
		}, true, nil},
		{"given the password it has", func(t *testing.T, r *replay) {
			r.fetch(t, "PATCH", accountsPath+"/2", `{"Password":"made-pw-0123"}`)
		}, false, nil},
		{"locked", func(t *testing.T, r *replay) {
			for range 3 {
				r.redfish(t, named(made, "not-the-password"))
			}
		}, false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := modelServed(t, levelRig(t, "surface", c.changes...))
			r.enrolled(t, made)
			l := lanOf(t, r)
			s, other := l.in(made), l.in(replayAccount)
			if id := l.userID(s); id != 3 {
				t.Errorf("the account has user id %d, want 3", id)
			}
			c.act(t, r)
			if c.ends {
				l.ended(c.name, s)
			} else {
				l.works(c.name, s)
			}
			l.works("another account's", other)
		})
	}
}

func TestIPMISwitch(t *testing.T) {
	t.Parallel()
	set := func(t *testing.T, r *replay, on string) {
		t.Helper()
		if got := r.fetch(t, "PATCH", protocolsPath, `{"IPMI":{"ProtocolEnabled":`+on+`}}`); got.Status/100 != 2 {
			t.Fatalf("PATCH of the setting to %s = %d %s", on, got.Status, got.Body)
		}
	}
	t.Run("a switch turned off and on again between two datagrams ends the sessions", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "surface", switched("true")...))
		l := lanOf(t, r)
		s := l.in(replayAccount)
		set(t, r, "true")
		l.works("a switch set on again", s)
		set(t, r, "false")
		set(t, r, "true")
		l.ended("a switch turned off and on", s)
		l.works("once it is on", l.in(replayAccount))
	})
	t.Run("a place that a capture holds no boolean at is refused, by a check too", func(t *testing.T) {
		for what, changes := range map[string][]machines.Change{
			"a text": switched("\"true\""), "a null": switched("null"),
			"no such member": append(switched("true"), machines.Replace(surfaceSet, "#/IPMI/ProtocolEnabled", "#/IPMI/Enabled")),
			"no such resource": append(switched("true"), machines.Replace(surfaceSet, "ipmi: {enabledAt: \""+protocolsPath,
				"ipmi: {enabledAt: \""+protocolsPath+"s")),
		} {
			cfg := levelRig(t, "surface", changes...)
			var u *Unmodelled
			if n, err := cfg.New(t, clock.NewDriven(epoch)); !errors.As(err, &u) || !errors.Is(err, controller.ErrLAN) {
				if err == nil {
					n.Close()
				}
				t.Errorf("%s: a node of it: %v, want it unmodelled", what, err)
			}
			if err := cfg.Check(t); !errors.Is(err, controller.ErrLAN) {
				t.Errorf("%s: a check of it: %v", what, err)
			}
		}
	})
}

func TestIPMIRequestLog(t *testing.T) {
	t.Parallel()
	cfg := levelRig(t, "surface", ipmiLifed)
	cfg.Accounts = append(cfg.Accounts, ipmiOperator)
	r := modelServed(t, cfg)
	l := lanOf(t, r)
	l.wantRefused("a wrong password", named(ipmiOperator, "not-the-password"), rmcp.ErrIntegrity,
		rakp(rmcp.PayloadRAKP4, rmcp.StatusInvalidCheckValue))
	s := l.in(ipmiOperator)
	var rows []operator.IPMILogged
	read := func(path string, into any) string {
		t.Helper()
		served := nodetest.AdminRead(t, r.n, "/admin/v1/"+path)
		testkit.Must(t, json.Unmarshal([]byte(served), into))
		return served
	}
	if read("ipmi-requests", &rows); len(rows) != 0 {
		t.Errorf("a login that failed and one that did not left %+v", rows)
	}
	r.redfish(t, ipmiOperator)
	l.works("a login", s)
	r.redfish(t, ipmiOperator)
	testkit.Must(t, r.n.clk.Advance(time.Second))
	if got, err := s.SetPrivilege(l.ctx, proto.PrivilegeOperator); err != nil || got != proto.PrivilegeOperator {
		t.Fatalf("Set Session Privilege Level: %d, %v", got, err)
	}
	_, err := l.c.Command(l.ctx, 0x0a, 0x77, []byte("zz-data-zz")...)
	if !errors.Is(err, ipmiclient.CompletionError(0xc1)) {
		t.Errorf("a command that is not served: %v", err)
	}
	later := epoch.Add(time.Second)
	logged := func(at time.Time, q operator.IPMIRequest) operator.IPMILogged {
		return operator.IPMILogged{At: at, Done: at, IPMIRequest: q}
	}
	ok, unserved := uint8(0), uint8(0xc1)
	want := []operator.IPMILogged{
		logged(epoch, operator.IPMIRequest{
			Channel: 1, Session: s.ID, Privilege: 2, NetFn: 6, Command: 0x3d, Length: 1, Code: &ok}),
		logged(later, operator.IPMIRequest{
			Channel: 1, Session: s.ID, Privilege: 2, NetFn: 6, Command: 0x3b, Length: 1, Code: &ok}),
		logged(later, operator.IPMIRequest{Channel: 1, NetFn: 0x0a, Command: 0x77, Code: &unserved, Length: 10}),
	}
	served := read("ipmi-requests", &rows)
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("the log of IPMI is served as %s, want %+v", served, want)
	}
	for _, secret := range []string{ipmiOperator.Password, "zz-data-zz", "not-the-password", `"path"`, `"status"`} {
		if strings.Contains(served, secret) {
			t.Errorf("the log of IPMI holds %s", secret)
		}
	}
	var redfish, all []operator.Request
	if served := read("redfish-requests", &redfish); len(redfish) != 2 || strings.Contains(served, "ipmi") {
		t.Fatalf("the log of Redfish is served as %s, want its two reads", served)
	}
	of := func(e operator.IPMILogged) operator.Request {
		return operator.Request{At: e.At, Done: e.Done, IPMI: &e.IPMIRequest}
	}
	served = read("requests", &all)
	if want := []operator.Request{redfish[0], of(want[0]), redfish[1], of(want[1]), of(want[2])}; !reflect.DeepEqual(all, want) {
		t.Errorf("the requests of both are served as %s, want %+v", served, want)
	}
	for _, state := range []string{"crashed", "up"} {
		ipmiSet(t, r.n, state, 204)
	}
	if got := r.n.ipmiLog(); !reflect.DeepEqual(got, want) {
		t.Errorf("after a restart of the surface the log of IPMI holds %+v, want it as it was", got)
	}
}

// Both logs, and what each gave way, go with the node through a level that serves no IPMI, a reset of the
// controller and a restore.
func TestIPMIRequestLogKept(t *testing.T) {
	t.Parallel()
	if code, _ := adminSend(t, modelServed(t, levelsAccounts(t)).n, "GET", "/admin/v1/ipmi-requests", ""); code != 404 {
		t.Errorf("the log of IPMI of a node that serves none = %d, want 404", code)
	}
	r := modelServed(t, levelsAccounts(t, "L1"))
	snap := nodetest.AdminRead(t, r.n, "/admin/v1/snapshot")
	flood := func() {
		t.Helper()
		l := lanOf(t, r)
		for range 4097 {
			if _, err := l.c.Capabilities(l.ctx, proto.PrivilegeUser); err != nil {
				t.Fatal(err)
			}
		}
	}
	wants := func(what string, over, gone int) {
		t.Helper()
		if v, held := r.n.Validity(), len(r.n.ipmiLog()); held != over || v.IPMIDropped != gone || v.Dropped != 0 {
			t.Errorf("%s: the log of IPMI holds %d and gave way %d, want %d and %d; Redfish's gave way %d, want 0", what, held,
				v.IPMIDropped, over, gone, v.Dropped)
		}
		if got := len(r.n.redfishLog()); got != 2 || len(r.n.requests()) != over+2 {
			t.Errorf("%s: the log of Redfish holds %d and both together %d, want 2 and %d", what, got,
				len(r.n.requests()), over+2)
		}
	}
	for range 2 {
		r.redfish(t, replayAccount)
	}
	flood()
	wants("flooded", 4096, 1)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	wants("where none is served", 4096, 1)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	testkit.Must(t, r.n.clk.Advance(r.n.model.bootTime("bmc")))
	flood()
	wants("reset and flooded again", 4096, 4098)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	wants("restored to a state of before", 4096, 4098)
}

// failing is a socket whose reads fail until it has failed n times.
type failing struct {
	net.Listener
	left int
}

func (f *failing) Accept() (net.Conn, error) {
	if f.left > 0 {
		f.left--
		return nil, &net.OpError{Op: "read", Net: "udp", Err: syscall.ECONNREFUSED}
	}
	return f.Listener.Accept()
}

func TestIPMIListener(t *testing.T) {
	t.Parallel()
	surface := levelRig(t, "surface")
	// begun serves a node of the surface machine until the func it gives is called, which gives what Serve returned.
	begun := func(t *testing.T, edit func(*Node)) (*replay, func() error) {
		t.Helper()
		n, err := surface.New(t, clock.NewDriven(epoch))
		testkit.Must(t, err)
		if n.IPMIAddr() == nil {
			n.Close()
			t.Fatal("the node has no address for IPMI")
		}
		edit(n)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- n.Serve(ctx) }()
		stop := func() error {
			cancel()
			return nodetest.Within(t, done)
		}
		t.Cleanup(cancel)
		return &replay{n: n, client: wireClient(t, n.RedfishAddr().String()), account: replayAccount}, stop
	}
	t.Run("a read that fails ends nothing", func(t *testing.T) {
		r, stop := begun(t, func(n *Node) { n.ipmi = &failing{n.ipmi, 3} })
		l := lanOf(t, r)
		l.works("after three failed reads", l.in(replayAccount))
		testkit.Must(t, stop())
	})
	t.Run("a node that ends lets go of its port, during traffic too", func(t *testing.T) {
		r, stop := begun(t, func(*Node) {})
		l := lanOf(t, r)
		l.in(replayAccount)
		at := r.n.IPMIAddr().String()
		ctx, cancel := context.WithCancel(context.Background())
		sent := make(chan struct{})
		c := dialled(t, r.n)
		go func() {
			defer close(sent)
			defer c.Close()
			for ctx.Err() == nil {
				_, _ = c.Write([]byte{6, 0, 0xff, 7})
			}
		}()
		err := stop()
		cancel()
		<-sent
		if err != nil {
			t.Errorf("Serve = %v", err)
		}
		pc, err := net.ListenPacket("udp", at)
		if err != nil {
			t.Fatalf("the port is still bound: %v", err)
		}
		pc.Close()
	})
	t.Run("a datagram of 1024 bytes is answered and one of 1025 is not", func(t *testing.T) {
		l := lanOf(t, modelServed(t, surface))
		var sizes []int
		l.c.Outgoing = func(b []byte) [][]byte {
			sizes = append(sizes, len(b))
			return [][]byte{b}
		}
		unserved := ipmiclient.CompletionError(0xc1)
		if _, err := l.c.Command(l.ctx, 0x0a, 0x77, make([]byte, 1001)...); !errors.Is(err, unserved) {
			t.Errorf("the longest datagram: %v", err)
		}
		l.c.Outgoing = func(b []byte) [][]byte { return [][]byte{append(b, 0)} }
		if _, err := l.c.Command(l.ctx, 0x0a, 0x77, make([]byte, 1001)...); !errors.Is(err, ipmiclient.ErrSilent) {
			t.Errorf("one byte more: %v, want no answer", err)
		}
		if sizes[0] != 1024 {
			t.Fatalf("the longest datagram is of %d bytes, want 1024", sizes[0])
		}
	})
}

// What the gate is handed for a datagram is a connection whose every method answers.
func TestIPMIDatagram(t *testing.T) {
	t.Parallel()
	n, err := levelRig(t, "surface").New(t, clock.NewDriven(epoch))
	testkit.Must(t, err)
	t.Cleanup(n.Close)
	c := dialled(t, n)
	defer c.Close()
	_, err = c.Write([]byte("what came"))
	testkit.Must(t, err)
	d, err := n.ipmi.Accept()
	testkit.Must(t, err)
	if b, err := io.ReadAll(iotest.OneByteReader(d)); err != nil || string(b) != "what came" {
		t.Errorf("it reads %q, %v", b, err)
	}
	if d.RemoteAddr().String() != c.LocalAddr().String() || d.LocalAddr().String() != c.RemoteAddr().String() {
		t.Errorf("it is from %s to %s, want %s and %s", d.RemoteAddr(), d.LocalAddr(), c.LocalAddr(), c.RemoteAddr())
	}
	testkit.Must(t, errors.Join(d.SetDeadline(epoch), d.SetReadDeadline(epoch), d.SetWriteDeadline(epoch), d.Close()))
	_, err = d.Write([]byte("an answer"))
	testkit.Must(t, err)
	b := make([]byte, 16)
	if k, err := c.Read(b); err != nil || string(b[:k]) != "an answer" {
		t.Errorf("the console reads %q, %v", b[:k], err)
	}
}

// loopbacks4 and loopbacks are the addresses a machine has itself at, of IPv4 and of each family it has. Linux alone has
// the second, and a route from it whose source is the first.
func loopbacks4() []string {
	if runtime.GOOS != "linux" {
		return []string{"127.0.0.1"}
	}
	return []string{"127.0.0.1", "127.0.0.2"}
}

func loopbacks() []string {
	pc, err := net.ListenPacket("udp", "[::1]:0")
	if err != nil {
		return loopbacks4()
	}
	pc.Close()
	return append(loopbacks4(), "::1")
}

// A node at every address of the machine answers from the one it was asked at, as a console takes an answer from no other,
// and keeps its port at each while its surface is crashed.
func TestIPMIPortAtEveryAddress(t *testing.T) {
	t.Parallel()
	for addr, hosts := range map[string][]string{":0": loopbacks(), "0.0.0.0:0": loopbacks4()} {
		t.Run(addr, func(t *testing.T) { wantAtEvery(t, addr, hosts) })
	}
}

func wantAtEvery(t *testing.T, addr string, hosts []string) {
	t.Helper()
	cfg := levelRig(t, "surface", ipmiLifed)
	res, err := cfg.resolved(t)
	testkit.Must(t, err)
	c := cfg.config()
	c.IPMIAddr = addr
	n, err := New(res, c, clock.NewDriven(epoch))
	testkit.Must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- n.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		testkit.Must(t, nodetest.Within(t, served))
	})
	at, _ := n.IPMIAddr().(*net.UDPAddr)
	if at == nil {
		t.Fatal("the node has no address for IPMI")
	}
	dial := func(host string) net.Conn {
		t.Helper()
		conn, err := net.Dial("udp", net.JoinHostPort(host, strconv.Itoa(at.Port)))
		testkit.Must(t, err)
		return conn
	}
	var consoles []*lan
	for _, host := range hosts {
		consoles = append(consoles, lanOn(t, dial(host)))
	}
	for range 2 {
		for _, l := range consoles {
			l.in(replayAccount)
		}
		ipmiSet(t, n, "crashed", 204)
		for i, l := range consoles {
			wantUnreachable(t, "crashed", l, &net.UDPAddr{IP: net.ParseIP(hosts[i]), Port: at.Port})
		}
		wantUnreachable(t, "crashed", consoles[0], at)
		ipmiSet(t, n, "up", 204)
	}
	armed(t, n, `{"kind":"ipmi-latency","netFn":6,"command":59,"delay":"3s"}`)
	for i, host := range hosts {
		late := patientOn(t, dial(host)).asks(consoles[i], sessionLevel, 4)
		advanced(t, n, "3s")
		if err := nodetest.Within(t, late); err != nil {
			t.Errorf("an answer held back at %s: %v", host, err)
		}
	}
	if got := n.IPMIAddr().String(); got != at.String() {
		t.Errorf("IPMI is at %s after the crashes, want %s", got, at)
	}
}

// A port is kept as its socket had it, of one family or of both, and is shared with no other socket once it is bound again.
func TestHoldPackets(t *testing.T) {
	if !keepsPorts {
		t.Skip("no port is kept")
	}
	t.Parallel()
	for _, c := range []struct {
		network, addr string
		hosts         []string
	}{
		{"udp4", "127.0.0.1:0", []string{"127.0.0.1"}},
		{"udp6", "[::1]:0", []string{"::1"}},
		{"udp4", "0.0.0.0:0", loopbacks4()},
		{"udp6", "[::]:0", []string{"::1"}},
		{"udp", ":0", loopbacks()},
	} {
		t.Run(c.network+" "+c.addr, func(t *testing.T) {
			pc, err := net.ListenPacket(c.network, c.addr)
			if err != nil && c.network == "udp6" {
				t.Skip("the machine has no IPv6")
			}
			testkit.Must(t, err)
			at := pc.LocalAddr().(*net.UDPAddr)
			h, err := holdPackets(pc.(*net.UDPConn))
			pc.Close()
			testkit.Must(t, err)
			for _, host := range c.hosts {
				addr := net.JoinHostPort(host, strconv.Itoa(at.Port))
				if other, err := net.ListenPacket("udp", addr); err == nil {
					other.Close()
					t.Errorf("another socket could bind %s", addr)
				}
				conn, err := net.Dial("udp", addr)
				testkit.Must(t, err)
				defer conn.Close()
				_, err = conn.Write([]byte{0})
				testkit.Must(t, err)
				read := make(chan error, 1)
				go func() { _, err := conn.Read(make([]byte, 1)); read <- err }()
				if err := nodetest.Within(t, read); !errors.Is(err, syscall.ECONNREFUSED) {
					t.Errorf("a datagram to %s ends %v, want it refused", addr, err)
				}
			}
			again, err := listenPackets(at.String())
			testkit.Must(t, err)
			defer again.Close()
			testkit.Must(t, h.Close())
			if other, err := listenPackets(at.String()); err == nil {
				other.Close()
				t.Error("a socket that shares its port could bind it beside the one bound again")
			}
		})
	}
}

// replaceable is a node whose BMC is lost with its image, and has a serial, so that it may be replaced.
func replaceable(t *testing.T, more ...machines.Change) *replay {
	t.Helper()
	const set, hardware = "platforms/update/controllers/bmc/L1.yaml", "platforms/update/hardware.yaml"
	power := "  - {at: \"/redfish/v1/Systems/1#/PowerState\", source: host.power}\n"
	cfg := levelRig(t, "update", append(more,
		machines.Replace("machines/update.yaml", "      Name: System\n", "      Name: System\n      SerialNumber: SN-0001\n"),
		machines.Replace(set, power, power+"  - {at: \"/redfish/v1/Systems/1#/SerialNumber\", source: \"q:bmc.serial\"}\n"),
		machines.Replace(set, "stated:", "ipmi: {}\nstated:"),
		machines.Replace(hardware, "  bmc.image: {realisedBy: controller-reset}",
			"  bmc.image: {realisedBy: controller-reset, interrupted: dark}"))...)
	cfg.Accounts = append(cfg.Accounts, nodeAdmin)
	return modelServed(t, cfg)
}

// brick pulls the BMC of r as its image is written.
func brick(t *testing.T, r *replay) {
	t.Helper()
	images := []machine.FlashImage{{Component: "bmc", Firmware: "image", Version: "2.0", For: time.Minute}}
	if got := r.n.model.m.Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: "bmc"},
		Act: machine.Flash{Images: images}}); got.Outcome != machine.Applied {
		t.Fatalf("the flash is %+v", got)
	}
	operated(t, r.n, "reseat", `{"component":"bmc"}`)
	if !r.n.current().Down() {
		t.Fatal("a BMC pulled as its image was written still answers")
	}
}

// A BMC whose part was replaced, as its image was lost, boots afresh, and what was open with the old one is over.
func TestIPMIPartReplaced(t *testing.T) {
	t.Parallel()
	r := replaceable(t)
	l := lanOf(t, r)
	s, token := l.in(replayAccount), loginToken(t, r.n)
	adminWant(t, r.n, 400, "POST", "/admin/v1/machine/replace", unknownPart)
	l.works("after a replacement refused", s)
	brick(t, r)
	operated(t, r.n, "replace", `{"component":"bmc","serial":"SN-0002"}`)
	testkit.Must(t, r.n.clk.Advance(r.n.model.bootTime("bmc")))
	l.ended("after the part was replaced", s)
	l.works("after the part was replaced", l.in(replayAccount))
	if got := tokened(t, r.n, token); got != 401 {
		t.Errorf("a read in the Redfish session from before = %d, want 401", got)
	}
}

// unknownPart replaces a part that the machine has no serial of, which is refused.
const unknownPart = `{"component":"board","serial":"SN-0012"}`

// The boot of a BMC whose part was replaced ends what its load left, whatever acts its ladder says do, and a replacement that
// is refused boots no BMC that is lost.
func TestPartReplacedUnderLoad(t *testing.T) {
	t.Parallel()
	r := replaceable(t, machines.Replace("platforms/update/controllers/bmc/L1.yaml", "  password-keeps-sessions: {}\n",
		"  password-keeps-sessions: {}\n  load: {scope: surface, clears: [manager-reset], "+
			"last: {when: {requests: 2, within: 1h}, recovers: 0}}\n"))
	for range 2 {
		r.redfish(t, replayAccount)
	}
	c, _ := nodetest.Sent(t, r.n.RedfishAddr().String(), "/redfish/v1", "") // the one that finds it stuck
	defer c.Close()
	awaitSurface(t, r.n, surf.Stuck)
	brick(t, r)
	adminWant(t, r.n, 400, "POST", "/admin/v1/machine/replace", unknownPart)
	if got := r.n.surfaceNow().Status().State; got != surf.Stuck {
		t.Errorf("a replacement refused leaves the surface %s, want it stuck", got)
	}
	operated(t, r.n, "replace", `{"component":"bmc","serial":"SN-0002"}`)
	if got := r.n.surfaceNow().Status().State; got != surf.Up {
		t.Errorf("the part replaced leaves the surface %s, want it up", got)
	}
}

// A node whose IPMI port cannot be bound again once its surface is up ends.
func TestIPMIPortLost(t *testing.T) {
	cfg := levelRig(t, "surface", ipmiLifed)
	cfg.Log = &guardedBuffer{}
	was, wasHeld := listenPackets, holdPackets
	listenPackets = func(string) (*net.UDPConn, error) { return nil, errors.New("no port") }
	holdPackets = func(*net.UDPConn) (*held, error) { // which lets go of the socket off Linux too
		fd, err := unix.Open(os.DevNull, unix.O_RDONLY|unix.O_CLOEXEC, 0)
		return &held{fd}, err
	}
	t.Cleanup(func() { listenPackets, holdPackets = was, wasHeld })
	n, err := cfg.New(t, clock.NewDriven(epoch))
	testkit.Must(t, err)
	served := make(chan error, 1)
	go func() { served <- n.Serve(context.Background()) }()
	t.Cleanup(n.Close)
	ipmiSet(t, n, "crashed", 204)
	if s := n.ipmiSurfaceNow(); s != nil {
		testkit.Must(t, s.Set(surf.Up, 0)) // the service ends, and with it the operator's listener
	}
	if err := nodetest.Within(t, served); !errors.Is(err, ErrListen) {
		t.Errorf("Serve = %v once the port could not be bound again, want ErrListen", err)
	}
	if f := n.Validity().Failures; len(f) != 1 || f[0].Kind != operator.KindListen || f[0].Unit != "ipmi" {
		t.Errorf("failures %+v, want the one of the IPMI listener", f)
	}
}

func TestIPMILevels(t *testing.T) {
	t.Parallel()
	t.Run("a move ends the sessions, at the same address", func(t *testing.T) {
		r := modelServed(t, levelsAccounts(t, "L1", "L2"))
		l := lanOf(t, r)
		s := l.in(replayAccount)
		at := r.n.IPMIAddr().String()
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		l.ended("after the move", s)
		l.works("after the move", l.in(replayAccount))
		if got := r.n.IPMIAddr().String(); got != at {
			t.Errorf("IPMI is at %s after the move, want %s", got, at)
		}
	})
	t.Run("a level that serves no IPMI keeps the port, refusing", func(t *testing.T) {
		r := modelServed(t, levelsAccounts(t, "L2"))
		l := lanOf(t, r)
		at := r.n.IPMIAddr()
		if rows := nodetest.SurfaceRows(t, r.n); len(rows) != 0 { // which answers once the port refuses
			t.Errorf("status lists surfaces %+v", rows)
		}
		wantUnreachable(t, "where none is served", l, at)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		l.works("where it is served", l.in(replayAccount))
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		wantUnreachable(t, "where none is served again", l, at)
	})
}
