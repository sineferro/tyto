// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

const imageL1 = "IMG-ALPHA-STD-L1.bin"

const imageL3 = "IMG-ALPHA-STD-L3.bin"

// settledBy serves cfg with node 1's watcher held as it waits for the machine, so that only the operator's call itself
// can move the node.
func settledBy(t *testing.T, cfg rig) (*replay, watch, func()) {
	t.Helper()
	w, _, release := watched(t, "watching")
	r := modelServed(t, cfg)
	nodetest.Within(t, w.held)
	return r, w, release
}

// activate makes version the active image of the levels machine, as an operator's firmware act does.
func activate(t *testing.T, r *replay, version string) {
	t.Helper()
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
		fmt.Sprintf(`{"component":"bmc","firmware":"image","slot":"active","version":%q}`, version))
}

// activeOf is the version the node's machine holds in the active slot of firmware of component.
func activeOf(n *node.Node, component, firmware string) string {
	v, _ := n.Machine().View().Value(statekey.Slot(component, firmware, statekey.Active))
	return v.Text
}

// parkedRig is the levels machine whose queries are each answered an hour of node time after they come.
func parkedRig(t *testing.T) rig {
	return levelRig(t, "levels", machines.Replace("families/levels.yaml", "defaults:\n",
		"defaults:\n  queries:\n    all: {value: {status: 400, form: empty}, from: manual}\n"+
			"    allAfter: {value: 1h, from: manual}\n"))
}

// parkedQuery sends a query that waits on the node clock, and gives its status once answered.
func parkedQuery(t *testing.T, r *replay) <-chan int {
	t.Helper()
	waiting := r.clk.Waiters()
	query := r.Later(t, "GET", levelsHost+"?$select=Id")
	testkit.Must(t, r.clk.BlockUntil(waiting+1, failsafe))
	return query
}

// operatorLater sends body to the operator's path, and gives the status it answered: 0 for none.
func operatorLater(n *node.Node, path, body string) <-chan int {
	got := make(chan int, 1)
	go func() {
		code, _, _ := nodetest.AdminSent(n, "POST", path, body)
		got <- code
	}()
	return got
}

