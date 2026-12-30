// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks && linux

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/libhootl/net/rmcp/rmcptest"
	"github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/guest"
	"github.com/sineferro/tyto/testing/guest/agent"
	"golang.org/x/sys/unix"
)

// The journeys of a host run by a real program, a guest of our own in it. They need TYTO_TEST_QEMU to name the program:
// without it each is pending, and with it every failure is a failure, a guest that cannot be built included. A run
// records what crossed the monitor and the console to the directory TYTO_TEST_RECORD names, when it is set, as
// the recordings the replays play.

const hostComputer = "host"

// firmwareWord is what the firmware's console lines about its boot entries start with.
const firmwareWord = "BdsDxe: "

var (
	firstPort  = sync.OnceValues(func() (guest.Image, error) { return builtFor("ttyS0") })
	secondPort = sync.OnceValues(func() (guest.Image, error) { return builtFor("ttyS1") })
)

// builtFor is the guest whose console is on the serial port named.
func builtFor(port string) (guest.Image, error) {
	return guest.Build(context.Background(), port, io.Discard)
}

// realHost is the program the journeys run and the guest they boot; the test is pending without a program.
func realHost(t *testing.T) (string, guest.Image) {
	t.Helper()
	return realHostOf(t, firstPort)
}

// realHostOf is realHost with the guest that build makes.
func realHostOf(t *testing.T, build func() (guest.Image, error)) (string, guest.Image) {
	t.Helper()
	qemu := os.Getenv("TYTO_TEST_QEMU")
	if qemu == "" {
		t.Skip("PENDING: TYTO_TEST_QEMU names no QEMU; no guest is booted")
	}
	img, err := build()
	if err != nil {
		t.Fatalf("building the guest: %v", err)
	}
	return qemu, img
}

// console is what the guest's serial port has said: its report lines, each taken once by the wait that asks for its kind.
type console struct {
	t       *testing.T
	mu      sync.Mutex
	partial string
	reports []report
	started string // the boot entry that the firmware said last that it starts
	more    chan struct{}
}

type report struct {
	kind  string
	args  []string
	taken bool
}

func newConsole(t *testing.T) *console { return &console{t: t, more: make(chan struct{})} }

// write takes what the guest wrote, which the VM's tap gives.
func (c *console) write(b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.partial += string(b)
	for {
		line, rest, ok := strings.Cut(c.partial, "\n")
		if !ok {
			break
		}
		c.partial = rest
		if _, entry, ok := strings.Cut(line, firmwareWord+"starting "); ok {
			c.started = strings.TrimSpace(entry)
		}
		if kind, args, ok := agent.Parse(line); ok {
			c.reports = append(c.reports, report{kind: kind, args: args})
		} else if strings.Contains(line, "Dazed and confused") { // the last line that the kernel writes of an NMI
			c.reports = append(c.reports, report{kind: kernelNMI})
		}
	}
	close(c.more)
	c.more = make(chan struct{})
}

// firmware is the boot entry that the firmware said last that it starts.
func (c *console) firmware() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.started
}

// kernelNMI is the kind of the report that the guest's kernel has written all it has to say of an NMI. No agent reports it.
const kernelNMI = "kernel's nmi"

// wait is the arguments of the next report of kind that no wait has taken.
func (c *console) wait(kind string) []string {
	c.t.Helper()
	// The first boot of a guest by network takes most of one failsafe on an idle machine.
	timeout := time.After(6 * failsafe)
	for {
		c.mu.Lock()
		for i := range c.reports {
			r := &c.reports[i]
			if r.kind == "probe" && !r.taken {
				r.taken = true
				c.t.Errorf("the guest could not have its drivers take the devices in order: %q", r.args)
			}
			if !r.taken && r.kind == kind {
				r.taken = true
				c.mu.Unlock()
				return r.args
			}
		}
		more := c.more
		c.mu.Unlock()
		select {
		case <-more:
		case <-timeout:
			c.t.Fatalf("the guest reported no %q", kind)
		}
	}
}

// drop takes every report of kind that no wait has taken, so that the next wait is for one that comes after.
func (c *console) drop(kind string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.reports {
		if c.reports[i].kind == kind {
			c.reports[i].taken = true
		}
	}
}

