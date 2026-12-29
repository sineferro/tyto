// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
)

// hostPost follows the POST of the computer the BMC powers from one batch of the machine's to the next, for the codes that the
// host writes to its port.
type hostPost struct {
	steps    []step // of the POST, in order
	complete string
	noBoot   string
	progress statekey.Key
	resets   statekey.Key
	hung     statekey.Key

	at   string // the boot progress
	hang string // the state that a fault has the POST stop at
	told int    // how many steps the boot under way has taken
}

// step is a state of POST and the bytes that the host writes as it reaches it: one, or none.
type step struct {
	state string
	codes []byte
}

// postOf is the POST of mo as view holds it: what the host wrote before is not told again.
func (e *Controller) postOf(mo Machine, view machine.Instant) *hostPost {
	h := &hostPost{complete: mo.Host.Complete, noBoot: mo.Host.NoBoot,
		progress: statekey.Region(mo.Computer, statekey.BootProgress), resets: statekey.Region(mo.Computer, statekey.Resets),
		hung: statekey.Faulted(mo.Computer, statekey.FaultPostHang)}
	unfit := 0
	for _, s := range mo.Host.Post {
		code, ok := codeByte(mo.PostCodes[s.State])
		x := step{state: s.State}
		if ok {
			x.codes = []byte{code}
		} else {
			unfit++
		}
		h.steps = append(h.steps, x)
	}
	if e.recipe.PostCodes {
		switch {
		case len(mo.PostCodes) == 0:
			e.node.Log("the set of the %s states no POST codes: its firmware is given none of the host's", e.name())
		case unfit > 0:
			e.node.Log("the %s's firmware is given no POST code at %d of the %d states of the host's POST: what the set states "+
				"there is no byte in hexadecimal", e.name(), unfit, len(h.steps))
		}
	}
	at, _ := view.Value(h.progress)
	hang, _ := view.Value(h.hung)
	h.at, h.hang = at.Text, hang.Text
	h.told = h.index(h.at) + 1
	return h
}

// codeByte is a code as the byte that a host writes: two hexadecimal digits or one, with or without 0x before them.
func codeByte(code string) (byte, bool) {
	digits := strings.TrimPrefix(strings.ToLower(code), "0x")
	n, err := strconv.ParseUint(digits, 16, 8)
	return byte(n), err == nil && len(digits) <= 2
}

func (h *hostPost) index(state string) int {
	return slices.IndexFunc(h.steps, func(s step) bool { return s.state == state })
}

// since is what the host's POST did from was, as the machine that this one replaced left it, to view, which h was made of.
func (h *hostPost) since(was *hostPost, view machine.Instant) emulated.Posted {
	if h.at == was.at {
		return emulated.Posted{}
	}
	h.told = was.told
	now, held := view.Value(h.progress)
	return h.next(machine.Batch{Events: []machine.Event{{Change: machine.Change{Key: h.progress, Value: now, Gone: !held}}}})
}

// next is what the host's POST did in the batch b. A batch holds the last state alone of those that the POST went through in
// it, so the ones between are taken from the POST's order.
func (h *hostPost) next(b machine.Batch) (out emulated.Posted) {
	var moved, hangs bool
	for _, ev := range b.Events {
		now := ev.Value.Text
		if ev.Gone {
			now = ""
		}
		switch ev.Key {
		case h.progress:
			h.at, moved = now, true
		case h.resets:
			h.told, moved = 0, true // the state may be the one it was reset at, which no event tells
		case h.hung:
			h.hang, hangs = now, true
		}
	}
	if !moved {
		out.Rests = hangs && h.hang != "" && h.hang == h.at
		return out
	}
	to := h.index(h.at) + 1
	switch {
	case h.at == h.noBoot && h.noBoot != "":
		to = max(len(h.steps)-1, 0) // it looked for what to boot at the end of its POST, and never came to boot complete
	case to == 0:
		h.told = 0
		out.Rests = true
		return out
	case to <= h.told:
		h.told = 0
	}
	out.Begins = h.told == 0
	for _, s := range h.steps[min(h.told, to):to] {
		out.Codes = append(out.Codes, s.codes...)
	}
	h.told = to
	out.Rests = h.at == h.complete || h.at == h.noBoot || h.at == h.hang
	return out
}
