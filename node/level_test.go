// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/testing/admitted"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// levelsRig is the levels machine modelled on b1, its roost's bundles one act away.
func levelsRig(t *testing.T) rig { return levelRig(t, "levels") }

// levelRig is the machine named modelled on b1, its roost's bundles one act away; of a copy of the test roost with
// changes made, where any are given.
func levelRig(t *testing.T, name string, changes ...machines.Change) rig {
	t.Helper()
	m := machines.Named(t, name)
	if len(changes) > 0 {
		ms, err := machines.Of(machines.Crafted(t, changes...))
		testkit.Must(t, err)
		m = ms[slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == name })]
	}
	cfg := modelledCfg(t, m, "b1")
	cfg.Level = admitted.LevelIn(t, m.Roost, admission.Request{Platform: m.Machine.Platform})
	cfg.Seed = []byte("level")
	return cfg
}

// imageOf is the version the machine's image resource shows.
func imageOf(t *testing.T, r *replay) string {
	t.Helper()
	got := r.fetch(t, "GET", levelsImage)
	var body struct{ Version string }
	if got.Status != 200 || json.Unmarshal(got.Body, &body) != nil {
		t.Fatalf("GET %s = %d %q, want the image", levelsImage, got.Status, got.Body)
	}
	return body.Version
}
