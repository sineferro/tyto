// SPDX-License-Identifier: BSD-3-Clause

package machine

// Settled says whether the machine, as last published, has come to rest: no transition is scheduled, and no computer whose
// host a backend runs is on with its boot progress short of its end (boot complete, or the host's no-boot state). It also
// gives a channel closed at the machine's next change, shown or of its rest alone, which a caller waits on for the state to
// move; nil once the machine has stopped.
func (m *Core) Settled() (settled bool, changed <-chan struct{}) {
	m.pub.mu.Lock()
	defer m.pub.mu.Unlock()
	return m.pub.rest, m.pub.restMore
}

// atRest is the writer's own reading of the state it last published.
func (m *Core) atRest() bool {
	if len(m.sched.due) > 0 {
		return false
	}
	for c, h := range m.hosts {
		if m.computers[c].att == nil {
			continue
		}
		at := m.head.text(Region(c, BootProgress))
		ended := at == h.Complete || h.NoBoot != "" && at == h.NoBoot
		if m.head.text(Region(c, PowerRegion)) == PowerOn && len(h.Post) > 0 && !ended {
			return false
		}
	}
	return true
}
