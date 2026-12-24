// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

func TestLevelAfterInterruptedFlash(t *testing.T) {
	t.Parallel()
	const hw = "platforms/uplevels/hardware.yaml"
	const charted = "      dc-cycle: propagate, ac-cycle: propagate}\n"
	r := modelServed(t, levelRig(t, "uplevels", machines.Replace(hw, charted,
		charted+"  bios:\n    parent: host\n    parentEvents: {power-off: propagate}\n")))
	m := r.n.Machine()
	flash := machine.Flash{Images: []machine.FlashImage{{Component: "bios", Firmware: "fw", Version: "9.9", For: time.Minute}}}
	if res := m.Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: "bmc"}, Act: flash}); res.Outcome !=
		machine.Applied {
		t.Fatalf("the flash was %+v", res)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
	adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"1h"}`)
	if _, marked := m.View().Value(statekey.Faulted("bios", statekey.FaultFallback)); !marked {
		t.Error("a power-off of the computer that powers the part left its apply running")
	}
	snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
}

// offWithin fails unless the host of r's levels machine reads off within a minute of node time.
func offWithin(t *testing.T, r *replay) {
	t.Helper()
	for range 12 {
		if strings.Contains(string(r.Fetch(t, "GET", levelsHost).Body), `"PowerState":"Off"`) {
			return
		}
		r.clk.Advance(5 * time.Second)
	}
	t.Errorf("the host reads %s, want it off", r.Fetch(t, "GET", levelsHost).Body)
}

func TestLevelBarrier(t *testing.T) {
	t.Run("T-MODEL-325", func(t *testing.T) {
		const forceOff = `{"ResetType":"ForceOff"}`
		reset := levelsHost + "/Actions/ComputerSystem.Reset"
		t.Run("a write under way when the act begins is in the state the new level holds", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			s := stopping(t, "redfish", "drain", "left")
			off := r.Later(t, "POST", reset, forceOff)
			nodetest.Within(t, s.At["redfish"])
			acted := levelLater(r.n, "b2")
			s.Draining(t)
			s.LetAll()
			if got := nodetest.Within(t, off); got/100 != 2 {
				t.Errorf("the ForceOff under way = %d, want it answered", got)
			}
			if got := nodetest.Within(t, acted); got != 204 {
				t.Fatalf("the act = %d, want 204", got)
			}
			if got := imageOf(t, r); got != "IMG-ALPHA-STD-L2.bin" {
				t.Errorf("after the act the image is %s, want L2", got)
			}
			offWithin(t, r)
		})
		t.Run("an act is answered only once the old level has stopped serving", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			servingAgain(t, r.n.RedfishAddr().String()) // so that the act has a life serving to stop
			s := stopping(t, "stopped")
			done := make(chan struct{})
			var got int
			go func() {
				defer close(done)
				got = <-levelLater(r.n, "b2")
			}()
			nodetest.Within(t, s.At["stopped"])
			if !waiting(t, done, "[chan receive", "node.(*Node).moveTo") {
				t.Error("the act was answered while the old level still served")
			}
			s.LetAll()
			nodetest.Within(t, done)
			if got != 204 {
				t.Errorf("the act = %d, want 204", got)
			}
		})
		t.Run("a request under way holds the act until its answer has gone out", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			s := stopping(t, "sent", "drain", "left")
			under := r.Later(t, "GET", levelsImage)
			nodetest.Within(t, s.At["sent"])
			acted := levelLater(r.n, "b2")
			s.Draining(t)
			if got := nodetest.Within(t, under); got != 200 {
				t.Errorf("the read under way = %d, want it answered before it lets the act go on", got)
			}
			s.LetAll()
			if got := nodetest.Within(t, acted); got != 204 {
				t.Fatalf("the act = %d, want 204", got)
			}
		})
		t.Run("a request that comes during the act on a connection held open across it is refused, never answered",
			func(t *testing.T) {
				r := modelServed(t, levelsRig(t))
				c, br := sent(t, r.n.RedfishAddr().String(), "/redfish/v1", "")
				if code, _ := readWhole(t, c, br); code != 200 {
					t.Fatalf("GET /redfish/v1 = %d", code)
				}
				s := stopping(t, "redfish", "drain", "left", "barred")
				under := r.Later(t, "GET", levelsImage)
				nodetest.Within(t, s.At["redfish"])
				acted := levelLater(r.n, "b2")
				s.Draining(t)
				if _, err := io.WriteString(c, "GET /redfish/v1 HTTP/1.1\r\nHost: bmc\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				nodetest.Within(t, s.At["barred"])
				s.MovedBut(t, "left")
				if status, closed := answerOrClose(t, c, br); !closed {
					t.Errorf("the request made during the act was answered %d, want the connection closed", status)
				}
				s.LetAll()
				if got := nodetest.Within(t, under); got != 200 {
					t.Errorf("the read under way = %d, want it answered", got)
				}
				if got := nodetest.Within(t, acted); got != 204 {
					t.Fatalf("the act = %d, want 204", got)
				}
				if got := imageOf(t, r); got != "IMG-ALPHA-STD-L2.bin" {
					t.Errorf("a connection made after the act reads %s, want L2", got)
				}
			})
		t.Run("a request a fault answers in the controller's place, coming during the act, is refused too", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			armed(t, r.n, `{"kind":"status","method":"GET","path":"`+levelsImage+`","status":503}`)
			s := stopping(t, "redfish", "drain", "left", "barred")
			under := r.Later(t, "GET", "/redfish/v1")
			nodetest.Within(t, s.At["redfish"])
			acted := levelLater(r.n, "b2")
			s.Draining(t)
			c, br := sent(t, r.n.RedfishAddr().String(), levelsImage, "")
			nodetest.Within(t, s.At["barred"])
			s.MovedBut(t, "left")
			if status, closed := answerOrClose(t, c, br); !closed {
				t.Errorf("the faulted request made during the act was answered %d, want the connection closed", status)
			}
			s.LetAll()
			if got := nodetest.Within(t, under); got != 200 {
				t.Errorf("the read under way = %d, want it answered", got)
			}
			if got := nodetest.Within(t, acted); got != 204 {
				t.Fatalf("the act = %d, want 204", got)
			}
		})
		t.Run("a request a fault answers, under way, holds the act and is carried in the log", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			armed(t, r.n, `{"kind":"status","method":"GET","path":"`+levelsImage+`","status":503}`)
			s := stopping(t, "redfish", "drain", "left")
			under := r.Later(t, "GET", levelsImage)
			nodetest.Within(t, s.At["redfish"])
			acted := levelLater(r.n, "b2")
			s.Draining(t)
			s.LetAll()
			if got := nodetest.Within(t, under); got != 503 {
				t.Errorf("the faulted read under way = %d, want the fault's 503", got)
			}
			if got := nodetest.Within(t, acted); got != 204 {
				t.Fatalf("the act = %d, want 204", got)
			}
			if !slices.ContainsFunc(requestLog(t, r.n), func(q controller.LogEntry) bool {
				return q.Path == levelsImage && q.Status == 503
			}) {
				t.Errorf("the request log at the new level %+v lacks the faulted read", requestLog(t, r.n))
			}
		})
		t.Run("a request a fault breaks, coming once the act has moved the node, is in the new level's log", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			servingAgain(t, r.n.RedfishAddr().String()) // so that the act has a life serving to leave
			armed(t, r.n, `{"kind":"reset","method":"GET","path":"`+levelsImage+`"}`)
			s := stopping(t, "left")
			acted := levelLater(r.n, "b2")
			nodetest.Within(t, s.At["left"])
			c, br := sent(t, r.n.RedfishAddr().String(), levelsImage, "")
			if status, closed := answerOrClose(t, c, br); !closed {
				t.Errorf("the faulted request was answered %d, want the connection reset", status)
			}
			s.LetAll()
			if got := nodetest.Within(t, acted); got != 204 {
				t.Fatalf("the act = %d, want 204", got)
			}
			if !slices.ContainsFunc(requestLog(t, r.n), func(q controller.LogEntry) bool {
				return q.Path == levelsImage && q.Fault == "reset"
			}) {
				t.Errorf("the request log at the new level %+v lacks the request the fault broke", requestLog(t, r.n))
			}
		})
		t.Run("a request a fault would answer, coming once the act has moved the node, is in neither level's log",
			func(t *testing.T) {
				r := modelServed(t, levelsRig(t))
				servingAgain(t, r.n.RedfishAddr().String()) // so that the act has a life serving to leave
				armed(t, r.n, `{"kind":"status","method":"GET","path":"`+levelsImage+`","status":503}`)
				old := r.n.Sim()
				s := stopping(t, "left")
				acted := levelLater(r.n, "b2")
				nodetest.Within(t, s.At["left"])
				c, br := sent(t, r.n.RedfishAddr().String(), levelsImage, "")
				if status, closed := answerOrClose(t, c, br); !closed {
					t.Errorf("the faulted request was answered %d, want the connection closed", status)
				}
				s.LetAll()
				if got := nodetest.Within(t, acted); got != 204 {
					t.Fatalf("the act = %d, want 204", got)
				}
				if slices.ContainsFunc(old.Log(), func(e controller.LogEntry) bool { return e.Path == levelsImage }) {
					t.Errorf("the request log at the old level %+v holds the request refused", old.Log())
				}
				if slices.ContainsFunc(requestLog(t, r.n), func(q controller.LogEntry) bool { return q.Path == levelsImage }) {
					t.Errorf("the request log at the new level %+v holds the request refused", requestLog(t, r.n))
				}
				if got := r.Fetch(t, "GET", levelsImage).Status; got != 503 {
					t.Errorf("the faulted read at the new level = %d, want the fault's 503", got)
				}
				if !slices.ContainsFunc(requestLog(t, r.n), func(q controller.LogEntry) bool {
					return q.Path == levelsImage && q.Status == 503 && q.Fault == "status"
				}) {
					t.Errorf("the request log at the new level %+v lacks the faulted read it answered", requestLog(t, r.n))
				}
			})
		t.Run("where the act fails, the requests that waited go on at the old level, sessions intact", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			addr := r.n.RedfishAddr().String()
			token := loginAt(t, addr, replayAccount)
			node.FailSnapshots(true)
			t.Cleanup(func() { node.FailSnapshots(false) })
			s := stopping(t, "redfish", "drain", "left", "barred")
			under := r.Later(t, "POST", reset, forceOff)
			nodetest.Within(t, s.At["redfish"])
			acted := levelLater(r.n, "b2")
			s.Draining(t)
			c, br := sent(t, addr, levelsImage, token)
			nodetest.Within(t, s.At["barred"])
			s.LetAll()
			if got := nodetest.Within(t, under); got/100 != 2 {
				t.Errorf("the ForceOff under way = %d, want it answered", got)
			}
			if got := nodetest.Within(t, acted); got != 500 {
				t.Errorf("the act whose snapshot failed = %d, want 500", got)
			}
			if code, body := readWhole(t, c, br); code != 200 || !strings.Contains(body, "IMG-ALPHA-STD-L1.bin") {
				t.Errorf("the request that waited = %d %.200s, want the old level's image read in its session", code, body)
			}
			node.FailSnapshots(false)
			offWithin(t, r)
		})
	})
}

func TestLevelCarries(t *testing.T) {
	t.Run("T-MODEL-326", func(t *testing.T) {
		t.Run("a BMC booting when the act comes boots on at the new level for the rest of its boot", func(t *testing.T) {
			m := machines.Named(t, "levels")
			r := modelServed(t, levelsRig(t))
			boot := bootOf(t, m, answerer.BMC)
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			r.clk.Advance(boot / 2)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			r.wantDropped(t, "GET", "/redfish/v1")
			r.clk.Advance(boot - boot/2 - time.Nanosecond)
			r.wantDropped(t, "GET", "/redfish/v1")
			r.clk.Advance(time.Nanosecond)
			if got := imageOf(t, r); got != "IMG-ALPHA-STD-L2.bin" {
				t.Errorf("once booted the image is %s, want L2", got)
			}
		})
		t.Run("a relayed controller down after a panic stays down at the new level until the operator resets it",
			func(t *testing.T) {
				m := machines.Named(t, "pair")
				const near = "/redfish/v1/UpdateService/FirmwareInventory/Near_0"
				r := modelServed(t, levelRig(t, "pair"))
				panicsOnce(t, 1, "near")
				if got := r.Fetch(t, "GET", near).Status; got != 503 {
					t.Fatalf("the near controller's panic answered %d, want 503", got)
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
				if got := r.Fetch(t, "GET", near).Status; got != 503 {
					t.Errorf("at the new level the near controller answers %d, want it down: 503", got)
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"near"}`)
				r.clk.Advance(bootOf(t, m, "near"))
				if got := r.Fetch(t, "GET", near).Status; got != 200 {
					t.Errorf("reset and booted, the near controller answers %d, want 200", got)
				}
			})
	})
}

