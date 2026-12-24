// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestForwarded(t *testing.T) {
	r := newRig(t)
	cfg := r.config(recipe(20 * time.Second))
	cfg.Forwards = []int{22}
	c := r.openWith(cfg)
	want := filepath.Join(r.dir, "22.sock")
	if got := c.forwardOf(22); got == nil || got.Network() != "unix" || got.String() != want {
		t.Errorf("port 22 is forwarded from %v, want %s", got, want)
	}
	if got := c.forwardOf(443); got == nil || got.String() != c.Addr().String() {
		t.Errorf("port 443 is forwarded from %v", got)
	}
	if got := c.forwardOf(80); got != nil {
		t.Errorf("a port that was not asked for is forwarded from %v", got)
	}
	if !slices.ContainsFunc(c.args, func(a string) bool { return strings.Contains(a, "hostfwd=unix:"+want+"-:22") }) {
		t.Errorf("the emulator is not given the forward: %q", c.args)
	}
}
