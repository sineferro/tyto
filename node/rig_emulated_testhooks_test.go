// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/board"
	"github.com/sineferro/tyto/node/nodetest"
)

const (
	hmcPath   = "/redfish/v1/Systems/Board_0" // the relay machine's HMC answers it
	linesFile = "    lines:\n" +
		"      power-out: {pin: gpioG0, active: low}\n      reset-out: {pin: gpioG1, active: low}\n" +
		"      nmi-out: {pin: gpioG2, active: high}\n      power-good: {pin: gpioG4, active: high}\n" +
		"      sio-s5: {pin: gpioG5, active: low}\n      host-ready: {pin: gpioG7, active: high}\n" +
		"      sio-power-good: {pin: gpioH4, active: high}\n      sio-on-control: {pin: gpioH5, active: low}\n" +
		"      post-complete: {pin: gpioH0, active: low}\n" +
		"      power-button: {pin: gpioH1, active: low}\n      reset-button: {pin: gpioH2, active: low}\n" +
		"      nmi-button: {pin: gpioH3, active: high}\n"

	emuFile          = "platforms/levels/emulation/bmc.yaml"
	countedEmulation = "platforms/counted/emulation/bmc.yaml"

	kib = 1 << 10
)

// The machine's delays are a second to turn the host on or off and a second for each of two POST states, and two for its OS
// to stop; no step of the clock is more than a second, so that no command of the emulator's monitor times out in one.
const clockStep = time.Second

// emuNode is a node that emulates its BMC, served until stop is called or the test ends.
type emuNode struct {
	n    *Node
	p    *qemutest.Program
	clk  *clocktest.Spy
	stop func()
	// polls gets a value as the readiness poll of an emulated HMC waits for its next try, where hmcUp served the node.
	polls chan struct{}
}

// run is the next process of the emulator, once it has been told to run.
func (e *emuNode) run(t *testing.T) *qemutest.Proc {
	t.Helper()
	f := e.p.Next()
	f.Await("cont")
	f.Sync()
	return f
}

// startedRun is the number of the run of the controller that the node started last.
func (e *emuNode) startedRun() uint64 {
	e.n.opmu.Lock()
	defer e.n.opmu.Unlock()
	return e.n.bmc.(*emulatedBMC).Run()
}

// lineLog is the words of lines that the node takes, from its making to the end of the test.
type lineLog struct {
	mu    sync.Mutex
	taken []takenLine
	more  chan struct{} // closed, and made anew, at each word taken
}

// await is the first word of kind k that the node took, once it has.
func (l *lineLog) await(t *testing.T, k emulated.Kind) takenLine { return l.awaitPast(t, k, 0) }

// awaitPast is the first word of kind k that the node took after the first n of them, once it has.
func (l *lineLog) awaitPast(t *testing.T, k emulated.Kind, n int) takenLine {
	t.Helper()
	failed := time.After(failsafe)
	for {
		l.mu.Lock()
		var of []takenLine
		for _, x := range l.taken {
			if x.Kind == k {
				of = append(of, x)
			}
		}
		more := l.more
		l.mu.Unlock()
		if len(of) > n {
			return of[n]
		}
		select {
		case <-more:
		case <-failed:
			t.Fatalf("the node never took a word of kind %d", k)
		}
	}
}

// count is how many words of kind k the node has taken.
func (l *lineLog) count(k emulated.Kind) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, x := range l.taken {
		if x.Kind == k {
			n++
		}
	}
	return n
}

// takenLine is a word of a line that the node took, and the act it ordered of the machine for it, nil for none.
type takenLine struct {
	emulated.Word
	act machine.Act
}

func emuDir(cfg rig, index int) string {
	return filepath.Join(cfg.Emulate.Directory, fmt.Sprintf("node-%d", index), "bmc")
}

// emuRig is the levels machine with an emulation file for its BMC that lists the image it writes, run by the fake program;
// the node's own Redfish and IPMI addresses are any free ones.
func emuRig(t *testing.T, listed bool, more ...machines.Change) (rig, *qemutest.Program) {
	t.Helper()
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	hash := hex.EncodeToString(sum[:])
	if !listed {
		other := sha256.Sum256([]byte("another image"))
		hash = hex.EncodeToString(other[:])
	}
	cfg := levelRig(t, "levels", append([]machines.Change{machines.Write(emuFile, emutest.Recipe(hash))}, more...)...)
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	return cfg, p
}

// emuServed serves the node of cfg on a clock of its own, once its emulator's proof has run and gone. A node that opened
// no emulator at all fails the test at once.
func emuServed(t *testing.T, cfg rig, p *qemutest.Program) *emuNode {
	t.Helper()
	clk := clocktest.NewSpy(epoch)
	n, err := cfg.New(t, clk)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Procs) == 0 {
		n.Close()
		t.Fatal("the node opened no emulator")
	}
	if proof := p.Next(); proof.Alive() {
		t.Error("the proof of the command line left its process")
	}
	return &emuNode{n: n, p: p, clk: clk, stop: nodetest.Serving(t, n)}
}

// up serves cfg and takes the process it runs.
func emuUp(t *testing.T, cfg rig, p *qemutest.Program) (*emuNode, *qemutest.Proc) {
	t.Helper()
	e := emuServed(t, cfg, p)
	return e, e.run(t)
}

