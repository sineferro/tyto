// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"io"
	"slices"
	"strconv"
)

// The closed words of the snapshot and of a statechart's regions, for the golden.
var (
	SnapshotMembers = tops
	SnapshotFormat  = strconv.Itoa(snapshotFormat)
	ChartRegions    = chartRegions
	Events          = eventWords
	Requests        = requestWords
	ResetClasses    = resetClassWords
	Regions         = regionWords
	Items           = itemWords
	Faults          = faultWords
	Classes         = classWords
)

const Propagate = propagateWord

// SetLimits sets the snapshot limits until the function it returns restores them.
func SetLimits(bytes, entries, text int) func() {
	b, e, t := maxSnapshot, maxEntries, maxText
	maxSnapshot, maxEntries, maxText = bytes, entries, text
	return func() { maxSnapshot, maxEntries, maxText = b, e, t }
}

// SetQuantities sets how many quantities a machine holds until the function it returns restores it.
func SetQuantities(n int) func() {
	q := maxQuantities
	maxQuantities = n
	return func() { maxQuantities = q }
}

// SetHistory sets the event stream's own limits until the function it returns restores them.
func SetHistory(events, bytes int) func() {
	e, b := maxHistEvents, maxHistBytes
	maxHistEvents, maxHistBytes = events, bytes
	return func() { maxHistEvents, maxHistBytes = e, b }
}

// SetSettings sets how many settings a computer holds until the function it returns restores it.
func SetSettings(n int) func() {
	s := maxSettings
	maxSettings = n
	return func() { maxSettings = s }
}

// SetSettingBytes sets how many bytes of settings a computer holds until the function it returns restores it.
func SetSettingBytes(n int) func() {
	s := maxSettingBytes
	maxSettingBytes = n
	return func() { maxSettingBytes = s }
}

// SetMedia sets how many attachments a computer holds until the function it returns restores it.
func SetMedia(n int) func() {
	m := maxMedia
	maxMedia = n
	return func() { maxMedia = m }
}

// SetCables sets how many cables a computer holds out until the function it returns restores it.
func SetCables(n int) func() {
	c := maxCables
	maxCables = n
	return func() { maxCables = c }
}

// SetLinksDown sets how many ports a computer has with a link that is down until the function it returns restores it.
func SetLinksDown(n int) func() {
	d := maxLinksDown
	maxLinksDown = n
	return func() { maxLinksDown = d }
}

// SetOrders sets how many orders wait for a backend until the function it returns restores it.
func SetOrders(n int) func() {
	o := maxOrders
	maxOrders = n
	return func() { maxOrders = o }
}

// SetConsole sets how many bytes a console keeps each way until the function it returns restores them.
func SetConsole(output, typed int) func() {
	o, t := maxOutput, maxTyped
	maxOutput, maxTyped = output, typed
	return func() { maxOutput, maxTyped = o, t }
}

// Order is the order the machine runs transitions of one computer due at one instant, by their events.
func Order(events []string) []string {
	p := make([]pending, len(events))
	for i, ev := range events {
		p[i] = pending{Target: "host", Event: ev}
	}
	slices.SortFunc(p, pending.compare)
	out := make([]string, len(p))
	for i := range p {
		out[i] = p[i].Event
	}
	return out
}

// SetSettleSteps sets how many instants Settle steps through until the function it returns restores it.
func SetSettleSteps(n int) func() {
	s := maxSettleSteps
	maxSettleSteps = n
	return func() { maxSettleSteps = s }
}

// Restore replaces the machine's state with a snapshot's, as one batch, or changes nothing.
func (m *Core) Restore(r io.Reader) error {
	select {
	case <-m.w.quit:
		return ErrStopped
	default:
	}
	img, err := m.Prepare(r)
	if err != nil {
		return err
	}
	return m.Install(img, nil)
}

// SampleAnew has the next tick sample every signal, with nothing kept of the ticks before.
func (m *Core) SampleAnew() {
	m.submit(func() { m.samples.by, m.samples.same, m.spare = m.sig.graph.Sampler(), false, scratch{} })
}