func TestSelfLevel(t *testing.T) {
	t.Run("an operator's act that makes a slot active is answered with the node at the bundle stating it", func(t *testing.T) {
		r, w, release := settledBy(t, levelsRig(t))
		defer release()
		activate(t, r, imageL2)
		if at := r.n.Bundle(); at != "b2" {
			t.Errorf("the node is at %s as the act is answered, want b2", at)
		}
		nodetest.Within(t, w.decided)
		if got := imageOf(t, r); got != imageL2 {
			t.Errorf("the image resource shows %s, want L2", got)
		}
		if rows := uncovered(t, r); len(rows) != 0 {
			t.Errorf("status holds %+v at a level a bundle states, want no row", rows)
		}
	})
	t.Run("the operator's controller reset that realises a staged image is answered with the node moved", func(t *testing.T) {
		r, _, release := settledBy(t, levelsRig(t))
		defer release()
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
			fmt.Sprintf(`{"component":"bmc","firmware":"image","slot":"pending","version":%q}`, imageL2))
		if at := r.n.Bundle(); at != "b1" {
			t.Fatalf("a staged image moved the node to %s, want b1", at)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		if at := r.n.Bundle(); at != "b2" {
			t.Errorf("the node is at %s as the reset is answered, want b2", at)
		}
	})
	t.Run("an advance whose scheduled act makes a slot active is answered with the node moved", func(t *testing.T) {
		r, _, release := settledBy(t, levelsRig(t))
		defer release()
		scheduled(t, r.n, "1m", "machine-firmware",
			fmt.Sprintf(`{"component":"bmc","firmware":"image","slot":"active","version":%q}`, imageL2))
		advancedBy(t, r.n, "2m")
		if at := r.n.Bundle(); at != "b2" {
			t.Errorf("the node is at %s as the advance is answered, want b2", at)
		}
	})
	t.Run("a change the machine makes outside an operator's act is taken by the node's own watch", func(t *testing.T) {
		w, _, release := watched(t, "")
		defer release()
		r := modelServed(t, levelsRig(t))
		written(t, r.n, imageL2)
		nodetest.Within(t, w.decided)
		if at := r.n.Bundle(); at != "b2" {
			t.Errorf("the node is at %s after its machine's image became L2's, want b2", at)
		}
	})
	t.Run("a change made before the watch begins is taken as it begins", func(t *testing.T) {
		w, _, release := watched(t, "watch")
		defer release()
		r := modelServed(t, levelsRig(t))
		nodetest.Within(t, w.held)
		written(t, r.n, imageL2)
		release()
		nodetest.Within(t, w.decided)
		if at := r.n.Bundle(); at != "b2" {
			t.Errorf("the node is at %s after a change made before the watch began, want b2", at)
		}
	})
	t.Run("the watch goes on past a move it makes itself as it takes up another's machine", func(t *testing.T) {
		w, _, release := watched(t, "watching")
		defer release()
		r := modelServed(t, levelsRig(t))
		nodetest.Within(t, w.held)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		written(t, r.n, imageL3) // lands before the watch takes up the new level's machine
		for len(w.decided) > 0 {
			<-w.decided
		}
		release()
		for r.n.Bundle() != "b3" {
			nodetest.Within(t, w.decided)
		}
		written(t, r.n, imageL2)
		for r.n.Bundle() != "b2" {
			nodetest.Within(t, w.decided)
		}
	})
	t.Run("the firmware steps never judge a move the slots make", func(t *testing.T) {
		r, _, release := settledBy(t, levelsRig(t))
		defer release()
		activate(t, r, imageL3)
		if at := r.n.Bundle(); at != "b3" {
			t.Errorf("the node is at %s after its image became L3's, which the steps do not let follow b1, want b3", at)
		}
	})
	t.Run("a restore is answered with the node at the bundle the restored slots state", func(t *testing.T) {
		r, _, release := settledBy(t, levelsRig(t))
		defer release()
		activate(t, r, imageL2)
		snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
		activate(t, r, imageL1)
		if at := r.n.Bundle(); at != "b1" {
			t.Fatalf("the node is at %s, want b1", at)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		if at := r.n.Bundle(); at != "b2" {
			t.Errorf("the node is at %s as the restore of a b2 snapshot is answered, want b2", at)
		}
	})
	t.Run("a restore is answered with status saying whether one bundle states the restored slots", func(t *testing.T) {
		r, _, release := settledBy(t, levelRig(t, "levels",
			machines.Replace("platforms/"+machines.Named(t, "levels").Machine.Platform+"/bundles/b3.yaml", imageL3, imageL2)))
		defer release()
		held := func(what, bundle string, rows int) {
			t.Helper()
			if at, got := r.n.Bundle(), uncovered(t, r); at != bundle || len(got) != rows {
				t.Errorf("%s: the node is at %s with the rows %+v, want %s and %d", what, at, got, bundle, rows)
			}
		}
		snaps := map[string]string{}
		for _, version := range []string{"IMG-NOWHERE.bin", imageL2, imageL1} {
			activate(t, r, version)
			snaps[version] = snapshotOf(t, r.n)
		}
		restore := func(version string) { adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snaps[version]) }
		restore("IMG-NOWHERE.bin")
		held("an image of no bundle", "b1", 1)
		restore(imageL1)
		held("the image of the node's bundle", "b1", 0)
		restore(imageL2)
		held("an image of two other bundles", "b1", 1)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		held("a level that another bundle states too", "b2", 1)
		restore(imageL1)
		held("the image of another bundle alone", "b1", 0)
	})
	t.Run("T-MODEL-373", func(t *testing.T) {
		t.Run("a pushed image and the controller's own reset take the node to that image's level", func(t *testing.T) {
			w, _, release := watched(t, "")
			defer release()
			r := modelServed(t, levelRig(t, "uplevels"))
			image := "tyto-synthetic-image-A"
			req := r.Request("POST", "/redfish/v1/UpdateService/update", r.Extra)
			req.Headers = append(req.Headers, wire.Header{Name: "Content-Type", Value: "application/octet-stream"},
				wire.Header{Name: "Content-Length", Value: fmt.Sprint(len(image))})
			req.Body = []byte(image)
			if got := r.Send(t, req); got.Status != 202 {
				t.Fatalf("the push = %d %.200s, want 202", got.Status, got.Body)
			}
			if at, got := r.n.Bundle(), imageOf(t, r); at != "b1" || got != imageL1 {
				t.Fatalf("a pending image left the node at %s showing %s, want b1 and L1", at, got)
			}
			reset := r.n.Machine().Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: "bmc"},
				Act: machine.Reset{Target: "bmc", Class: machine.ControllerReset}})
			if reset.Outcome != machine.Applied {
				t.Fatalf("the controller's reset was %+v, want applied", reset)
			}
			for r.n.Bundle() != "b2" {
				nodetest.Within(t, w.decided)
			}
			if got := imageOf(t, r); got != imageL2 {
				t.Errorf("after the reset the image shows %s, want L2", got)
			}
		})
	})
	t.Run("T-MODEL-372", func(t *testing.T) {
		t.Run("a version no bundle states: the node stays, and status names what the machine holds", func(t *testing.T) {
			r, w, release := settledBy(t, levelsRig(t))
			defer release()
			if rows := uncovered(t, r); len(rows) != 0 {
				t.Fatalf("status holds %+v at the start, want no row", rows)
			}
			activate(t, r, "IMG-NOWHERE.bin")
			nodetest.Within(t, w.decided)
			if at, lives := r.n.Bundle(), r.n.Lives(); at != "b1" || lives != 0 {
				t.Errorf("the node is at %s after %d moves, want b1 and none", at, lives)
			}
			if rows := uncovered(t, r); len(rows) != 1 || rows[0].Controller != "node" ||
				rows[0].Key != "bmc.image IMG-NOWHERE.bin" || rows[0].Why == moveFailed {
				t.Errorf("status rows = %+v, want one for the node naming the image it holds", rows)
			}
		})
		t.Run("two bundles that match: the node stays, and status says so", func(t *testing.T) {
			m := machines.Named(t, "levels")
			r, w, release := settledBy(t, levelRig(t, "levels",
				machines.Replace("platforms/"+m.Machine.Platform+"/bundles/b3.yaml", imageL3, imageL2)))
			defer release()
			activate(t, r, imageL2)
			nodetest.Within(t, w.decided)
			if at, lives := r.n.Bundle(), r.n.Lives(); at != "b1" || lives != 0 {
				t.Errorf("the node is at %s after %d moves, want b1 and none", at, lives)
			}
			if rows := uncovered(t, r); len(rows) != 1 {
				t.Errorf("status rows = %+v, want one", rows)
			}
		})
		t.Run("two bundles that match, one of them the node's own: the node stays, and status says so", func(t *testing.T) {
			m := machines.Named(t, "levels")
			r, _, release := settledBy(t, levelRig(t, "levels",
				machines.Replace("platforms/"+m.Machine.Platform+"/bundles/b3.yaml", imageL3, imageL2)))
			defer release()
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if at, lives := r.n.Bundle(), r.n.Lives(); at != "b2" || lives != 1 {
				t.Errorf("the node is at %s after %d moves, want b2 after the act's one", at, lives)
			}
			if rows := uncovered(t, r); len(rows) != 1 {
				t.Errorf("status rows = %+v, want one", rows)
			}
		})
		t.Run("the row goes when the slots match one bundle again, and a match of the level the node is at moves nothing",
			func(t *testing.T) {
				r, _, release := settledBy(t, levelsRig(t))
				defer release()
				activate(t, r, "IMG-NOWHERE.bin")
				activate(t, r, imageL1)
				if rows := uncovered(t, r); len(rows) != 0 {
					t.Errorf("status holds %+v after the slots match the node's bundle, want no row", rows)
				}
				if at, lives := r.n.Bundle(), r.n.Lives(); at != "b1" || lives != 0 {
					t.Errorf("the node is at %s after %d moves, want b1 and none", at, lives)
				}
			})
		t.Run("a platform whose bundles state no version has nothing to match: no move and no row", func(t *testing.T) {
			r, w, release := settledBy(t, levelRig(t, "update"))
			defer release()
			activate(t, r, "IMG-NOWHERE.bin")
			nodetest.Within(t, w.decided)
			if rows := uncovered(t, r); len(rows) != 0 {
				t.Errorf("status holds %+v, want no row where no bundle states a version", rows)
			}
		})
	})
	t.Run("the operator's level act", func(t *testing.T) {
		t.Run("leaves the slots the bundle states, so a firmware no bundle states made active later moves nothing",
			func(t *testing.T) {
				r := modelServed(t, levelRig(t, "uplevels"))
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
				if got := activeOf(r.n, "bmc", "image"); got != imageL2 {
					t.Errorf("the BMC image after the act is %s, want L2's, which b2 states", got)
				}
				if rows := uncovered(t, r); len(rows) != 0 {
					t.Errorf("status holds %+v after the act, want no row", rows)
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
					`{"component":"bios","firmware":"fw","slot":"active","version":"3.1"}`)
				if at := r.n.Bundle(); at != "b2" {
					t.Errorf("the node is at %s after a BIOS image was made active, want b2", at)
				}
			})
		t.Run("is followed by the slots a later change makes", func(t *testing.T) {
			r, _, release := settledBy(t, levelsRig(t))
			defer release()
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			activate(t, r, imageL3)
			if at, lives := r.n.Bundle(), r.n.Lives(); at != "b3" || lives != 2 {
				t.Errorf("the node is at %s after %d moves, want b3 after the act's and one more", at, lives)
			}
		})
	})
	t.Run("T-MODEL-375", func(t *testing.T) {
		t.Run("a change that lands while a move drains is taken once the move is done, once", func(t *testing.T) {
			w, s, release := watched(t, "", "redfish", "drain")
			defer release()
			defer s.LetAll() // before the node stops: the cleanup watched registers runs after the node's
			r := modelServed(t, levelsRig(t))
			under := r.Later(t, "GET", levelsImage)
			nodetest.Within(t, s.At["redfish"])
			written(t, r.n, imageL2)
			nodetest.Within(t, s.At["drain"])
			written(t, r.n, imageL3)
			s.LetAll()
			nodetest.Within(t, under)
			for r.n.Bundle() != "b3" {
				nodetest.Within(t, w.decided)
			}
			if lives := r.n.Lives(); lives != 2 {
				t.Errorf("the node made %d moves to b3, want two", lives)
			}
		})
	})
	t.Run("operator calls go on while a self-levelling waits on a query parked on the node clock", func(t *testing.T) {
		w, s, release := watched(t, "", "drain")
		defer release()
		defer s.LetAll()
		r := modelServed(t, parkedRig(t))
		query := parkedQuery(t, r)
		act := operatorLater(r.n, "/admin/v1/machine/firmware",
			fmt.Sprintf(`{"component":"bmc","firmware":"image","slot":"active","version":%q}`, imageL2))
		nodetest.Within(t, s.At["drain"])
		s.LetAll()
		if got := nodetest.Within(t, advanceLater(r.n, "1s")); got != 200 {
			t.Errorf("an advance short of the query = %d, want 200", got)
		}
		if got := nodetest.Within(t, operatorLater(r.n, "/admin/v1/machine/firmware",
			`{"component":"bmc","firmware":"image","slot":"pending","version":"IMG-NEXT.bin"}`)); got != 204 {
			t.Errorf("an act that makes no slot active = %d, want 204", got)
		}
		if got := nodetest.Within(t, operatorLater(r.n, "/admin/v1/machine/firmware",
			fmt.Sprintf(`{"component":"bmc","firmware":"image","slot":"active","version":%q}`, imageL3))); got != 204 {
			t.Errorf("an act that makes another image active = %d, want 204 while the move waits", got)
		}
		if got := nodetest.Within(t, advanceLater(r.n, "1h")); got != 200 {
			t.Errorf("the advance past the query = %d, want 200", got)
		}
		if got := nodetest.Within(t, query); got != 400 {
			t.Errorf("the parked query = %d, want its 400", got)
		}
		if got := nodetest.Within(t, act); got != 204 {
			t.Errorf("the act = %d, want 204 once its move took the query", got)
		}
		for r.n.Bundle() != "b3" {
			nodetest.Within(t, w.decided)
		}
	})
	t.Run("an act that makes no slot active is not held by a move under way", func(t *testing.T) {
		cfg := levelsRig(t)
		resolve, resolving, let := cfg.Level, make(chan struct{}), make(chan struct{})
		cfg.Level = func(bundle string) (*admission.Resolved, error) {
			close(resolving)
			<-let
			return resolve(bundle)
		}
		free := sync.OnceFunc(func() { close(let) })
		defer free()
		w, _, release := watched(t, "")
		defer release()
		r := modelServed(t, cfg)
		written(t, r.n, imageL2)
		nodetest.Within(t, resolving)
		if got := nodetest.Within(t, operatorLater(r.n, "/admin/v1/machine/firmware",
			`{"component":"bmc","firmware":"image","slot":"pending","version":"IMG-NEXT.bin"}`)); got != 204 {
			t.Errorf("the act = %d, want 204 while the move resolves its level", got)
		}
		free()
		for r.n.Bundle() != "b2" {
			nodetest.Within(t, w.decided)
		}
	})
	t.Run("a scheduled image and reset fired inside an advance never hold it on a parked query", func(t *testing.T) {
		w, _, release := watched(t, "")
		defer release()
		r := modelServed(t, parkedRig(t))
		scheduled(t, r.n, "1s", "machine-firmware",
			fmt.Sprintf(`{"component":"bmc","firmware":"image","slot":"pending","version":%q}`, imageL2))
		scheduled(t, r.n, "2s", "controller-reset", `{"controller":"bmc"}`)
		query := parkedQuery(t, r)
		if got := nodetest.Within(t, advanceLater(r.n, "2h")); got != 200 {
			t.Errorf("the advance = %d, want 200", got)
		}
		if got := nodetest.Within(t, query); got != 400 {
			t.Errorf("the parked query = %d, want its 400", got)
		}
		for r.n.Bundle() != "b2" {
			nodetest.Within(t, w.decided)
		}
	})
	t.Run("a move that fails", func(t *testing.T) {
		t.Run("leaves the node where it is with the row, and is not tried again until the slots change", func(t *testing.T) {
			r, w, release := settledBy(t, levelsRig(t))
			defer release()
			node.FailSnapshots(true)
			t.Cleanup(func() { node.FailSnapshots(false) })
			activate(t, r, imageL2)
			for range 3 {
				advancedBy(t, r.n, "1s")
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
					`{"component":"bmc","firmware":"image","slot":"pending","version":"IMG-NEXT.bin"}`)
			}
			if at, tries := r.n.Bundle(), len(w.decided); at != "b1" || tries != 1 {
				t.Errorf("the node is at %s after %d tries, want b1 after one", at, tries)
			}
			if rows := uncovered(t, r); len(rows) != 1 || rows[0].Key != "bmc.image "+imageL2 || rows[0].Why != moveFailed {
				t.Errorf("status rows = %+v, want one that says the move to the image the machine holds failed", rows)
			}
			node.FailSnapshots(false)
			activate(t, r, imageL3)
			if at := r.n.Bundle(); at != "b3" {
				t.Errorf("the node is at %s once the slots changed again, want b3", at)
			}
			if rows := uncovered(t, r); len(rows) != 0 {
				t.Errorf("status holds %+v once a move succeeded, want no row", rows)
			}
		})
		t.Run("for a refusal of the level is not tried again until the slots change", func(t *testing.T) {
			cfg, log := levelsRig(t), &guardedBuffer{}
			cfg.Log = log
			resolve, failing := cfg.Level, &atomic.Bool{}
			failing.Store(true)
			cfg.Level = func(bundle string) (*admission.Resolved, error) {
				if failing.Load() {
					return nil, errors.New("test: the level does not resolve")
				}
				return resolve(bundle)
			}
			r, _, release := settledBy(t, cfg)
			defer release()
			activate(t, r, imageL2)
			if !strings.Contains(log.String(), "self-levelling to b2 failed: test: the level does not resolve\n") {
				t.Errorf("the log is %q, want the bundle and the cause", log.String())
			}
			failing.Store(false)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
				`{"component":"bmc","firmware":"image","slot":"pending","version":"IMG-NEXT.bin"}`)
			if at := r.n.Bundle(); at != "b1" {
				t.Errorf("the node is at %s after an act that changed no slot, want b1", at)
			}
			activate(t, r, imageL3)
			if at := r.n.Bundle(); at != "b3" {
				t.Errorf("the node is at %s after the slots changed, want b3", at)
			}
		})
		t.Run("for a refusal of the level is not tried again when the controllers restart", func(t *testing.T) {
			cfg := levelsRig(t)
			resolve, failing := cfg.Level, &atomic.Bool{}
			failing.Store(true)
			cfg.Level = func(bundle string) (*admission.Resolved, error) {
				if failing.Load() {
					return nil, errors.New("test: the level does not resolve")
				}
				return resolve(bundle)
			}
			held, let, restarted, watching := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			var once, after, again atomic.Bool
			faulting(t, func(node int, unit string) {
				switch {
				case node != 1:
				case unit == "redfish" && once.CompareAndSwap(false, true):
					close(held)
					<-let
					panic("a bug in the redfish")
				case unit == "restart" && after.CompareAndSwap(false, true):
					close(restarted)
				case unit == "watching" && after.Load() && again.CompareAndSwap(false, true):
					close(watching)
				}
			})
			r := modelServed(t, cfg)
			free := sync.OnceFunc(func() { close(let) })
			defer free()
			activate(t, r, imageL2)
			failing.Store(false)
			under := r.Later(t, "GET", "/redfish/v1")
			nodetest.Within(t, held)
			free()
			nodetest.Within(t, under)
			nodetest.Within(t, restarted)
			nodetest.Within(t, watching)
			if at := r.n.Bundle(); at != "b1" {
				t.Errorf("the node is at %s after a restart, want b1: a refused move was taken again", at)
			}
		})
		t.Run("for a crash is tried again once the controllers restart", func(t *testing.T) {
			held, let, draining := make(chan struct{}), make(chan struct{}), make(chan struct{})
			decided := make(chan struct{}, 64)
			var once, drained atomic.Bool
			var served atomic.Pointer[replay]
			var failed atomic.Pointer[operator.Validity]
			faulting(t, func(node int, unit string) {
				switch {
				case node != 1:
				case unit == "redfish" && once.CompareAndSwap(false, true):
					close(held)
					<-let
					panic("a bug in the redfish")
				case unit == "drain" && drained.CompareAndSwap(false, true):
					close(draining)
				case unit == "self-levelled":
					if r := served.Load(); r != nil {
						v := r.n.Validity()
						failed.CompareAndSwap(nil, &v)
					}
					decided <- struct{}{}
				}
			})
			r := modelServed(t, levelsRig(t))
			served.Store(r)
			free := sync.OnceFunc(func() { close(let) })
			defer free()
			under := r.Later(t, "GET", "/redfish/v1")
			nodetest.Within(t, held)
			written(t, r.n, imageL2)
			nodetest.Within(t, draining)
			free()
			nodetest.Within(t, under)
			for r.n.Bundle() != "b2" {
				nodetest.Within(t, decided)
			}
			if rows := failed.Load().Unvalidated; len(rows) != 1 || rows[0].Why != moveFailed {
				t.Errorf("status rows as the move failed = %+v, want one that says so", rows)
			}
		})
	})
	t.Run("a node shut down while its self-levelling waits on a query moves no more", func(t *testing.T) {
		cfg := parkedRig(t)
		clk := clock.NewDriven(epoch)
		n, err := cfg.New(t, clk)
		testkit.Must(t, err)
		s := stopping(t, "drain")
		ctx, cancel := context.WithCancel(context.Background())
		served := make(chan error, 1)
		go func() { served <- n.Serve(ctx) }()
		r := &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n, clk: clk, store: cfg.Capture}
		query := parkedQuery(t, r)
		written(t, n, imageL2)
		nodetest.Within(t, s.At["drain"])
		cancel()
		s.LetAll()
		testkit.Must(t, nodetest.Within(t, served))
		nodetest.Within(t, query)
		if at := n.Bundle(); at != "b1" {
			t.Errorf("the node shut down is at %s, want b1", at)
		}
	})
	t.Run("self-levelling, level acts, firmware acts and requests together settle and never hang", func(t *testing.T) {
		r := modelServed(t, levelsRig(t))
		var wg sync.WaitGroup
		versions := []string{imageL3, imageL2, "IMG-NOWHERE.bin", imageL1}
		reads := make([]<-chan int, len(versions))
		for i, v := range versions {
			wg.Go(func() {
				if code, _ := adminSend(t, r.n, "POST", "/admin/v1/machine/firmware",
					fmt.Sprintf(`{"component":"bmc","firmware":"image","slot":"active","version":%q}`, v)); code != 204 {
					t.Errorf("the firmware act = %d, want 204", code)
				}
				adminSend(t, r.n, "POST", "/admin/v1/level", fmt.Sprintf(`{"bundle":"b%d"}`, i%3+1))
				reads[i] = r.Later(t, "GET", levelsHost) // answered or cut by a move, as it falls
			})
		}
		nodetest.Joined(t, &wg)
		for _, read := range reads {
			nodetest.Within(t, read)
		}
		activate(t, r, "IMG-NOWHERE.bin")
		activate(t, r, imageL2)
		if at := r.n.Bundle(); at != "b2" {
			t.Errorf("the node is at %s once its image is made L2's, want b2", at)
		}
		if got := imageOf(t, r); got != imageL2 {
			t.Errorf("the image resource shows %s, want L2", got)
		}
	})
}