// exited waits until the process pid is gone, and fails the test if it is not within the failsafe.
func exited(t *testing.T, pid int) {
	t.Helper()
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return
	}
	if err != nil {
		t.Fatalf("pidfd of %d: %v", pid, err)
	}
	defer unix.Close(fd)
	for {
		ready, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int(failsafe.Milliseconds()))
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || ready == 0 {
			t.Fatalf("process %d is still running: %v", pid, err)
		}
		return
	}
}

// gone says whether no process that runs has the number pid: one that has died and waits for a parent to take its status
// is not running.
func gone(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	_, after, _ := strings.Cut(string(stat), ") ")
	return strings.HasPrefix(after, "Z")
}

// hostRig is the counted machine, its reset acts widened to the graceful ones, the NMI and a power cycle, as a host in the
// program: the guest's disk is the first of the machine's.
func hostRig(t *testing.T, qemu string, img guest.Image, changes ...machines.Change) rig {
	t.Helper()
	const set, capture = "platforms/counted/controllers/bmc/L1.yaml", "machines/counted.yaml"
	widened := []machines.Change{
		machines.Replace(set, `reset: {acts: {"On": on, ForceOff: off, ForceRestart: host-reset}}`,
			`reset: {acts: {"On": on, ForceOff: off, ForceRestart: host-reset, GracefulShutdown: shutdown, `+
				`GracefulRestart: restart, Nmi: nmi, PowerCycle: dc-cycle}}`),
		machines.Replace(capture, `ResetType@Redfish.AllowableValues: ["On", ForceOff, ForceRestart]`,
			`ResetType@Redfish.AllowableValues: ["On", ForceOff, ForceRestart, GracefulShutdown, GracefulRestart, `+
				`Nmi, PowerCycle]`),
	}
	// The controller is back in seconds after a loss of AC, as a journey waits in real time for it.
	quick := machines.Replace("platforms/counted/hardware.yaml", `wiring:
  bmc: {sensors: ["card*.*", "chassis.*"], power: host}`, `wiring:
  bmc: {sensors: ["card*.*", "chassis.*"], power: host, boot: 3s}`)
	all := slices.Concat(widened, []machines.Change{quick}, hostDisks(), hostCards(), hostBoot(), changes)
	cfg := modelledCfg(t, machines.CraftedNamed(t, "counted", all...), "b1")
	cfg.Seed = []byte("host")
	return withHost(t, cfg, qemu, img)
}

// withHost is cfg with the host of its computer run by the program, the guest's image the first disk of node 1 with room
// past it, which the model's first drive gives it.
func withHost(t *testing.T, cfg rig, qemu string, img guest.Image) rig {
	t.Helper()
	dir, err := os.MkdirTemp("", "host-") // short, for it holds the names of sockets
	testkit.Must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	disk := filepath.Join(dir, "node-1")
	testkit.Must(t, os.Mkdir(disk, 0o700))
	data, err := os.ReadFile(img.Path)
	testkit.Must(t, err)
	testkit.Must(t, os.WriteFile(filepath.Join(disk, "disk0.raw"), append(data, make([]byte, bootPad)...), 0o600))
	cfg.Host = &node.HostVM{Settings: vm.Settings{QEMU: qemu, Memory: 512}, Directory: dir}
	return cfg
}

// hosted is a node of cfg served, the guest's console read, its VM's tap set, and every process of the program that it ran
// noted by its number: when the test ends none may be left.
type hosted struct {
	*replay
	t       *testing.T
	console *console
	mu      sync.Mutex
	pids    []int
	account controller.Account
	system  string // the path of the Redfish system
	head    *headed
	rec     *recorder        // the recordings of the run, where it has a name
	stop    func(*testing.T) // ends the node, as the test's end does, failing the test given where it hangs
	real    bool             // the node's clock runs at the real rate, which nothing of the test advances
}

// serveHost serves cfg until the test ends. A run with a name is compared, at the end, with the committed recording of that
// name, and fails if it differs; where TYTO_TEST_RECORD names a directory the run is also written there as that file. One
// with none is compared with none until it names another, as record has it.
func serveHost(t *testing.T, cfg rig, img guest.Image, name string, set ...func(*vm.Tap)) *hosted {
	t.Helper()
	return serveHostOn(t, cfg, img, name, nil, set...)
}

