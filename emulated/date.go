// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/emulated/gdbport"
	"github.com/sineferro/tyto/internal/nodeclock"
)

const (
	dateEvery   = 5 * time.Second // how often the firmware's clock is read
	dateConfirm = time.Second     // between a read that differs and the one that says it does
	portBound   = 3 * time.Second // one write through the debug port, on the controller's clock
	dateStep    = 2 * time.Second // the least difference that is a set
	maxReading  = 256             // bytes of the monitor's answer
)

// portPath is where the emulator's debug port listens.
func portPath(dir string) string { return filepath.Join(dir, "gdb.sock") }

// keeper is the date of one run's firmware, which the run's own goroutine alone holds once the firmware runs.
type keeper struct {
	c       *Controller
	r       *run
	written bool // the last write took, without which what the registers hold is no date of the firmware's
	said    bool // that a write did not take has been logged
	again   bool // that the environment was wiped again after a start over has been logged
}

// keepsDate says whether the firmware is given a date.
func (c *Controller) keepsDate() bool { return c.cfg.Recipe.Clock != nil && c.cfg.Time != nil }

// write sets the firmware's clock through the debug port, which needs no patch of the emulator: its clock has no time until
// something sets it, and forgets it at a reset.
func (k *keeper) write() {
	c := k.c
	ctx, cancel := context.WithCancel(k.r.ctx)
	defer cancel()
	defer c.cfg.Clock.AfterFunc(portBound, cancel).Stop()
	cause := "the port could not be reached"
	conn, err := c.dialPort(ctx)
	if err == nil {
		defer conn.Close()
		defer context.AfterFunc(ctx, func() { conn.Close() })()
		err = gdbport.Poke(conn, clockWords(c.cfg.Recipe.Clock.At, c.cfg.Time().UTC()))
		cause = "the port answered other than expected"
		if ctx.Err() != nil {
			cause = "the port did not answer in time"
		}
	}
	k.written = err == nil
	if err != nil && !k.said && k.r.ctx.Err() == nil {
		k.said = true
		c.logLine("the date of the firmware's clock could not be set through the emulator's debug port: " + cause)
	}
}

// dialPort connects to the debug port, again after a pause for as long as ctx lasts: the emulator may not listen yet.
func (c *Controller) dialPort(ctx context.Context) (net.Conn, error) {
	for {
		conn, err := new(net.Dialer).DialContext(ctx, "unix", portPath(c.cfg.Directory))
		if err == nil {
			return conn, nil
		}
		if err := nodeclock.Wait(ctx, c.cfg.Clock, redialEvery); err != nil {
			return nil, err
		}
	}
}

// clockWords are the writes that set the clock whose registers are at at to t: unlocked, the two counters, running.
func clockWords(at uint32, t time.Time) []gdbport.Word {
	day := uint32(t.Day()<<24 | t.Hour()<<16 | t.Minute()<<8 | t.Second()) //nolint:gosec // fields of a date
	month := uint32(t.Year()/100<<16 | t.Year()%100<<8 | int(t.Month()))   //nolint:gosec // fields of a date
	return []gdbport.Word{{At: at + 16, Value: 2}, {At: at, Value: day}, {At: at + 4, Value: month}, {At: at + 16, Value: 1}}
}

// parseRTC is the time the answer of the monitor says the two counters hold. Counters that hold no date, as those never set,
// are none.
func parseRTC(answer []byte) (time.Time, bool) {
	var text string
	if len(answer) > maxReading || json.Unmarshal(answer, &text) != nil {
		return time.Time{}, false
	}
	_, rest, ok := strings.Cut(text, ": ")
	fields := strings.Fields(rest)
	if !ok || len(fields) != 2 {
		return time.Time{}, false
	}
	var w [2]uint32
	for i, f := range fields {
		n, err := strconv.ParseUint(f, 0, 32)
		if err != nil {
			return time.Time{}, false
		}
		w[i] = uint32(n)
	}
	day, hour, minute, second := int(w[0]>>24&31), int(w[0]>>16&31), int(w[0]>>8&63), int(w[0]&63)
	year, month := int(w[1]>>16&255*100+w[1]>>8&127), time.Month(w[1]&15)
	t := time.Date(year, month, day, hour, minute, second, 0, time.UTC)
	if year < 1970 || w[1]>>8&127 > 99 || t.Year() != year || t.Month() != month || t.Day() != day || t.Hour() != hour ||
		t.Minute() != minute || t.Second() != second {
		return time.Time{}, false
	}
	return t, true
}