// fedAfter has the machine of e carry out act and waits until the parts are set to the machine as it was after it.
func fedAfter(t *testing.T, e *emuNode, act machine.Act) {
	t.Helper()
	_, again := board.PartsFedNow()
	m := e.n.Machine()
	m.Do(machine.Command{From: byOperator(), Act: act})
	after := m.View().Seq()
	failed := time.After(failsafe)
	for {
		select {
		case <-again:
		case <-failed:
			t.Fatal("the parts were never set to the machine after the act")
		}
		var seq uint64
		if seq, again = board.PartsFedNow(); seq >= after {
			return
		}
	}
}

// hmcRig is the relay machine with its relayed controller named hmc, emulated by the fake program, and where bmc is true
// the BMC emulated too, with a link to it. The changes of more are made to the machine after those.
func hmcRig(t *testing.T, bmc bool, more ...machines.Change) (rig, *qemutest.Program) {
	t.Helper()
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	file := emutest.Recipe(hex.EncodeToString(sum[:]))
	changes := append(machines.RelayedAs("hmc"), machines.Write("platforms/relay/emulation/hmc.yaml", file))
	if bmc {
		changes = append(changes, machines.Write("platforms/relay/emulation/bmc.yaml",
			file+"    links: [{to: hmc, as: usb-net, bus: usb-bus.0, net: 172.31.13.0/24, peer: 172.31.13.251}]\n"))
	}
	cfg := levelRig(t, "relay", append(changes, more...)...)
	cfg.EmulateHMC = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "e"), Image: img}
	if bmc {
		cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "e"), Image: img}
	}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	return cfg, p
}

// hmcUp serves the node of cfg and gives the processes it runs, by the controller whose directory each was started in.
func hmcUp(t *testing.T, cfg rig, p *qemutest.Program, count int) (*emuNode, map[string]*qemutest.Proc) {
	t.Helper()
	clk := clocktest.NewSpy(epoch)
	n, err := cfg.New(t, clk)
	if err != nil {
		t.Fatal(err)
	}
	polls := make(chan struct{}, 1)
	if n.behind != nil {
		n.behind.Emulator().OnPollWait(func() {
			select {
			case polls <- struct{}{}:
			default: // one waiting is enough: the poll waits again only once it is taken
			}
		})
	}
	for range count {
		if proof := p.Next(); proof.Alive() {
			t.Fatal("a proof of a command line left its process")
		}
	}
	e := &emuNode{n: n, p: p, clk: clk, polls: polls}
	nodetest.Serving(t, n)
	return e, processes(t, e, count)
}

func logLines(t *testing.T) *lineLog {
	l := &lineLog{more: make(chan struct{})}
	board.OnLineTaken(func(w emulated.Word, a machine.Act) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.taken = append(l.taken, takenLine{w, a})
		close(l.more)
		l.more = make(chan struct{})
	})
	t.Cleanup(func() { board.OnLineTaken(nil) })
	return l
}

// machineReaches returns once want holds of the machine, which it looks at again at each batch the machine publishes.
func machineReaches(t *testing.T, e *emuNode, what string, want func(machine.Instant) bool) {
	t.Helper()
	m := e.n.Machine()
	failed := time.After(failsafe)
	for {
		view := m.View()
		if want(view) {
			return
		}
		_, more, _ := m.Events(view.Seq())
		if m.View().Seq() != view.Seq() {
			continue
		}
		select {
		case <-more:
		case <-failed:
			t.Fatalf("the machine never showed %s", what)
		}
	}
}

// ordersOf counts what the controller told the machine to do, by the act.
func ordersOf(e *emuNode, act machine.Act) int {
	batches, _, _ := e.n.Machine().Events(0)
	n := 0
	for _, b := range batches {
		if b.Cause.From.Kind == machine.Controller && b.Cause.Act == act {
			n++
		}
	}
	return n
}

// partsSettle waits until what part answers is what want says of it, looking again each time the parts are set.
func partsSettle(t *testing.T, what string, want func() bool) {
	t.Helper()
	failed := time.After(failsafe)
	for {
		_, again := board.PartsFedNow()
		if want() {
			return
		}
		select {
		case <-again:
		case <-failed:
			t.Fatalf("%s never came", what)
		}
	}
}

func powerIs(state string) func(machine.Instant) bool {
	return func(v machine.Instant) bool {
		x, _ := v.Value(statekey.Region("host", statekey.PowerRegion))
		return x.Text == state
	}
}

// processGone fails the test unless the process ends.
func processGone(t *testing.T, f *qemutest.Proc) {
	t.Helper()
	select {
	case <-f.Gone:
	case <-time.After(failsafe):
		t.Fatal("the process is not gone")
	}
}

// serveForward has take take each connection to the forward of the firmware's TCP service at port, of the controller id.
func serveForward(t *testing.T, n *Node, id string, port int, take func(net.Conn)) {
	t.Helper()
	ln := forwardListener(t, n, id, port)
	var wg sync.WaitGroup
	t.Cleanup(func() { ln.Close(); wg.Wait() })
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			take(c)
		}
	})
}

// forwardListener listens where the emulator of the controller id of node n forwards the firmware's TCP service at port
// from, as the firmware's service would: until it does, a dial of the forward is refused.
func forwardListener(t *testing.T, n *Node, id string, port int) net.Listener {
	t.Helper()
	e := n.emulatedOf(answerer.ID(id))
	if e == nil || e.Emulator().Forwarded(port) == nil {
		t.Fatalf("the %s's emulator forwards no port %d", id, port)
	}
	ln, err := net.Listen("unix", e.Emulator().Forwarded(port).String())
	testkit.Must(t, err)
	t.Cleanup(func() { ln.Close() })
	return ln
}