// serveHostOn is serveHost on the clock given, which is no driven clock: where one is given, the test advances no time, and
// what waits on it waits on the machine.
func serveHostOn(t *testing.T, cfg rig, img guest.Image, name string, clk clock.Clock, set ...func(*vm.Tap)) *hosted {
	t.Helper()
	h := &hosted{t: t, console: newConsole(t), account: replayAccount, system: countedSystem, head: &headed{}}
	tap := &vm.Tap{Guest: img.Digest, Console: h.console.write}
	for _, f := range set {
		f(tap)
	}
	// Every named run is held in memory, to be compared with the committed recording as it ends; the new file is written
	// as well where TYTO_TEST_RECORD asks for it.
	h.rec = &recorder{t: t, name: name}
	t.Cleanup(h.rec.finish)
	tap.Out = io.MultiWriter(h.head, &reported{to: h.rec, dir: cfg.Host.Directory})
	node.TapHosts(func(int) *vm.Tap { return tap })
	t.Cleanup(func() { node.TapHosts(nil) })
	t.Cleanup(func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, pid := range h.pids {
			if !gone(pid) {
				t.Errorf("the program's process %d is still running", pid)
			}
		}
	})
	if clk == nil {
		h.replay = modelServed(t, cfg)
		return h
	}
	h.real = true
	n, stop := servingStoppable(t, cfg, clk)
	h.stop = stop
	h.replay = &replay{Replay: nodetest.Replay{Account: replayAccount}, n: n, store: cfg.Capture}
	h.Client = wireClient(t, h.n.RedfishAddr().String())
	return h
}

// headed holds the commands the VM gave the monitor, in order.
type headed struct {
	mu   sync.Mutex
	sent []string
	more chan struct{}
}

func (h *headed) Write(b []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var line struct{ To *struct{ Execute string } }
	if json.Unmarshal(b, &line) == nil && line.To != nil {
		h.sent = append(h.sent, line.To.Execute)
		if h.more != nil {
			close(h.more)
			h.more = nil
		}
	}
	return len(b), nil
}

// sentCount is how many commands named name the VM has given the monitor, and a channel that closes when it gives another.
func (h *headed) sentCount(name string) (int, <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.more == nil {
		h.more = make(chan struct{})
	}
	n := 0
	for _, s := range h.sent {
		if s == name {
			n++
		}
	}
	return n, h.more
}

// recorder is what a run's tap recorded, held in memory in the recordings the run makes: the one it makes now, and each
// one it has finished, which is compared with its committed file. A recording begins at the greeting of a process, so that
// what a process leaves at its end stays in the recording it began in.
type recorder struct {
	t      *testing.T
	mu     sync.Mutex
	name   string // the recording being made, none where the run is not recorded for now
	next   *string
	head   []byte
	headed bool
	buf    bytes.Buffer
	file   *os.File
	unkept bool // the file could not be made, which the test has been told
}

// record has the process that starts next begin the recording name, which is not kept where name is empty.
func (r *recorder) record(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.next = &name
}

func (r *recorder) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.head == nil {
		r.head = bytes.Clone(b)
		r.headed = r.name != ""
		r.put(b)
		return len(b), nil
	}
	if r.next != nil && bytes.HasPrefix(b, []byte(`{"from":{"QMP"`)) {
		r.end()
		r.name, r.next, r.headed = *r.next, nil, false
	}
	if r.name != "" && !r.headed {
		r.headed = true
		r.put(r.head)
	}
	r.put(b)
	return len(b), nil
}

// put adds b to the recording made now.
func (r *recorder) put(b []byte) {
	if r.name == "" {
		return
	}
	r.buf.Write(b)
	if dir := os.Getenv("TYTO_TEST_RECORD"); dir != "" && !r.unkept {
		if r.file == nil {
			// The tap writes from a goroutine of its own, where a test may fail but not stop.
			f, err := os.Create(filepath.Join(dir, r.name))
			if err != nil {
				r.t.Errorf("the recording %s cannot be kept: %v", r.name, err)
				r.unkept = true
				return
			}
			r.file = f
		}
		_, _ = r.file.Write(b)
	}
}

