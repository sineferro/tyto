// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/qemu/child"
	"github.com/sineferro/libhootl/qemu/qmp"
	"github.com/sineferro/tyto/internal/qemu"
)

const (
	pollEvery   = time.Second
	tryBound    = 10 * time.Second // one request of the poll, on the controller's clock
	consoleFile = "console.log"
	httpsSocket = "https.sock"
	// forwardTries is how many launches a start makes, each on a fresh UDP port, while the emulator says that it could not
	// forward the one it was given.
	forwardTries = 3
	// refusedForward is what the emulator writes, and nothing else does, when the UDP forward's port cannot be bound.
	refusedForward = "Could not set up host forwarding rule 'udp:"
	// The emulator listens at the HTTPS forward's socket with a backlog of one, and refuses a dial that finds it full at once
	// where a TCP listener's client would wait; such a dial is made again every backlogStep, backlogTries times at most.
	backlogStep  = 5 * time.Millisecond
	backlogTries = 400
)

type order int

const (
	start order = iota + 1
	stop
	reset
	again   // the run that asked is started over
	factory // the storage is built again
	renew   // the storage is another controller's from now
	seat    // a start beside a computer that ran on
)

// waits is an order that the loop has not taken, and the number of the starts ordered up to it.
type waits struct {
	order
	number uint64
}

// moot are the orders that come to nothing where one of the kind follows before the loop has taken them.
var moot = map[order][]order{
	start:   {start, seat},
	seat:    {start, seat},
	stop:    {start, seat, reset, again},
	reset:   {reset},
	again:   {again},
	factory: {reset, again, factory},
	renew:   {start, seat, stop, reset, again, factory, renew},
}

// run is one launch of the emulator. Its fields below the line belong to the controller's lock.
type run struct {
	proc     *child.Process // nil where the emulator does not run yet, or could not be started; the lock is held to set it
	refused  *refusal
	ring     *ring
	posts    *posts
	client   *qmp.Client
	reset    chan struct{} // sent to at each reset, for the run's keeper
	rebooted chan struct{} // sent to at each reset too, for the run's poll
	ctx      context.Context
	cancel   context.CancelFunc
	gs       sync.WaitGroup // its goroutines, which only the controller's loop adds to and waits for
	number   uint64         // the number of the start that launched it

	ours     bool // the controller ended it, or is about to, so its end is no loss
	lost     bool
	restarts int
	noSSIF   bool   // the firmware refused to be read over SMBus, which is logged; the holder of the in-band turn's
	noSSIFIn uint64 // the resets seen before it was asked: another firmware may run after one more; the turn holder's too
	over     bool   // it is a start over, after which a firmware that wipes its environment again boots as it is
}

// order queues o, and gives the number of starts ordered so far. What o makes moot is dropped, so that never more than one of a
// kind waits, however long the loop is held.
func (c *Controller) order(o order) uint64 {
	c.mu.Lock()
	if !c.closed {
		c.orders = slices.DeleteFunc(c.orders, func(w waits) bool { return slices.Contains(moot[o], w.order) })
		c.gone = c.gone && o != start && o != seat && o != stop
		if o == start || o == factory || o == seat {
			c.starts++
		}
		// Nothing that waits behind a stop starts a run, once the starts are gone.
		if o != stop || !slices.ContainsFunc(c.orders, func(w waits) bool { return w.order == stop }) {
			c.orders = append(c.orders, waits{o, c.starts})
		}
	}
	starts := c.starts
	c.mu.Unlock()
	signal(c.wake)
	return starts
}

