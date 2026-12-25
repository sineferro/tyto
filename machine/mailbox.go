// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"maps"
	"slices"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/backend"
)

// Boot is the boot request a computer consumes at its next boot: a target and mode, opaque to the machine,
// and the boot entry a one-time next-boot target names. An empty Target clears the request, and an empty Mode
// the mode; a request that is not Continuous is consumed at boot complete, its mode kept. A Disabled request holds
// its target and mode, and no boot consumes it. One that Lapses is the end that a controller gives a request of its own accord,
// which no write asked it for. A computer that a backend runs consumes only the request its boot was given, so one written
// after the boot began waits for the next.
type Boot struct {
	Computer, Target, Mode, Next string
	Continuous, Disabled, Lapses bool
	// Ask is the hold of the computer's start for its BIOS that the request answers, from its controller: the request is
	// taken, an empty one meaning none, and the host starts. An answer to a hold that is over is refused.
	Ask   uint64
	Order []string // the boot order written with the request; nil leaves it
}

func (a Boot) form(m *Core, from Source) (scope, bool) {
	return scope{computer: a.Computer}, m.isComputer(a.Computer) && savable(a.Target) && savable(a.Mode) && savable(a.Next) &&
		bootable(a.Order) && (a.Ask == 0 || from.Kind == Controller)
}

func (a Boot) do(m *Core, tx *txn, _ Source) Result {
	if a.Ask != 0 && !m.answered(tx, a) {
		return refused(staleAsk)
	}
	m.boot(tx, a)
	if a.Order != nil {
		tx.reorder(a.Computer, orderText(a.Order))
	}
	if a.Ask != 0 {
		m.boots(tx, tx.at, a.Computer, backend.Reset)
	}
	return Result{}
}

// BootOrder is the boot entry order a computer's firmware reads.
type BootOrder struct {
	Computer string
	Entries  []string
}

func (a BootOrder) form(m *Core, _ Source) (scope, bool) {
	return scope{computer: a.Computer}, m.isComputer(a.Computer) && bootable(a.Entries)
}

func (a BootOrder) do(m *Core, tx *txn, _ Source) Result {
	tx.reorder(a.Computer, orderText(a.Entries))
	return Result{}
}

// Stage queues settings a computer applies at its next POST, or applies them now where Now is set. A setting named
// BootEntries or BootMode is the boot order or mode the mailbox takes then.
type Stage struct {
	Computer string
	Settings map[string]string
	Now      bool
}

func (a Stage) form(m *Core, _ Source) (scope, bool) {
	for name, v := range a.Settings {
		if name == "" || statekey.Staged(a.Computer, name).Class() == 0 || statekey.Setting(a.Computer, name).Class() == 0 ||
			!savable(v) ||
			!stagedText(name, v) {
			return scope{}, false
		}
	}
	return scope{computer: a.Computer}, m.isComputer(a.Computer) && len(a.Settings) > 0
}

// do queues settings for a computer's next POST, or applies them now, unless the computer would then hold more
// settings, or more bytes of them, than it can. Applying them never adds to either.
func (a Stage) do(m *Core, tx *txn, _ Source) Result {
	names, size := map[string]struct{}{}, 0
	for _, class := range []statekey.KeyClass{statekey.StagedKey, statekey.SettingKey} {
		for _, k := range tx.keys(class, a.Computer) {
			name := k.Name()
			names[name] = struct{}{}
			if v, replaced := a.Settings[name]; replaced && class == statekey.StagedKey {
				size -= len(tx.text(k)) - len(v)
			}
			size += len(name) + len(tx.text(k))
		}
	}
	for name, v := range a.Settings {
		if _, staging := tx.get(statekey.Staged(a.Computer, name)); !staging {
			size += len(name) + len(v)
		}
		names[name] = struct{}{}
	}
	if len(names) > maxSettings || size > maxSettingBytes {
		return invalid
	}
	for _, name := range slices.Sorted(maps.Keys(a.Settings)) {
		if a.Now {
			applySetting(tx, a.Computer, name, a.Settings[name])
			continue
		}
		tx.put(statekey.Staged(a.Computer, name), a.Settings[name])
	}
	return Result{}
}

// applySetting sets one of a computer's settings as its firmware reads it: the boot order and mode in the mailbox, any
// other among its settings.
func applySetting(tx *txn, computer, name, v string) {
	switch name {
	case statekey.BootEntries:
		tx.reorder(computer, v)
	case statekey.BootMode:
		tx.put(statekey.Region(computer, name), v)
	default:
		tx.put(statekey.Setting(computer, name), v)
	}
}

// bootable says whether entries are a boot order a computer can hold; none are the clearing of it.
func bootable(entries []string) bool {
	return !slices.Contains(entries, "") && savable(backend.EntriesText(entries))
}

// orderText is a boot order as a computer's region has it, "" for none.
func orderText(entries []string) string {
	if len(entries) == 0 {
		return ""
	}
	return backend.EntriesText(entries)
}

// reorder writes a computer's boot order as its region has it, "" for none, for its next boot to be given.
func (tx *txn) reorder(computer, text string) {
	tx.ordered = append(tx.ordered, computer)
	tx.putOrDrop(statekey.Region(computer, statekey.BootEntries), text)
}

// stagedText says whether v is a value a setting named name can stage: a boot order a list of entries, none empty,
// and a boot mode not empty.
func stagedText(name, v string) bool {
	switch name {
	case statekey.BootEntries:
		es, ok := backend.ParseEntries(v)
		return ok && len(es) > 0 && !slices.Contains(es, "")
	case statekey.BootMode:
		return v != ""
	}
	return true
}

func (m *Core) boot(tx *txn, a Boot) {
	enabled := statekey.Once
	switch {
	case a.Disabled:
		enabled = statekey.Disabled
	case a.Continuous:
		enabled = statekey.Continuous
	}
	if a.Target == "" {
		a.Next, enabled = "", ""
	}
	tx.putOrDrop(statekey.Region(a.Computer, statekey.BootTarget), a.Target)
	tx.putOrDrop(statekey.Region(a.Computer, statekey.BootMode), a.Mode)
	tx.putOrDrop(statekey.Region(a.Computer, statekey.BootNext), a.Next)
	tx.putOrDrop(statekey.Region(a.Computer, statekey.BootEnabled), enabled)
}
