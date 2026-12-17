// SPDX-License-Identifier: BSD-3-Clause

package belief

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// ByStale is the cause of a difference that only a surface's staleness makes: the surface shows what it held when it
// went stale.
const ByStale = "stale"

// Sample is a metric report entry as a surface that went stale held it: its value, and when its refresh was on the
// controller's clock.
type Sample struct {
	Value machine.Value
	At    time.Time
}

// Frozen is view as a stale surface holds it: its values and the samples of the report entries as they stood, answered
// at the time of clk, and memories, what each controller held of its own, by id. A view that holds a controller's beliefs
// keeps them under it, as Truth reads them.
func Frozen(view machine.Instant, clk clock.Clock, samples map[string]Sample,
	memories map[string]*controller.Memory) machine.Instant {
	return frozen{Instant: view, clk: clk, samples: samples, memories: memories}
}

type frozen struct {
	machine.Instant
	clk      clock.Clock
	samples  map[string]Sample
	memories map[string]*controller.Memory
}

func (f frozen) Now() time.Time { return f.clk.Now() }

// Sample is the report entry id as the view held it.
func (f frozen) Sample(id string) (machine.Value, time.Time, bool) {
	s, ok := f.samples[id]
	return s.Value, s.At, ok
}

// Memory is what the controller id held of its own as the view was taken.
func (f frozen) Memory(id string) *controller.Memory { return f.memories[id] }

// StaleReport is the report of a controller that has no beliefs, which a surface shows as copy where the truth is
// another: each key of keys where they differ is a row, by stale from since.
func StaleReport(controller string, copy, truth machine.Instant, keys []machine.Key, since time.Time) Report {
	r := report(controller, nil, shown{}, truth)
	r.Differs, r.Unlisted = staled(nil, copy, truth, keys, since)
	return r
}

// Stale is the report of the controller where a surface of it shows copy, which it took as it went stale at since: the
// rows are each key of keys, and each the controller believes otherwise than the truth, where the copy and the truth
// differ. A row the controller's belief explains, the copy holding its value, has the belief's cause; any other is by
// stale.
func (b *Machine) Stale(copy machine.Instant, keys []machine.Key, since time.Time) Report {
	b.mu.Lock()
	defer b.mu.Unlock()
	truth := b.m.View()
	r := report(b.id, b.armed, b.shown, truth)
	r.Differs, r.Unlisted = staled(b.shown.overlay, copy, truth, keys, since)
	return r
}

// staled are the differences between copy and truth at keys and at the keys of overlay, at most maxDiffers of them in
// key order, and how many more there are.
func staled(overlay map[machine.Key]row, copy, truth machine.Instant, keys []machine.Key, since time.Time) (
	[]Differ, int) {
	all := map[machine.Key]bool{}
	for _, k := range keys {
		all[k] = true
	}
	for k := range overlay {
		all[k] = true
	}
	out, unlisted := []Differ{}, 0
	for _, k := range slices.SortedFunc(maps.Keys(all), cmp.Compare[machine.Key]) {
		shown, held := copy.Value(k)
		real, there := truth.Value(k)
		if shown == real && held == there {
			continue
		}
		if len(out) >= maxDiffers {
			unlisted++
			continue
		}
		d := Differ{Key: k.String(), Surface: "redfish", Cause: Cause{By: ByStale, At: since}}
		if there {
			d.Truth = &real.Text
		}
		if held {
			d.Belief = &shown.Text
		}
		if o, ok := overlay[k]; ok && o.value == shown && !o.gone == held {
			d.Cause = o.cause
		}
		out = append(out, d)
	}
	return out, unlisted
}
