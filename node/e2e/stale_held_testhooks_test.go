// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"maps"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/machines"
)

func TestStaleTaskRunning(t *testing.T) {
	r := phasedNode(t, "", "", machines.Replace(phasedSet, "capabilities:\n", "capabilities:\n"+staleLife))
	at, _ := wire.Get(pushImage(t, r, imageGood).Headers, "Location")
	runOf(t, r, controller.RunRunning, controller.PhaseVerify)
	was := r.fetch(t, "GET", at)
	wantSet(t, r.n, "stale", "")
	r.clk.Advance(verifyTime)
	runOf(t, r, controller.RunRunning, controller.PhaseApply)
	if got := r.fetch(t, "GET", at); got.Status != 200 || !bytes.Equal(got.Body, was.Body) {
		t.Errorf("a stale surface reads the Task as %d %s, want the %s it held", got.Status, got.Body, was.Body)
	}
	wantSet(t, r.n, "up", "")
	if got := r.fetch(t, "GET", at); got.Status != 200 || bytes.Equal(got.Body, was.Body) {
		t.Errorf("a surface set up reads the Task as %d %s, want it in its next phase", got.Status, got.Body)
	}
}

// A reset has a controller draw its seeded tags anew, so a body that a stale surface holds would change its tag.
func TestStaleTagSeed(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "relay")
	id, path := m.RelayID(t), m.Path("PortMetrics", 0)
	cfg := staleRig(t, m, staleLife, "")
	cfg.Profiles = profiledAs(cfg.Profiles, m.Machine.Family, func(p *profile.Profile) {
		p.Relays = maps.Clone(p.Relays)
		rl := p.Relays[id]
		rl.Bodies.ETag = manual(profile.ETag{Digits: 12, Seeded: true})
		p.Relays[id] = rl
	})
	r := modelServed(t, cfg)
	r.clk.Advance(bootOf(t, m, answerer.ID(id))) // by which the counters have moved from the capture's
	was := r.fetch(t, "GET", path)
	seen, _ := wire.Get(was.Headers, "ETag")
	wantSet(t, r.n, "stale", "")
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"`+id+`"}`)
	r.clk.Advance(bootOf(t, m, answerer.ID(id)))
	got := r.fetch(t, "GET", path)
	if now, _ := wire.Get(got.Headers, "ETag"); seen == "" || now != seen || !bytes.Equal(got.Body, was.Body) {
		t.Errorf("after the relayed controller's reset a stale surface serves %s under %s, want the %s under %s it held",
			got.Body, now, was.Body, seen)
	}
}
