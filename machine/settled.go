// SPDX-License-Identifier: BSD-3-Clause

package machine

// Settled says whether the machine, as last published, has come to rest: no transition is scheduled, and no computer whose
// host a backend runs is on with its boot progress short of its end (boot complete, or the host's no-boot state). It also
// gives a channel closed at the machine's next change, shown or of its rest alone, which a caller waits on for the state to
// move; nil once the machine has stopped.
func (m *Core) Settled() (settled bool, changed <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rest, m.restMore
}

// atRest is the writer's own reading of the state it last published.
func (m *Core) atRest() bool {
	if len(m.sched) > 0 {
		return false
	}
	for c := range m.backed {
		h := m.hosts[c]
		at := m.head.text(Region(c, BootProgress))
		ended := at == h.Complete || h.NoBoot != "" && at == h.NoBoot
		if m.head.text(Region(c, PowerRegion)) == PowerOn && len(h.Post) > 0 && !ended {
			return false
		}
	}
	return true
}