// signal has whoever waits on c look again. One that is to look already is told no more.
func signal(c chan<- struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// interrupt makes the run that is under way give up what waits on its monitor, so that an order to end it is not held up by
// a command that has not been answered.
func (c *Controller) interrupt() {
	c.mu.Lock()
	r := c.cur
	var proc *child.Process
	if r != nil {
		r.ours, proc = true, r.proc
	}
	c.mu.Unlock()
	if r != nil {
		r.cancel()
	}
	if proc != nil {
		proc.Monitor.Close()
	}
}

// loop carries out the orders, one at a time.
func (c *Controller) loop() {
	defer c.wg.Done()
	defer c.end()
	for {
		select {
		case <-c.wake:
		case <-c.quit:
			return
		}
		for {
			c.mu.Lock()
			if len(c.orders) == 0 {
				c.mu.Unlock()
				break
			}
			o := c.orders[0]
			c.orders = c.orders[1:]
			c.mu.Unlock()
			select {
			case <-c.quit:
				return
			default:
			}
			switch o.order {
			case start, seat:
				c.launch(o.number, 0, false, o.order == start)
			case renew:
				c.renew()
			case again:
				c.restart()
			case factory:
				c.rebuild(o.number)
			case stop:
				c.end()
			case reset:
				c.reset()
			}
		}
	}
}

// reset asks the running process to reset, or starts it over where a port has another address, which the emulator takes only as
// it starts. A failed ask is dropped: it means the monitor has broken, and the run's own monitor goroutine tells that loss.
func (c *Controller) reset() {
	c.mu.Lock()
	r, said := c.cur, c.ends
	c.ends = nil
	c.mu.Unlock()
	if r == nil || r.client == nil {
		return
	}
	if r == said || len(c.Waiting()) > 0 {
		c.relaunch(r, r.over)
		return
	}
	_ = r.client.Run(r.ctx, "system_reset", nil)
}

// end ends the run that is under way, if there is one, as the controller's own doing.
func (c *Controller) end() {
	c.mu.Lock()
	r := c.cur
	c.cur = nil
	if r != nil {
		r.ours = true
	}
	c.mu.Unlock()
	if r != nil {
		c.finish(r)
	}
}

// finish ends the process of r and what reads it, and returns once it is gone.
func (c *Controller) finish(r *run) {
	r.cancel()
	if r.proc != nil {
		r.proc.Finish(c.cfg.Clock, r.client)
	}
}

// lose ends r and tells that it is lost, unless it was ours to end or has been told. The run is taken off the controller at
// once, so that a start that comes while it is ended is not taken for one that runs; that start waits for it to end.
func (c *Controller) lose(r *run) {
	c.mu.Lock()
	if r.ours || r.lost {
		c.mu.Unlock()
		return
	}
	r.lost = true
	if c.cur == r {
		c.cur, c.gone = nil, true
	}
	c.mu.Unlock()
	c.hookLosing()
	c.finish(r)
	if r.proc != nil {
		c.keepConsole(r)
	}
	c.tell(Word{Kind: Lost, Run: r.number})
}

// keepConsole writes the console's last text of r to the controller's directory and says so in the log. No start after
// r's has begun by then: a start waits for every goroutine of the run before it.
func (c *Controller) keepConsole(r *run) {
	c.files.Lock()
	defer c.files.Unlock()
	path := filepath.Join(c.cfg.Directory, consoleFile)
	if os.WriteFile(path, r.ring.text(), 0o600) != nil {
		c.logLine("the console's last text could not be written to the controller's directory")
		return
	}
	c.logLine("the console's last text is in " + path)
}

// freshConsole takes away the console's file of the start before.
func (c *Controller) freshConsole() error {
	c.files.Lock()
	defer c.files.Unlock()
	if err := os.Remove(filepath.Join(c.cfg.Directory, consoleFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// spawn starts the emulator on the controller's arguments and brings its monitor up. The run is the controller's current one
// from before the emulator runs, so that interrupt reaches it; the caller ends it where an error comes back.
func (c *Controller) spawn(console bool, number uint64) (*run, error) {
	r := &run{refused: &refusal{}, ring: newRing(), number: number,
		posts: &posts{wake: make(chan struct{}, 1)}, reset: make(chan struct{}, 1), rebooted: make(chan struct{}, 1)}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		r.cancel()
		return nil, ErrStart
	}
	if console {
		c.cur, c.last, c.gone = r, r, false
	}
	c.mu.Unlock()
	drained := make(chan struct{})
	proc, err := qemu.Start(child.Command{Path: c.cfg.QEMU, Args: c.args, Dir: c.cfg.Directory,
		Stderr: io.MultiWriter(r.refused, child.Capped(&c.logMu, c.cfg.Log, child.MaxStderr)),
		Drain:  func(p *child.Process) { defer close(drained); c.drain(p, r.ring) }})
	if err != nil {
		return r, ErrNoQEMU
	}
	c.goroutine(r, func() { <-drained })
	c.mu.Lock()
	r.proc = proc
	c.mu.Unlock()
	client, err := qmp.New(r.ctx, proc.Monitor, qmp.Options{Clock: c.cfg.Clock,
		Handler: func(e qmp.Event) { c.event(r, e) }})
	if errors.Is(err, qmp.ErrLate) {
		return r, ErrLate
	}
	if err != nil {
		return r, ErrStart
	}
	c.mu.Lock()
	r.client = client
	c.mu.Unlock()
	return r, nil
}

// forwarded is spawn, made again on a fresh UDP port where the emulator could not forward the one it was given, which
// another program may have taken since it was chosen. A run that failed so has ended, unseen; after forwardTries launches,
// or one on a port that the settings fixed, the error is ErrForward and the run is nil. The port is moved after the last
// launch too, so that the next start does not begin on it.
func (c *Controller) forwarded(console bool, number uint64) (*run, error) {
	var refused []int
	for tries := 1; ; tries++ {
		r, err := c.spawn(console, number)
		if err == nil || r == nil || c.PacketAddr() == nil {
			return r, err
		}
		c.finish(r) // what it wrote is all taken once it has gone
		if !r.refused.said() {
			return r, err
		}
		c.mu.Lock()
		if c.cur == r {
			c.cur = nil
		}
		refused = append(refused, c.packets.Port)
		c.mu.Unlock()
		r.gs.Wait() // as a launch waits for the run before it
		if !c.repick || c.movePackets(refused) != nil || tries == forwardTries {
			return nil, ErrForward
		}
	}
}

// movePackets moves the UDP forward to a fresh port, none of those refused.
func (c *Controller) movePackets(refused []int) error {
	old := c.PacketAddr().(*net.UDPAddr)
	for range forwardTries {
		a, err := resolve(net.JoinHostPort(old.IP.String(), "0"))
		if err != nil {
			return err
		}
		if !slices.Contains(refused, a.Port) {
			c.mu.Lock()
			c.packets = a
			c.mu.Unlock()
			return c.command()
		}
	}
	return ErrForward
}

// refusal notes whether the emulator's standard error said that the UDP forward could not be set up; the words may come
// split across writes.
type refusal struct {
	tail []byte
	seen bool
}

func (f *refusal) Write(b []byte) (int, error) {
	if !f.seen {
		f.tail = append(f.tail, b...)
		f.seen = bytes.Contains(f.tail, []byte(refusedForward))
		f.tail = f.tail[max(0, len(f.tail)-len(refusedForward)+1):]
	}
	return len(b), nil
}

// said is read once the process has been waited for.
func (f *refusal) said() bool { return f.seen }

// goroutine runs f on a goroutine of r that Close, and the start after r's, wait for. It is called on the controller's loop,
// or in Open before the loop runs.
func (c *Controller) goroutine(r *run, f func()) {
	c.wg.Add(1)
	r.gs.Add(1)
	go func() {
		defer c.wg.Done()
		defer r.gs.Done()
		f()
	}()
}

// drain reads the console to its end and never waits: one that is read in bursts holds the firmware up at each write, and
// slows its boot several times over.
func (c *Controller) drain(p *child.Process, to *ring) {
	buf := make([]byte, 4096)
	for {
		n, err := p.Console.Read(buf)
		if n > 0 {
			_, _ = to.Write(buf[:n])
			if c.cfg.Console != nil {
				_, _ = c.cfg.Console.Write(buf[:n])
			}
			c.hookConsole(to)
		}
		if err != nil {
			return
		}
	}
}

// proof launches the emulator once, stopped, to see that it runs and greets and has the analog inputs of the
// recipe, and to ask its version, and ends it.
func (c *Controller) proof() error {
	r, err := c.forwarded(false, 0)
	if errors.Is(err, ErrForward) {
		return err
	}
	if r == nil {
		return ErrStart
	}
	if err == nil {
		c.version, err = versionOf(r)
	}
	if err == nil {
		_, err = c.newAnalog(r)
	}
	c.finish(r)
	return err
}

// versionOf asks the emulator of r for its version.
func versionOf(r *run) (string, error) {
	answer, err := r.client.Query(r.ctx, "query-version", nil)
	var v struct {
		QEMU    struct{ Major, Minor, Micro int }
		Package string
	}
	if err != nil || json.Unmarshal(answer, &v) != nil {
		return "", ErrStart
	}
	version := fmt.Sprintf("%d.%d.%d", v.QEMU.Major, v.QEMU.Minor, v.QEMU.Micro)
	if v.Package != "" {
		version += " (" + v.Package + ")"
	}
	return version, nil
}

// fail tells that the start of the number came to nothing, which leaves the controller lost.
func (c *Controller) fail(kind Kind, number uint64) {
	c.mu.Lock()
	c.gone = true
	c.mu.Unlock()
	c.tell(Word{Kind: kind, Run: number})
}

// launch starts a run, if none is, and lets it go. It first waits for the run before to have ended, with its goroutines, so
// that no two processes share the storage and every word of that run is queued before this one launches. powered says that
// this is a start of the controller's power that its computer had lost too, not a start over, one of storage built again or
// one beside a computer that ran on.
func (c *Controller) launch(number uint64, restarts int, over, powered bool) {
	c.mu.Lock()
	running, last := c.cur != nil, c.last
	c.mu.Unlock()
	if running {
		return
	}
	if last != nil {
		last.gs.Wait()
	}
	if c.renewed && !c.rebuilt(number) {
		return
	}
	macs := c.cfg.MACs()
	c.mu.Lock()
	c.macs = macs
	c.mu.Unlock()
	err := c.command()
	if err == nil {
		err = reconcile(c.cfg.Directory, c.cfg.Recipe, macs, c.defaultsAt)
	}
	switch {
	case errors.Is(err, errUnreadable):
		c.logLine("the boot environment of the boot flash holds something unreadable, which was left as it was")
	case err != nil:
		c.logLine("the boot environment could not be written")
		c.fail(Unstarted, number)
		return
	}
	if c.freshConsole() != nil {
		c.logLine("the console's file of the start before could not be removed")
	}
	r, err := c.forwarded(true, number)
	if errors.Is(err, ErrForward) {
		c.logLine("the emulator could not set up the forward of the UDP service, on any port it was given")
		c.fail(Lost, number)
		return
	}
	if r == nil {
		return
	}
	c.mu.Lock()
	r.restarts += restarts
	r.over = over
	c.mu.Unlock()
	if err != nil {
		c.lose(r)
		return
	}
	c.goroutine(r, func() {
		<-r.client.Done()
		c.lose(r)
	})
	c.keepParts(r)
	c.keepUART(r)
	c.keepESPI(r)
	w := c.newWire(r, powered)
	if w != nil && w.rest() != nil {
		c.lose(r)
		return
	}
	inputs, err := c.newAnalog(r) // before the firmware runs, which measures the converter's offset as its driver loads
	if err != nil {
		c.lose(r)
		return
	}
	k := &keeper{c: c, r: r}
	if c.keepsDate() {
		k.write() // before the firmware runs: detaching lets it, and so does the order after
	}
	if r.client.Run(r.ctx, "cont", nil) != nil {
		c.lose(r) // a process that does not go is of no use, whatever its monitor said
		return
	}
	if w != nil {
		c.goroutine(r, func() { c.watch(r, w) })
	}
	if inputs != nil {
		c.goroutine(r, func() { c.keepVolts(inputs) })
	}
	if c.cfg.Recipe.PostCodes {
		c.goroutine(r, func() { c.writePosts(r) })
	}
	c.goroutine(r, func() { c.tend(k) })
	bound := c.cfg.Clock.NewTimer(c.cfg.Recipe.Ready.Within)
	tick := c.cfg.Clock.NewTimer(pollEvery)
	c.goroutine(r, func() { c.poll(r, bound, tick) })
}

func (c *Controller) logLine(s string) {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	_, _ = c.cfg.Log.Write([]byte(s + "\n"))
}

// event takes an event of the monitor: a reset the firmware made of its own is a restart.
func (c *Controller) event(r *run, e qmp.Event) {
	if e.Name != resetName {
		return
	}
	c.nudgeLines()
	c.cutLinks(r)
	r.posts.drop()
	var d struct{ Guest bool }
	if json.Unmarshal(e.Data, &d) == nil && d.Guest {
		c.mu.Lock()
		r.restarts++
		c.mu.Unlock()
		c.tell(Word{Kind: Restarted, Run: r.number})
	}
	signal(r.reset) // after the count, which a start over carries
	signal(r.rebooted)
	c.hookReset()
}

// tell queues a word for the teller. A firmware that resets in a loop while Tell is away says no more with the resets that
// follow the one that waits last.
func (c *Controller) tell(w Word) {
	c.mu.Lock()
	if n := len(c.words); w.Kind == Restarted && n > 0 && c.words[n-1] == w {
		c.mu.Unlock()
		return
	}
	c.words = append(c.words, w)
	c.mu.Unlock()
	c.hookQueued(w)
	signal(c.tellers)
}

// teller tells the words one at a time, until Close. Close waits for it, so that no word is told once Close has returned.
func (c *Controller) teller() {
	defer close(c.tellerDone)
	defer c.hookTellerGone()
	for {
		select {
		case <-c.tellers:
		case <-c.quit:
			return
		}
		for {
			c.mu.Lock()
			if c.closed || len(c.words) == 0 {
				c.mu.Unlock()
				break
			}
			w := c.words[0]
			c.words = c.words[1:]
			c.mu.Unlock()
			c.cfg.Tell(w)
		}
	}
}

// poll asks the service for its root every second until it answers, which is told as Ready, and then again after each reset of
// the firmware until it answers. A bound that passes first is told, as NotReady before the first answer and as Silent after
// it, and the asking goes on; an answer that comes after that is told as Ready. A reset while the service is asked for does
// not put the bound off.
func (c *Controller) poll(r *run, bound, tick clock.Timer) {
	miss := NotReady
	for c.await(r, bound, tick, miss) {
		select {
		case <-r.rebooted:
		case <-r.ctx.Done():
			return
		}
		miss = Silent
		bound = c.cfg.Clock.NewTimer(c.cfg.Recipe.Ready.Within)
		tick = c.cfg.Clock.NewTimer(pollEvery)
	}
}

// await asks until the service answers, and says whether it did before the run ended. A bound that passes first is told as
// miss.
func (c *Controller) await(r *run, bound, tick clock.Timer, miss Kind) bool {
	defer func() { bound.Stop(); tick.Stop() }()
	passed, missed := bound.C(), false
	c.hookPollWait()
	for {
		select {
		case <-tick.C():
			select {
			case <-r.rebooted: // the ask that follows is of the firmware as it is after that reset
			default:
			}
			if c.try(r) {
				if miss == NotReady || missed {
					c.mu.Lock()
					w := Word{Kind: Ready, Run: r.number, Restarts: r.restarts}
					c.mu.Unlock()
					c.tell(w)
				}
				return true
			}
			tick = c.cfg.Clock.NewTimer(pollEvery)
			c.hookPollWait()
		case <-passed:
			passed, missed = nil, true
			c.mu.Lock()
			w := Word{Kind: miss, Run: r.number, Restarts: r.restarts}
			c.mu.Unlock()
			c.keepConsole(r)
			c.tell(w)
		case <-r.ctx.Done():
			return false
		}
	}
}

// try asks once, for as long as tryBound on the controller's clock.
func (c *Controller) try(r *run) bool {
	ctx, cancel := clock.WithTimeout(r.ctx, c.cfg.Clock, tryBound)
	defer cancel()
	// The host is an address so that, as a client that reached the firmware by its address would, the poll names no server.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://127.0.0.1/redfish/v1/", nil)
	if err != nil {
		return false
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// client is the poll's: the firmware's own certificate is what answers, and nothing is sent that it could keep. A redirect
// is not followed, as it could lead anywhere the firmware names, and is no answer of the service.
func client(dial func(context.Context) (net.Conn, error)) *http.Client {
	return &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true,
			DialContext:     func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}}, //nolint:gosec // see above
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// dialBacklog connects to the socket at path, again on clk while its backlog is full.
func dialBacklog(ctx context.Context, clk clock.Clock, path string) (net.Conn, error) {
	var d net.Dialer
	for tries := 0; ; tries++ {
		conn, err := d.DialContext(ctx, "unix", path)
		if !errors.Is(err, syscall.EAGAIN) || tries == backlogTries {
			return conn, err
		}
		if clock.Wait(ctx, clk, backlogStep) != nil {
			return nil, err
		}
	}
}
