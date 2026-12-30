// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/machine/software"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

// softwareRig is the levels machine's settings with a host whose software is a shell script.
func softwareRig(t *testing.T, script string) rig {
	t.Helper()
	cfg := levelsRig(t)
	cfg.HostProgram = filepath.Join(t.TempDir(), "software")
	//nolint:gosec // it is to be run
	if err := os.WriteFile(cfg.HostProgram, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// wantWritten waits until all that the host wrote to its console is want.
func wantWritten(t *testing.T, r *replay, want string) {
	t.Helper()
	for {
		b, _, more := r.n.modelNow().m.Output(theComputer, 0)
		if string(b) == want {
			return
		}
		if !strings.HasPrefix(want, string(b)) {
			t.Fatalf("the host wrote %q, want %q", b, want)
		}
		nodetest.Within(t, more)
	}
}

// powerSettles waits until the computer's power is want, with the time of the platform's own delays passed.
func powerSettles(t *testing.T, r *replay, want string) {
	t.Helper()
	m := r.n.modelNow().m
	for {
		_, more, _ := m.Events(m.View().Seq())
		got, _ := m.View().Value(statekey.Region(theComputer, statekey.PowerRegion))
		if got.Text == want {
			return
		}
		if got.Text != statekey.PowerOn && got.Text != statekey.PowerOff {
			r.clk.Advance(time.Hour)
			continue
		}
		nodetest.Within(t, more)
	}
}

// crashLog is a node's log that tells of each crash of the host's software, which the node lists first.
type crashLog chan<- struct{}

func (c crashLog) Write(b []byte) (int, error) {
	if strings.Contains(string(b), "crashed, and the computer stays on: status 3") {
		c <- struct{}{}
	}
	return len(b), nil
}

// crashServed serves cfg's node, and gives a word for each crash of its host's software.
func crashServed(t *testing.T, cfg rig) (*replay, <-chan struct{}) {
	t.Helper()
	crashed := make(chan struct{}, 2)
	res, err := cfg.Resolved(t)
	if err != nil {
		t.Fatal(err)
	}
	c, clk := cfg.config(), clock.NewDriven(epoch)
	c.Log = crashLog(crashed)
	n, err := New(res, c, clk)
	if err != nil {
		t.Fatal(err)
	}
	nodetest.Serving(t, n)
	return &replay{n: n, clk: clk}, crashed
}

func TestHostProgram(t *testing.T) {
	t.Parallel()
	const stays = "trap 'echo bye; exit 0' TERM; echo node $TYTO_NODE $TYTO_COMPUTER; while :; do sleep 1000 & wait; done"
	const up = "node 1 " + theComputer + "\n"
	const act = "/admin/v1/machine/"
	t.Run("T-HOST-090", func(t *testing.T) {
		r := modelServed(t, softwareRig(t, stays))
		wantWritten(t, r, up)
		adminWant(t, r.n, 204, "POST", act+"button", hostBody)
		powerSettles(t, r, statekey.PowerOff)
		wantWritten(t, r, up+"bye\n")
		adminWant(t, r.n, 204, "POST", act+"button", hostBody)
		powerSettles(t, r, statekey.PowerOn)
		r.clk.Advance(time.Hour)
		wantWritten(t, r, up+"bye\n"+up)
		if f := r.n.Validity().Failures; len(f) != 0 {
			t.Errorf("the failures are %+v, want none", f)
		}
	})
	t.Run("T-HOST-091", func(t *testing.T) {
		r, crashed := crashServed(t, softwareRig(t, "echo up; exit 3"))
		wantWritten(t, r, "up\n")
		nodetest.Within(t, crashed)
		f := r.n.Validity().Failures
		if len(f) != 1 || f[0].Kind != operator.KindHost || f[0].Unit != theComputer {
			t.Fatalf("the failures are %+v, want the host's crash", f)
		}
		powerSettles(t, r, statekey.PowerOn)
		adminWant(t, r.n, 204, "POST", act+"reset-button", hostBody)
		r.clk.Advance(time.Hour)
		wantWritten(t, r, "up\nup\n")
	})
	t.Run("T-HOST-092", func(t *testing.T) {
		r := modelServed(t, softwareRig(t, stays))
		wantWritten(t, r, up)
		adminWant(t, r.n, 409, "GET", "/admin/v1/snapshot", "", "host-on")
		adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"1s"}`)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		adminWant(t, r.n, 204, "POST", act+"button", hostBody)
		powerSettles(t, r, statekey.PowerOff)
		wantWritten(t, r, up+"bye\n")
		adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
	})
}

func TestHostProgramRefused(t *testing.T) {
	start := func(t *testing.T, cfg rig, want ...error) {
		t.Helper()
		_, err := cfg.New(t, clock.NewDriven(epoch))
		for _, w := range want {
			if !errors.Is(err, w) {
				t.Errorf("the start = %v, want %v", err, w)
			}
		}
	}
	t.Run("a program that is not there", func(t *testing.T) {
		cfg := softwareRig(t, "")
		cfg.HostProgram += "-absent"
		start(t, cfg, ErrHost, software.ErrProgram)
	})
	t.Run("a program and a virtual machine", func(t *testing.T) {
		cfg := softwareRig(t, "")
		cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program"}, Directory: t.TempDir()}
		start(t, cfg, ErrConfig)
	})
	t.Run("a node that is not modelled", func(t *testing.T) {
		cfg := capturedCfg(t, machines.Named(t, "levels"))
		cfg.HostProgram = softwareRig(t, "").HostProgram
		start(t, cfg, ErrNoHost)
	})
}