// end finishes the recording made now, comparing it with the committed file of its name.
func (r *recorder) end() {
	if r.name == "" {
		return
	}
	if r.file != nil {
		r.file.Close()
		r.file = nil
	}
	live := bytes.Clone(r.buf.Bytes())
	r.buf.Reset()
	r.matches(filepath.Join("..", "..", "machine", "vm", "testdata", r.name), live)
}

func (r *recorder) finish() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.end()
	r.name = ""
}

// matches fails the test if the run differs from the recording at path in what the journeys rely on: the program and
// the guest, and the messages and reports in order. The replay of a recording does not say, as it plays what was recorded.
func (r *recorder) matches(path string, live []byte) {
	t := r.t
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Errorf("the recording is missing: %v", err)
		return
	}
	defer f.Close()
	want, err := qemutest.ReadRecording(f)
	if err != nil {
		t.Errorf("the recording is unreadable: %v", err)
		return
	}
	got, err := qemutest.ReadRecording(bytes.NewReader(live))
	if err != nil {
		t.Errorf("the run's recording is unreadable: %v", err)
		return
	}
	if err := qemutest.Differ(want, got); err != nil {
		if want.QEMU != got.QEMU {
			t.Logf("the recording %s is of QEMU %s, and the run of %s", filepath.Base(path), want.QEMU, got.QEMU)
		}
		again := "make it again with TYTO_TEST_RECORD"
		if os.Getenv("TYTO_TEST_KERNEL") == "" {
			again = "the guest has this system's kernel, and the recording's has the one that make journeys gives it"
		}
		t.Errorf("the run is not the recording %s: %v; %s", filepath.Base(path), err, again)
	}
}

// reported writes the lines the tap gives to a recording, the console's cut to the lines the guest reports and the firmware's
// word that it starts a boot entry: its other text is the program's and the kernel's, which a recording does not hold. The
// run's directory dir, which is of the machine that made the recording, is written as recordedDir.
type reported struct {
	to      io.Writer
	dir     string
	partial string
}

// A recording does not say where its run was: its files are in one directory, whatever the run's was.
func TestRecordingsNameNoPlace(t *testing.T) {
	var out strings.Builder
	r := &reported{to: &out, dir: "/made up/a&b"}
	_, err := r.Write([]byte(`{"to":{"filename":"/made up/a\u0026b/node-1/media1.img"}}`))
	if want := `{"to":{"filename":"/vms/node-1/media1.img"}}`; err != nil || out.String() != want {
		t.Errorf("recorded %s, %v; want %s", out.String(), err, want)
	}
	recordings, err := filepath.Glob("../../machine/vm/testdata/*.rec")
	if err != nil || len(recordings) == 0 {
		t.Fatalf("no recordings: %v", err)
	}
	for _, path := range recordings {
		b, err := os.ReadFile(path)
		testkit.Must(t, err)
		for i, line := range strings.Split(string(b), "\n") {
			for _, s := range strings.Split(line, `"`) { // the program's own objects are below /machine
				if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, recordedDir+"/") && !strings.HasPrefix(s, "/machine/") {
					t.Errorf("%s:%d holds a path of the machine that made it", filepath.Base(path), i+1)
				}
			}
		}
	}
}

// recordedDir is where a recording has the files of its run.
const recordedDir = "/vms"

func (r *reported) Write(b []byte) (int, error) {
	var line struct{ Console *string }
	if json.Unmarshal(b, &line) != nil || line.Console == nil {
		dir, _ := json.Marshal(r.dir)
		return len(b), write(r.to, bytes.ReplaceAll(b, append(bytes.Trim(dir, `"`), '/'), []byte(recordedDir+"/")))
	}
	r.partial += *line.Console
	for {
		text, rest, ok := strings.Cut(r.partial, "\n")
		if !ok {
			return len(b), nil
		}
		r.partial = rest
		kept := ""
		if _, report, found := strings.Cut(text, agent.Prefix); found {
			kept = agent.Prefix + strings.TrimSpace(report)
		} else if _, entry, found := strings.Cut(text, firmwareWord); found && strings.HasPrefix(entry, "starting ") {
			kept = firmwareWord + strings.TrimSpace(entry)
		}
		if kept != "" {
			out, _ := json.Marshal(map[string]string{"console": kept + "\n"})
			if err := write(r.to, append(out, '\n')); err != nil {
				return len(b), err
			}
		}
	}
}