// read is the firmware's clock, how far it is from the controller's clock as the query was asked, and whether it lies a step
// or more outside the controller's clock taken before and after the query, so that the monitor's latency is never a set. It
// is none where the registers hold no date, the monitor would not say, or a reset came after the one that seen counts.
func (k *keeper) read(seen uint64) (at time.Time, off time.Duration, out, ok bool) {
	before := k.c.cfg.Time().Truncate(time.Second) // the registers hold whole seconds
	answer, now, err := k.r.client.Query("human-monitor-command",
		map[string]any{"command-line": fmt.Sprintf("xp /2wx %#x", k.c.cfg.Recipe.Clock.At)}, resetName)
	after := k.c.cfg.Time()
	if err != nil || now > seen {
		return time.Time{}, 0, false, false
	}
	if at, ok = parseRTC(answer); ok {
		off = at.Sub(before)
		out = off <= -dateStep || at.Sub(after) >= dateStep
	}
	return at, off, out, ok
}

// look takes a set the firmware made: a read that is a step or more off, and as far off on a second read. One that differs
// from the first was taken while the firmware wrote.
func (k *keeper) look() {
	if !k.written || k.c.cfg.TimeSet == nil {
		return
	}
	seen := k.r.client.Seen(resetName)
	_, first, out, ok := k.read(seen)
	if !ok || !out {
		return
	}
	wait := k.c.cfg.Clock.NewTimer(dateConfirm)
	k.c.hookConfirm()
	select {
	case <-wait.C():
	case <-k.r.ctx.Done():
		wait.Stop()
		return
	}
	at, second, out, ok := k.read(seen)
	if ok && out && (second-first).Abs() < dateStep {
		k.c.cfg.TimeSet(at)
		k.c.hookTimeSet()
	}
}

// resume continues a machine that a write which failed left stopped: the port stops it while attached, and a connection
// the emulator took only after tyto gave up stops it after the order that would have continued it.
func (k *keeper) resume() {
	answer, _, err := k.r.client.Query("query-status", nil, "")
	var state struct{ Status string }
	if err == nil && json.Unmarshal(answer, &state) == nil && (state.Status == "debug" || state.Status == "paused") {
		_ = k.r.client.Execute("cont")
	}
}

// tend does what a run needs done beside its monitor's handler, until it ends: at each reset, a start over where the boot
// environment has lost the file's variables or a port has another address, else the date written again; and between them the
// date read. Nothing is read at a reset, as the emulator has zeroed the registers before it tells of one.
func (c *Controller) tend(k *keeper) {
	var tick clock.Timer
	defer stopTimer(&tick)
	for {
		if tick == nil && c.keepsDate() {
			tick = c.cfg.Clock.NewTimer(dateEvery)
		}
		select {
		case <-k.r.ctx.Done():
			return
		case <-firing(tick):
			tick = nil
			if !k.written {
				k.resume()
			}
			k.look()
		case <-k.r.reset:
			wiped := c.wiped()
			if wiped && !k.r.over || len(c.Waiting()) > 0 {
				c.startOver(k.r, wiped)
				return
			}
			if wiped && !k.again {
				k.again = true
				c.logLine("the boot environment lost the file's variables again after a start over: the firmware boots as it is")
			}
			if !c.keepsDate() {
				continue
			}
			k.write()
			// The port stops the machine while attached, so one that failed may have left it so.
			if !k.written && k.r.ctx.Err() == nil {
				_ = k.r.client.Execute("cont")
			}
		}
	}
}
