// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/guest"
)

// operating runs e's act with body, and gives its status once it returns.
func operating(e *engine, act, body string) <-chan int {
	done := make(chan int, 1)
	go func() {
		code, _, err := e.Operate(context.Background(), act, []byte(body))
		if err != nil {
			code = -1
		}
		done <- code
	}()
	return done
}

// answered requires the act to have returned with the status want.
func answered(t *testing.T, done <-chan int, want int, why string) {
	t.Helper()
	failsafe := time.NewTimer(5 * time.Second)
	defer failsafe.Stop()
	select {
	case code := <-done:
		if code != want {
			t.Errorf("the act answered %d %s, want %d", code, why, want)
		}
	case <-failsafe.C:
		t.Fatalf("the act had not returned %s", why)
	}
}

// On a VM, a scenario that takes an act the node does not offer is not applicable before it starts, an operator's advance
// of the clock waits out its length, and a wait's waits for the machine to come to rest, for no longer.
func TestVMHost(t *testing.T) {
	t.Run("T-HOST-072", func(t *testing.T) {
		t.Run("the wait for the machine's rest", waitsForRest)
		t.Run("the advances", advances)
		t.Run("the run", runOnVM)
	})
}

// advances is the advance of the clock on a node whose clock is real: an operator's waits out its length, a wait's waits
// for the machine's rest.
func advances(t *testing.T) {
	const by = 10 * time.Second
	start := time.Unix(1000, 0)
	onVM := func(settled bool) (*engine, *clock.Driven, *restless) {
		clk, node := clock.NewDriven(start), newRestless(settled)
		return &engine{advance: vmAdvance(clk, node)}, clk, node
	}
	t.Run("an operator's step waits its whole length, whatever the machine does", func(t *testing.T) {
		e, clk, node := onVM(false)
		done := operating(e, scenariofile.ActClockAdvance, `{"by":"10s"}`)
		if err := clk.BlockUntil(1, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		node.set(true)
		clk.Advance(by - time.Nanosecond)
		select {
		case code := <-done:
			t.Fatalf("the advance answered %d short of its length, at the machine's rest", code)
		default:
		}
		clk.Advance(time.Nanosecond)
		answered(t, done, http.StatusOK, "at its length")
		if n := len(node.reads); n != 0 {
			t.Errorf("the machine's rest was read %d times, want never", n)
		}
	})
	t.Run("a wait's advance returns as the machine settles, short of its length", func(t *testing.T) {
		e, clk, node := onVM(false)
		done := operating(e, scenario.WaitAdvance, `{"by":"10s"}`)
		if err := clk.BlockUntil(1, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		<-node.reads
		node.set(true)
		answered(t, done, http.StatusOK, "as the machine settled")
		if got := clk.Now(); !got.Equal(start) {
			t.Errorf("the clock reads %v, want no time passed", got)
		}
	})
	t.Run("an advance with no length is refused, and nothing waits", func(t *testing.T) {
		for _, act := range []string{scenariofile.ActClockAdvance, scenario.WaitAdvance} {
			for _, body := range []string{`{}`, `{"by":"soon"}`, `{"by":"0s"}`, `{"by":"-1s"}`, `[`} {
				e, clk, _ := onVM(false)
				answered(t, operating(e, act, body), http.StatusBadRequest, act+" of "+body)
				if n := clk.Waiters(); n != 0 {
					t.Errorf("%s of %s left %d timers armed", act, body, n)
				}
			}
		}
	})
}

// Every act a node with a VM does not offer is an act of the operator, by its name.
func TestVMUnofferedActs(t *testing.T) {
	for _, name := range unoffered {
		if !slices.ContainsFunc(operator.Acts(), func(a operator.Act) bool { return a.Name == name }) {
			t.Errorf("%s is no act of the operator", name)
		}
	}
}

// runOnVM is a run on a VM, which judges what it can before a node boots anything, and runs its pairs one at a time.
func runOnVM(t *testing.T) {
	dir := copied(t)
	image := filepath.Join(t.TempDir(), "guest.img")
	if err := os.WriteFile(image, []byte("a guest"), 0o600); err != nil {
		t.Fatal(err)
	}
	holds, err := os.ReadFile(filepath.Join(dir, "scenarios", "holds.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	scaled := string(holds) + "  - operator: {act: clock-scale, body: {scale: 2}}\n"
	if err := os.WriteFile(filepath.Join(dir, "scenarios", "scales.yaml"), []byte(scaled), 0o600); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	vms := func() []string {
		made, err := filepath.Glob(filepath.Join(tmp, "roostrun-vm-*"))
		if err != nil {
			t.Fatal(err)
		}
		return made
	}
	opts := func(names ...string) Options {
		return Options{Roost: dir, Scenarios: names, Jobs: 8,
			VM: &VMHost{QEMU: filepath.Join(tmp, "no-qemu"), Image: guest.Image{Path: image, Boot: image}}}
	}
	was := newNode
	t.Cleanup(func() { newNode = was })
	var mu sync.Mutex
	var made [][]string
	// noVM makes each node with no VM, which leaves its host with no drive, and notes the VM directories there are then.
	noVM := func(rs *admission.Resolved, cfg node.Config, clk clock.Clock) (*node.Node, error) {
		mu.Lock()
		made = append(made, vms())
		mu.Unlock()
		cfg.Host = nil
		return was(rs, cfg, clk)
	}
	t.Run("a scenario that takes an act the VM does not offer is n/a, and no node is made for it", func(t *testing.T) {
		made, newNode = nil, noVM
		rs, err := ran(t, opts("scales"))
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "scales", "levels"), NotApplicable, "step 1: unoffered clock-scale")
		if len(made) != 0 {
			t.Errorf("%d nodes were made, want none", len(made))
		}
	})
	t.Run("a machine with no model has no host for a VM, and is n/a", func(t *testing.T) {
		newNode = was
		rs, err := ran(t, opts("holds"))
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "holds", "replay"), NotApplicable, whyNoHost)
	})
	t.Run("the pairs run one at a time, whatever the jobs, and each VM's directory is gone after", func(t *testing.T) {
		made, newNode = nil, noVM
		names := []string{"holds", "require-met", "start-b2", "level"}
		rs, err := ran(t, opts(names...))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			want(t, one(t, rs, name, "levels"), NotApplicable, whyNoDrive)
		}
		if len(made) < len(names) {
			t.Fatalf("%d nodes made, want one for each pair, at least %d", len(made), len(names))
		}
		for i, dirs := range made {
			if len(dirs) != 1 {
				t.Errorf("node %d was made with %d VM directories, want its own alone: %s", i, len(dirs),
					strings.Join(dirs, " "))
			}
		}
		if left := vms(); len(left) != 0 {
			t.Errorf("%d VM directories left", len(left))
		}
	})
}

// The guest is built with its console on the first serial port: a platform with a host on another is not one it serves.
func TestVMConsolePort(t *testing.T) {
	hosts := func(ports ...string) *platform.Platform {
		pl := &platform.Platform{}
		pl.Hardware.Hosts = map[string]platform.Host{}
		for i, port := range ports {
			pl.Hardware.Hosts[fmt.Sprint("c", i)] = platform.Host{ConsolePort: port}
		}
		return pl
	}
	for _, c := range []struct {
		name string
		pl   *platform.Platform
		want bool
	}{
		{"no platform", nil, true},
		{"a host on the port it leaves to the default", hosts(""), true},
		{"a host on the first port", hosts(platform.FirstPort), true},
		{"a host on the second port among others on the first", hosts(platform.FirstPort, platform.SecondPort, ""), false},
	} {
		if got := onFirstPort(c.pl); got != c.want {
			t.Errorf("%s: on the first port %v, want %v", c.name, got, c.want)
		}
	}
}
