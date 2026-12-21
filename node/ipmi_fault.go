// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"slices"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/ipmi"
)

// maxDelayed is the most requests over IPMI that faults hold back at once. One more is dropped, and uses none of its fault's
// count.
const maxDelayed = 256

// delays are the requests that a latency holds back, the first that is due before the others. One timer and the goroutine
// that answers the datagrams serve them all, so that however many wait they take no goroutine.
type delays struct {
	clk   clock.Clock
	rows  []delayed
	timer clock.Timer // of the first or of what due was given, nil for none
}

type delayed struct {
	at      time.Time
	process uint64 // which holds it, by how many had ended
	in      *datagram
	answer  func(served bool) []byte
}

// add has a process hold a request back for d, and says whether there was room for it.
func (w *delays) add(d time.Duration, process uint64, in *datagram, answer func(bool) []byte) bool {
	if len(w.rows) == maxDelayed {
		return false
	}
	at := w.clk.Now().Add(d)
	i := len(w.rows)
	for ; i > 0 && w.rows[i-1].at.After(at); i-- {
	}
	w.rows = slices.Insert(w.rows, i, delayed{at, process, &datagram{from: in.from, pc: in.pc, control: in.control}, answer})
	return true
}

func (w *delays) stop() {
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
}

// due gives word once the first is due or, unless it is zero, at next where that is sooner. It is nil where nothing waits.
func (w *delays) due(next time.Time) <-chan time.Time {
	w.stop()
	if len(w.rows) > 0 && (next.IsZero() || w.rows[0].at.Before(next)) {
		next = w.rows[0].at
	}
	if next.IsZero() {
		return nil
	}
	w.timer = w.clk.NewTimer(next.Sub(w.clk.Now()))
	return w.timer.C()
}

// next takes the first that another process held, which has ended, or else the first where it is due.
func (w *delays) next(process uint64) (delayed, bool) {
	i := slices.IndexFunc(w.rows, func(d delayed) bool { return d.process != process })
	if i < 0 {
		if len(w.rows) == 0 || w.rows[0].at.After(w.clk.Now()) {
			return delayed{}, false
		}
		i = 0
	}
	taken := w.rows[i]
	w.rows = slices.Delete(w.rows, i, i+1)
	return taken, true
}

// faultTable is the node's protocol faults as the operator sets them: one of IPMI needs a node that serves it.
type faultTable struct {
	*fault.Table
	ipmi     bool
	emulated bool // the BMC is a firmware's, whose requests and answers the node never reads
}

var errNoIPMI = operator.Invalid("no-ipmi", errors.New("node: a fault of a surface that the node serves at no level"))

func (t faultTable) Add(f fault.Fault) (fault.Listed, error) {
	if t.emulated && !connectionLevel(f) {
		return fault.Listed{}, errEmulatedRequest
	}
	if _, of := f.(ipmi.Fault); of && !t.ipmi {
		return fault.Listed{}, errNoIPMI
	}
	l, err := t.Table.Add(f)
	if errors.Is(err, fault.ErrFull) {
		err = operator.Invalid("faults-full", err)
	}
	return l, err
}

func (t faultTable) Clear(id int) error { return notHeld(t.Table.Clear(id)) }
