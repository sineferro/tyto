// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node/nodetest"
)

// commandsGiven counts the commands the VM gave the monitor, by name, and tells whoever waits when it gives another.
type commandsGiven struct {
	mu   sync.Mutex
	seen map[string]int
	more chan struct{}
}

func (c *commandsGiven) Write(b []byte) (int, error) {
	text := string(b)
	if _, name, ok := strings.Cut(text, `{"to":{"execute":"`); ok {
		name, _, _ = strings.Cut(name, `"`)
		c.mu.Lock()
		c.seen[name]++
		close(c.more)
		c.more = make(chan struct{})
		c.mu.Unlock()
	}
	return len(b), nil
}

// reached waits until the VM has given the monitor n commands named name.
func (c *commandsGiven) reached(t *testing.T, name string, n int) {
	t.Helper()
	for {
		c.mu.Lock()
		got, more := c.seen[name], c.more
		c.mu.Unlock()
		if got >= n {
			return
		}
		nodetest.Within(t, more)
	}
}

// A host whose POST hangs has its guest stopped when its firmware hands over, and that handover waits for the hang to be
// cleared, when the guest goes on and the boot completes; a recorded run of a guest that ran so is played through the node's
// own VM.
func TestHostHangReplay(t *testing.T) {
	t.Run("T-HOST-033", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		cfg := levelRig(t, "counted", machines.Replace("machines/counted.yaml", `PowerState: "On"`, `PowerState: "Off"`))
		cfg.Host = &HostVM{Settings: vm.Settings{QEMU: p.Path, Code: p.Code, Vars: p.Vars, NoSandbox: qemutest.NoSandbox},
			Directory: filepath.Join(p.Root, "vms")}
		p.Configure(p.Path, qemutest.Conf{Recording: untilNMI(t)})
		var mu sync.Mutex
		var said strings.Builder
		more := make(chan struct{}, 1)
		given := &commandsGiven{seen: map[string]int{}, more: make(chan struct{})}
		TapHosts(func(int) *vm.Tap {
			return &vm.Tap{Out: given, Console: func(b []byte) {
				mu.Lock()
				said.Write(b)
				mu.Unlock()
				select {
				case more <- struct{}{}:
				default:
				}
			}}
		})
		t.Cleanup(func() { TapHosts(nil) })
		until := func(what string) {
			t.Helper()
			for {
				mu.Lock()
				got := strings.Contains(said.String(), what)
				mu.Unlock()
				if got {
					return
				}
				nodetest.Within(t, more)
			}
		}
		r := modelServed(t, cfg)
		n := r.n
		p.Next()
		reads := func(region, text string) {
			t.Helper()
			m := n.Machine()
			for {
				_, more, _ := m.Events(m.View().Seq())
				if got, _ := m.View().Value(statekey.Region(theComputer, region)); got.Text == text {
					return
				}
				nodetest.Within(t, more)
			}
		}
		idle := r.clk.Waiters()
		adminWant(t, n, 204, "POST", "/admin/v1/machine/host-fault",
			`{"computer":"host","fault":"post-hang","state":"MemoryInitializationStarted"}`)
		const reset = "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset"
		if got := r.Fetch(t, "POST", reset, `{"ResetType":"On"}`); got.Status/100 != 2 {
			t.Fatalf("Reset On = %d %s", got.Status, got.Body)
		}
		for got, _ := n.Machine().View().Value(statekey.Region(theComputer, statekey.PowerRegion)); got.Text != "on"; {
			r.clk.Advance(time.Second)
			got, _ = n.Machine().View().Value(statekey.Region(theComputer, statekey.PowerRegion))
		}
		host := p.Next()
		// The machine arms the timer of its POST's next step after it shows the computer on.
		testkit.Must(t, r.clk.BlockUntil(idle+1, 5*time.Second))
		r.clk.Advance(time.Second)
		given.reached(t, "stop", 1)
		reads(statekey.BootProgress, "MemoryInitializationStarted")
		adminWant(t, n, 204, "POST", "/admin/v1/machine/host-clear", `{"computer":"host","fault":"post-hang"}`)
		given.reached(t, "cont", 2)
		until("BdsDxe: starting")
		reads(statekey.BootProgress, "OSRunning")
		testkit.Must(t, n.Host().Type("nmi\n"))
		until("nmi 0")
		if host.Mismatch() != "" {
			t.Errorf("the VM sent what was not recorded: %s", host.Mismatch())
		}
	})
}

// untilNMI is the hang's recording cut after the guest's answer to the NMI: the guest's own poweroff, recorded after it,
// would otherwise be played on the monitor as soon as the guest goes on, racing the NMI.
func untilNMI(t *testing.T) string {
	t.Helper()
	whole, err := os.ReadFile(filepath.Join("..", "machine", "vm", "testdata", "hang.rec"))
	testkit.Must(t, err)
	answer := []byte(`{"console":"@@guest nmi 0\n"}` + "\n")
	end := bytes.Index(whole, answer)
	if end < 0 {
		t.Fatal("the hang's recording holds no answer to the NMI")
	}
	path := filepath.Join(t.TempDir(), "hang.rec")
	testkit.Must(t, os.WriteFile(path, whole[:end+len(answer)], 0o600))
	return path
}
