// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"net"
	"syscall"
	"testing"

	"github.com/sineferro/libhootl/net/rmcp/rmcptest"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

// The rig of nodetest for IPMI, as this package's.
const (
	getChannelAccess = nodetest.GetChannelAccess
	getUserName      = nodetest.GetUserName
	sessionInfo      = nodetest.SessionInfo
	sessionLevel     = nodetest.SessionLevel
	setChannelAccess = nodetest.SetChannelAccess
	setSerial        = nodetest.SetSerial
	setUserName      = nodetest.SetUserName
)

const (
	capturedDate   = nodetest.CapturedDate
	countedCard    = nodetest.CountedCard
	countedFile    = nodetest.CountedFile
	countedSet     = nodetest.CountedL1
	countedThermal = nodetest.CountedThermal
	offsetForm     = nodetest.OffsetForm
	protocolsPath  = nodetest.ProtocolsPath
	surfaceSet     = nodetest.SurfaceL1
	theManager     = nodetest.TheManager
	theOnlyLAN     = nodetest.TheOnlyLAN
)

var (
	armed             = nodetest.Armed
	cardPulled        = nodetest.CardPulled
	cardReseated      = nodetest.CardReseated
	cipherSuite       = nodetest.CipherSuite
	countedApart      = nodetest.CountedApart
	faultsCleared     = nodetest.FaultsCleared
	hostWrites        = nodetest.HostWrites
	ipmiDialled       = nodetest.IPMIDialled
	ipmiOperator      = nodetest.IPMIOperator
	ipmiSet           = nodetest.IPMISet
	ipmiSwitchable    = nodetest.IPMISwitchable
	ipmiWithLife      = nodetest.IPMIWithLife
	levelsServing     = nodetest.LevelsServing
	loopbacks4        = nodetest.Loopbacks4
	managerTime       = nodetest.ManagerTime
	nameRequest       = nodetest.NameRequest
	rakpRefused       = nodetest.RAKPRefused
	resetAs           = nodetest.ResetAs
	serialOf          = nodetest.SerialOf
	setsNTP           = nodetest.SetsNTP
	shownEntries      = nodetest.ShownEntries
	shownText         = nodetest.ShownText
	ticking           = nodetest.Ticking
	tokenStatus       = nodetest.TokenStatus
	wantDate          = nodetest.WantDate
	wantFaultsApplied = nodetest.WantFaultsApplied
	wantIPMI          = nodetest.WantIPMI
	wantReached       = nodetest.WantReached
	wantShown         = nodetest.WantShown
	wantStamp         = nodetest.WantStamp
	withPassword      = nodetest.WithPassword
)

// lan is a console of the IPMI that a node serves, with the checks of these tests.
type lan struct{ *nodetest.LAN }

func lanOf(t *testing.T, r *replay) *lan { t.Helper(); return &lan{nodetest.LANOf(t, r.n)} }

func lanOn(t *testing.T, conn net.Conn) *lan { t.Helper(); return &lan{nodetest.LANOn(t, conn)} }

// clocked is the counted machine with every date that its controller shows.
func clocked(t *testing.T, more ...machines.Change) (*replay, *lan) {
	t.Helper()
	r := modelServed(t, levelRig(t, "counted", append(ticking[:len(ticking):len(ticking)], more...)...))
	return r, lanOf(t, r)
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

// wantUnreachable checks that the node's IPMI port refuses datagrams, or drops them where no port is kept, and that nothing
// else can bind it.
func wantUnreachable(t *testing.T, what string, l *lan, at net.Addr) {
	t.Helper()
	if keepsPorts {
		// With no fence, whose own refusal may come after the call and then fail the next one, though the port is open by then.
		l.C.Fence = false
		defer func() { l.C.Fence = true }()
		if _, err := l.C.Ping(l.Ctx); !errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("%s: a ping ends %v, want it refused", what, err)
		}
	} else {
		err := l.Unanswered(func() {}, func() error { _, err := l.C.Ping(l.Ctx); return err })
		if err != rmcptest.ErrSilent {
			t.Errorf("%s: a ping ends %v, want it dropped", what, err)
		}
	}
	if pc, err := net.ListenPacket("udp", at.String()); err == nil {
		pc.Close()
		t.Errorf("%s: another socket could bind the port", what)
	}
}
