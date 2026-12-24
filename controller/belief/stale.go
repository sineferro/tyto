// SPDX-License-Identifier: BSD-3-Clause

package belief

import (
	"maps"
	"slices"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// ByStale is the cause of a difference that only a surface's staleness makes: the surface shows what it held when it
// went stale.
const ByStale = "stale"

// StaleReport is the report of a controller that has no beliefs, which a surface shows as copy where the truth is
// another: each key of keys where they differ is a row, by stale from since.
func StaleReport(controller string, copy, truth machine.Instant, keys []statekey.Key, since time.Time) Report {
	r := report(controller, nil, shown{}, truth)
	r.Differs, r.Unlisted = staled(nil, copy, truth, keys, since)
	return r
}

// Stale is the report of the controller where a surface of it shows copy, which it took as it went stale at since: the
// rows are each key of keys, and each the controller believes otherwise than the truth, where the copy and the truth
// differ. A row the controller's belief explains, the copy holding its value, has the belief's cause; any other is by
// stale.
func (b *Machine) Stale(copy machine.Instant, keys []statekey.Key, since time.Time) Report {
	b.mu.Lock()
	defer b.mu.Unlock()
	truth := b.m.View()
	r := report(b.id, b.armed, b.shown, truth)
	r.Differs, r.Unlisted = staled(b.shown.overlay, copy, truth, keys, since)
	return r
}

// staled are the differences between copy and truth at keys and at the keys of overlay, at most maxDiffers of them in
// key order, and how many more there are.
func staled(overlay map[statekey.Key]row, copy, truth machine.Instant, keys []statekey.Key, since time.Time) (
	[]Differ, int) {
	all := slices.AppendSeq(slices.Clone(keys), maps.Keys(overlay))
	slices.Sort(all)
	out, unlisted := []Differ{}, 0
	for _, k := range slices.Compact(all) {
		shown, held := copy.Value(k)
		real, there := truth.Value(k)
		if shown == real && held == there {
			continue
		}
		if len(out) >= maxDiffers {
			unlisted++
			continue
		}
		cause := Cause{By: ByStale, At: since}
		if o, ok := overlay[k]; ok && o.value == shown && !o.gone == held {
			cause = o.cause
		}
		out = append(out, differ(k, shown.Text, held, truth, cause))
	}
	return out, unlisted
}