func write(w io.Writer, b []byte) error {
	_, err := w.Write(b)
	return err
}

// pid is the number of the process that runs the host now, noted for the end of the test.
func (h *hosted) pid() int {
	h.t.Helper()
	pid := h.n.Host().PID()
	if pid == 0 {
		h.t.Fatal("no process runs the host")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pids = append(h.pids, pid)
	return pid
}

// powerOf is the power state the Redfish system shows.
func (h *hosted) powerOf() string {
	h.t.Helper()
	body := string(h.Fetch(h.t, "GET", h.system).Body)
	for _, state := range []string{"On", "Off"} {
		if strings.Contains(body, `"PowerState":"`+state+`"`) {
			return state
		}
	}
	h.t.Fatalf("the system shows no power state: %s", body)
	return ""
}

const countedSystem = "/redfish/v1/Systems/1"

// reset asks the system for resetType over Redfish.
func (h *hosted) reset(resetType string) {
	h.t.Helper()
	got := h.Fetch(h.t, "POST", h.system+"/Actions/ComputerSystem.Reset", `{"ResetType":"`+resetType+`"}`)
	if got.Status/100 != 2 {
		h.t.Fatalf("Reset %s = %d %s", resetType, got.Status, got.Body)
	}
}

// valueOf is what the machine holds at key.
func (h *hosted) valueOf(key statekey.Key) string {
	v, _ := h.n.Machine().View().Value(key)
	return v.Text
}

// await waits, on the machine's own changes, until pred holds of its state.
func (h *hosted) await(what string, pred func(machine.Instant) bool) {
	h.t.Helper()
	h.awaitWithin(failsafe, what, pred)
}

func (h *hosted) awaitWithin(bound time.Duration, what string, pred func(machine.Instant) bool) {
	h.t.Helper()
	m := h.n.Machine()
	timeout := time.After(bound)
	for {
		seq := m.View().Seq()
		if pred(m.View()) {
			return
		}
		batches, more, _ := m.Events(seq)
		if len(batches) > 0 {
			continue
		}
		select {
		case <-more:
		case <-timeout:
			h.t.Fatalf("the machine never reached: %s", what)
		}
	}
}

// reads is a predicate: the region of the computer reads text.
func reads(region, text string) func(machine.Instant) bool {
	return func(v machine.Instant) bool {
		got, _ := v.Value(statekey.Region(hostComputer, region))
		return got.Text == text
	}
}

// ipmiOn is whether the chassis status over IPMI says the host's power is on.
func (h *hosted) ipmiOn() bool {
	h.t.Helper()
	status := h.chassis(0x01)
	if len(status) < 1 {
		h.t.Fatalf("Chassis Status: % x", status)
	}
	return status[0]&1 == 1
}

// chassis is the answer to a command for the chassis over IPMI.
func (h *hosted) chassis(command uint8, data ...byte) []byte {
	h.t.Helper()
	at := h.n.IPMIAddr()
	conn, err := net.Dial(at.Network(), at.String())
	testkit.Must(h.t, err)
	c := rmcptest.New(conn, clock.NewDriven(time.Unix(0, 0)), []byte("console"))
	c.Fence = true
	ctx, cancel := context.WithTimeout(h.t.Context(), failsafe)
	defer cancel()
	defer c.Close()
	suite, _ := rmcp.LookupSuite(17)
	s, err := c.Login(ctx, rmcptest.Login{Suite: suite, Role: 0x15, User: h.account.UserName, Password: h.account.Password})
	if err != nil {
		h.t.Fatalf("the IPMI login: %v", err)
	}
	const operator = 3
	if _, err := s.Command(ctx, ipmi.NetFnApp, 0x3b, operator); err != nil {
		h.t.Fatalf("the session's privilege: %v", err)
	}
	m, err := s.Command(ctx, ipmitable.NetFnChassis, command, data...)
	if err != nil {
		h.t.Fatalf("chassis command %#x: %v", command, err)
	}
	return m.Data
}

// advance moves the node's clock on, where the test drives it.
func (h *hosted) advance(d time.Duration) {
	if !h.real {
		h.clk.Advance(d)
	}
}