func TestLevelOperator(t *testing.T) {
	t.Run("T-MODEL-331", func(t *testing.T) {
		t.Run("a second move waits for the first", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			s := stopping(t, "redfish", "drain")
			under := r.Later(t, "GET", "/redfish/v1")
			nodetest.Within(t, s.At["redfish"])
			first := levelLater(r.n, "b2")
			nodetest.Within(t, s.At["drain"])
			done := make(chan struct{})
			var second int
			go func() {
				defer close(done)
				second = <-levelLater(r.n, "b1")
			}()
			if !parked(t, done, "node.(*Node).level") {
				t.Error("a second move went on while the first waited for the requests under way")
			}
			s.LetAll()
			nodetest.Within(t, under)
			nodetest.Within(t, done)
			if got := nodetest.Within(t, first); got != 204 || second != 204 {
				t.Errorf("the moves = %d, %d, want 204 each", got, second)
			}
		})
		t.Run("a move waits for a request parked on node time, the operator's acts going on meanwhile", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "levels", machines.Replace("families/levels.yaml", "defaults:\n",
				"defaults:\n  queries:\n    all: {value: {status: 400, form: empty}, from: manual}\n"+
					"    allAfter: {value: 10s, from: manual}\n")))
			s := stopping(t, "drain")
			waiting := r.clk.Waiters()
			query := r.Later(t, "GET", levelsHost+"?$select=Id")
			testkit.Must(t, r.clk.BlockUntil(waiting+1, failsafe))
			acted := levelLater(r.n, "b2")
			nodetest.Within(t, s.At["drain"])
			adminWant(t, r.n, 200, "GET", "/admin/v1/status", "")
			adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"10s"}`)
			if got := nodetest.Within(t, query); got != 400 {
				t.Errorf("the query parked on the clock = %d, want its 400 once the clock passed its delay", got)
			}
			s.LetAll()
			if got := nodetest.Within(t, acted); got != 204 {
				t.Errorf("the act = %d, want 204", got)
			}
		})
	})
	t.Run("T-MODEL-334", func(t *testing.T) {
		const off = `{effect: power-off, outcome: deferred, until: host-reset}`
		rig := func(t *testing.T) *replay {
			t.Helper()
			return modelServed(t, levelRig(t, "levels", desyncing(levelsL1, off), desyncing(levelsL2, off)))
		}
		t.Run("an entry armed while a move takes the state is armed at the new level", func(t *testing.T) {
			r := rig(t)
			s := stopping(t, "saved")
			acted := levelLater(r.n, "b2")
			nodetest.Within(t, s.At["saved"])
			done := make(chan struct{})
			var sentErr error
			go func() {
				defer close(done)
				_, _, sentErr = nodetest.AdminSent(r.n, "POST", "/admin/v1/desync/arm",
					`{"controller":"bmc","effect":"power-off"}`)
			}()
			if !parked(t, done, "node.desyncs.at") {
				t.Error("an arm was made while the move held the state")
			}
			s.LetAll()
			nodetest.Within(t, done)
			testkit.Must(t, sentErr)
			if got := nodetest.Within(t, acted); got != 204 {
				t.Fatalf("the act = %d, want 204", got)
			}
			if got := desyncByName(t, r.n)["bmc"].Armed; len(got) != 1 {
				t.Errorf("at the new level the BMC holds %+v armed, want the entry armed during the move", got)
			}
		})
		t.Run("an advance asked while a move takes the state steps the clock after it", func(t *testing.T) {
			r := rig(t)
			s := stopping(t, "saved")
			acted := levelLater(r.n, "b2")
			nodetest.Within(t, s.At["saved"])
			done := make(chan struct{})
			var sentErr error
			go func() {
				defer close(done)
				_, _, sentErr = nodetest.AdminSent(r.n, "POST", "/admin/v1/clock/advance", `{"by":"10s"}`)
			}()
			if !parked(t, done, "node.acted.Advance") {
				t.Error("the clock stepped while the move held the state")
			}
			s.LetAll()
			nodetest.Within(t, done)
			testkit.Must(t, sentErr)
			if got := nodetest.Within(t, acted); got != 204 {
				t.Errorf("the act = %d, want 204", got)
			}
		})
	})
}

func TestLevelTimeout(t *testing.T) {
	t.Run("T-MODEL-333", func(t *testing.T) {
		t.Run("a session timeout set while a move waits for the requests under way reaches the new level", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			s := stopping(t, "redfish", "drain")
			under := r.Later(t, "GET", "/redfish/v1")
			nodetest.Within(t, s.At["redfish"])
			acted := levelLater(r.n, "b2")
			nodetest.Within(t, s.At["drain"])
			adminWant(t, r.n, 204, "PUT", "/admin/v1/controller/session-timeout", `{"seconds":45}`)
			s.LetAll()
			if got := nodetest.Within(t, under); got != 200 {
				t.Errorf("the read under way = %d, want it answered", got)
			}
			if got := nodetest.Within(t, acted); got != 204 {
				t.Fatalf("the act = %d, want 204", got)
			}
			token := loginAt(t, r.n.RedfishAddr().String(), replayAccount)
			r.clk.Advance(46 * time.Second)
			if got := redfishDo(t, r.n, "GET", levelsHost, "", "X-Auth-Token", token); got.Status != 401 {
				t.Errorf("a session made after the act is good at 46s = %d, want the timeout set during it, 45s", got.Status)
			}
		})
		t.Run("a session timeout set while a move takes the state waits for it, and reaches the new level", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			s := stopping(t, "saved")
			acted := levelLater(r.n, "b2")
			nodetest.Within(t, s.At["saved"])
			done := make(chan struct{})
			var sentErr error
			go func() {
				defer close(done)
				_, _, sentErr = nodetest.AdminSent(r.n, "PUT", "/admin/v1/controller/session-timeout", `{"seconds":45}`)
			}()
			if !parked(t, done, "node.(*Node).setTimeout") {
				t.Error("the session timeout was set while the move held the state")
			}
			s.LetAll()
			nodetest.Within(t, done)
			testkit.Must(t, sentErr)
			if got := nodetest.Within(t, acted); got != 204 {
				t.Fatalf("the act = %d, want 204", got)
			}
			token := loginAt(t, r.n.RedfishAddr().String(), replayAccount)
			r.clk.Advance(46 * time.Second)
			if got := redfishDo(t, r.n, "GET", levelsHost, "", "X-Auth-Token", token); got.Status != 401 {
				t.Errorf("a session made after the act is good at 46s = %d, want the timeout set during it, 45s", got.Status)
			}
		})
	})
}

// TestLevelMachine pins which machine the node runs across a level: a refused act keeps it, a taken one replaces it.
func TestLevelMachine(t *testing.T) {
	t.Run("a level refused by the steps keeps the machine", func(t *testing.T) {
		r := modelServed(t, stepsRigAt(t, "b1"))
		was := r.n.Machine()
		adminWant(t, r.n, 409, "POST", "/admin/v1/level", `{"bundle":"b3"}`, "bundle-not-followed")
		if r.n.Machine() != was {
			t.Error("the refused act replaced the node's machine")
		}
	})
	t.Run("the machine the node leaves is stopped, and the one it moves to runs", func(t *testing.T) {
		r := modelServed(t, levelsRig(t))
		was := r.n.Machine()
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		if _, more, _ := was.Events(0); more != nil {
			t.Error("the machine the node left still hands out events")
		}
		if now := r.n.Machine(); now == was {
			t.Error("the node still runs the machine it was moved from")
		} else if _, more, _ := now.Events(0); more == nil {
			t.Error("the machine the node moved to is stopped")
		}
	})
}
