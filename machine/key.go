// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"errors"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
)

// Key names one piece of machine state, and is the key of a platform's initial state. ParseKey is the one reader
// of a key's text, and the constructors below are the only writers. The text is the key's spelling on disk:
//
//	q:<id>                                a signal quantity
//	i:<id>                                the value a signal was given from outside the machine, held once it was
//	f:<target>.<fault>                    a fault on a target, held while it is set
//	<owner>.<region or item>              a region of the node, a computer or a component, or an item of a computer's mailbox
//	<computer>.staged.<name>              a setting staged for the next POST
//	<computer>.setting.<name>             a setting applied
//	<computer>.media.<slot>               an image attached to a virtual media slot
//	<computer>.cable.<port>               a network cable pulled out of a port, held while it is out
//	<computer>.link-down.<port>           a network port whose link its other end keeps down, held while it does
//	<component>.<firmware>.<slot>         a firmware slot, active, pending or applying
type Key string

// String is the key's text.
func (k Key) String() string { return string(k) }

// ErrKey is a text that is no machine key.
var ErrKey = errors.New("machine: not a machine key")

// KeyClass is the kind of state a key names.
type KeyClass uint8

// The classes a key has.
const (
	QuantityKey KeyClass = iota + 1
	FaultKey
	RegionKey
	SlotKey
	StagedKey
	SettingKey
	MediaKey
	CableKey
	LinkDownKey
	InputKey
)

// Words of the key grammar: Unit, the owner of the whole unit's own state, which keys spell "node"; the regions and
// mailbox items an owner holds; and the slots of a firmware kind.
const (
	Unit         = "node"
	PowerRegion  = "power"
	BootProgress = "boot-progress"
	// BootProgressSince is the region holding when a computer's boot progress last changed, in RFC 3339 UTC, with
	// the fraction of its second, and what each RTC was ahead of the node's clock then, which StampOf reads.
	BootProgressSince = "boot-progress-since"
	// Resets is the region holding a count that moves with every reset of a computer and every time its power goes, and
	// with nothing else. There is none before the first.
	Resets = "resets"
	// Supplies is the region holding a count that moves each time a component the machine was told to count gets its own power
	// back: AC restored or cycled, a reseat, or being put back. There is none before the first.
	Supplies = "supplies"
	// OSResponse is the region holding how a computer's OS answers a graceful request, where the operator set it.
	OSResponse = "os-response"
	Active     = "active"
	Pending    = "pending"
	activation = "firmware-activation"

	// LinkSet is the region holding the width, in lanes, a component's link is set to train at, and LinkWidth the width
	// it shows: the set width, capped by the faults standing on the part. HealthRegion is the health a component shows,
	// and KeptHealth the health a resource that keeps one after its condition ends shows of it.
	LinkSet      = "link-set"
	LinkWidth    = "link-width"
	HealthRegion = "health"
	KeptHealth   = "health-kept"

	// Applying is the slot an image is held in while a flash writes it, which no roost states and no one but the
	// machine writes: its apply ends it, or an interruption does.
	Applying = "applying"

	// UnitPower is the key of the whole unit's power region, the one a machine's AC state is held in.
	UnitPower Key = Unit + "." + PowerRegion
)

// A computer's mailbox holds its boot request under Region(computer, item): the target, the mode, the boot
// entry a one-time next-boot target names, and whether the request is Once, Continuous or Disabled.
const (
	BootTarget  = "boot-target"
	BootMode    = "boot-mode"
	BootNext    = "boot-next"
	BootEnabled = "boot-enabled"
)

// The mailbox also holds the boot entry order the computer's firmware reads, as a JSON array of the entries, the
// target the last boot complete consumed, with the boot entry a next-boot target named, the target that boot
// ignored, booting the default device, where it ignored it, the part whose image change last emptied the settings
// staged for the computer, and the message the last apply of them failed with, until one succeeds.
const (
	BootEntries      = "boot-order"
	BootConsumed     = "boot-consumed"
	BootConsumedNext = "boot-consumed-next"
	BootIgnored      = "boot-ignored"
	SettingsEmptied  = "settings-emptied"
	ApplyFailed      = "apply-failed"
)

// The words of the machine's own vocabulary. The node's power region has its own states, a computer's four, and
// a computer's boot request is Once, Continuous or Disabled; a boot progress that has not started is BootNone.
// Every surface maps these to its own words, and none is spelled as one.
const (
	ACOff   = "ac-off"
	Standby = "standby"
	Main    = "main"

	PowerOff    = "off"
	PoweringOn  = "powering-on"
	PowerOn     = "on"
	PoweringOff = "powering-off"

	Once       = "once"
	Continuous = "continuous"
	Disabled   = "disabled"

	// BootNone is the boot progress of a computer that power loss or a reset has sent back to the start.
	BootNone = "none"
)

// The closed word lists of the machine, which the golden holds it to.
var (
	// UnitStates are the states of the unit's power region.
	UnitStates = []string{ACOff, Standby, Main}
	// PowerStates are the states of a computer's or a component's power region.
	PowerStates = []string{PowerOff, PoweringOn, PowerOn, PoweringOff}
	// Enablements are the states of a boot request's enablement.
	Enablements = []string{Once, Continuous, Disabled}
	// Healths are the healths a part shows and keeps, best first.
	Healths = []string{HealthOK, HealthWarning, HealthCritical}
	// regionWords are the words a region of a chart or of a computer's own state may be.
	regionWords = []string{PowerRegion, BootProgress, BootProgressSince, OSResponse, activation, LinkSet, LinkWidth,
		HealthRegion, KeptHealth, Resets, Supplies, ClockOffset}
	// itemWords are the words of a computer's mailbox.
	itemWords = []string{BootTarget, BootMode, BootNext, BootEnabled, BootEntries, BootConsumed, BootConsumedNext,
		BootIgnored, SettingsEmptied, ApplyFailed}
	// faultWords are the faults a target may have.
	faultWords = []string{FaultAbsent, FaultPostHang, faultHold, faultOffset, FaultDark, FaultFallback, FaultMisseat,
		FaultUnconsumed, FaultIgnoreOverride, FaultNoBoot, FaultApplyFails}
	// Slots are the slots of a firmware kind.
	Slots = []string{Active, Pending}
	// classWords are the words that start a setting, staged or applied, a media slot, a cable or a port's
	// link, after a computer.
	classWords = []string{stagedWord, settingWord, mediaWord, cableWord, linkDownWord}
)

const (
	stagedWord   = "staged"
	settingWord  = "setting"
	mediaWord    = "media"
	cableWord    = "cable"
	linkDownWord = "link-down"
)

type parts struct {
	class       KeyClass
	owner, name string
	slot        string
}

// decode reads the text of a key, and says whether it is one.
func decode(s string) (p parts, ok bool) {
	if !savable(s) {
		return p, false
	}
	if id, is := strings.CutPrefix(s, "q:"); is {
		return parts{class: QuantityKey, name: id}, id != ""
	}
	if id, is := strings.CutPrefix(s, "i:"); is {
		return parts{class: InputKey, name: id}, id != ""
	}
	if rest, is := strings.CutPrefix(s, "f:"); is {
		i := strings.LastIndexByte(rest, '.')
		if i < 0 {
			return p, false
		}
		target, fault := rest[:i], rest[i+1:]
		return parts{class: FaultKey, owner: target, name: fault},
			slices.Contains(faultWords, fault) && (onSignal(fault) && target != "" || platform.IsName(target))
	}
	owner, rest, cut := strings.Cut(s, ".")
	if !cut || !platform.IsName(owner) {
		return p, false
	}
	word, tail, more := strings.Cut(rest, ".")
	if !more {
		known := slices.Contains(regionWords, word) || slices.Contains(itemWords, word)
		return parts{class: RegionKey, owner: owner, name: word}, known
	}
	switch word {
	case stagedWord:
		return parts{class: StagedKey, owner: owner, name: tail}, tail != ""
	case settingWord:
		return parts{class: SettingKey, owner: owner, name: tail}, tail != ""
	case mediaWord:
		return parts{class: MediaKey, owner: owner, name: tail}, tail != ""
	case cableWord:
		return parts{class: CableKey, owner: owner, name: tail}, tail != ""
	case linkDownWord:
		return parts{class: LinkDownKey, owner: owner, name: tail}, tail != ""
	}
	return parts{class: SlotKey, owner: owner, name: word, slot: tail},
		platform.IsName(word) && (slices.Contains(Slots, tail) || tail == Applying)
}

// ParseKey reads a key's text: the one parser of it. It refuses text outside the grammar, naming nothing of it.
func ParseKey(s string) (Key, error) {
	if _, ok := decode(s); !ok {
		return "", ErrKey
	}
	return Key(s), nil
}

func (k Key) parts() parts {
	if p, ok := decode(string(k)); ok {
		return p
	}
	return parts{}
}

// Class is what the key names, zero for text that is no key.
func (k Key) Class() KeyClass { return k.parts().class }

// Owner is the node, computer or component a key belongs to, and the target of a fault; a quantity and an input have none.
func (k Key) Owner() string { return k.parts().owner }

// Name is the region or item of a region key, the firmware kind of a slot, the name of a setting, the slot of a
// media attachment, the port of a cable or a link, the fault of a fault key and the id of a quantity or an input.
func (k Key) Name() string { return k.parts().name }

// Slot is the slot, Active or Pending, of a slot key.
func (k Key) Slot() string { return k.parts().slot }

// Region is the key of one region or mailbox item of owner.
func Region(owner, region string) Key { return Key(owner + "." + region) }

// Slot is the key of one firmware slot of a component.
func Slot(component, firmware, slot string) Key { return Key(component + "." + firmware + "." + slot) }

// Quantity is the key of one signal quantity.
func Quantity(id string) Key { return Key("q:" + id) }

// Input is the key of the value a signal was given from outside the machine.
func Input(id string) Key { return Key("i:" + id) }

// Attached is the key of the image attached to one virtual media slot of a computer.
func Attached(computer, slot string) Key { return Key(computer + "." + mediaWord + "." + slot) }

// Unplugged is the key of the network cable of one port of a computer, held while the cable is out.
func Unplugged(computer, port string) Key { return Key(computer + "." + cableWord + "." + port) }

// LinkDown is the key of the link of one network port of a computer, held while the port's other end keeps it down.
func LinkDown(computer, port string) Key { return Key(computer + "." + linkDownWord + "." + port) }

// Staged is the key of a setting a computer applies at its next POST.
func Staged(computer, name string) Key { return Key(computer + "." + stagedWord + "." + name) }

// Setting is the key of a setting a computer's firmware holds applied.
func Setting(computer, name string) Key { return Key(computer + "." + settingWord + "." + name) }

// Serial is the key of a component's serial number, a quantity a replace gives anew.
func Serial(component string) Key { return Quantity(component + ".serial") }

// Faulted is the key of one fault on a target, held while the fault is set.
func Faulted(target, fault string) Key { return Key("f:" + target + "." + fault) }

// onSignal says whether a fault is one on a signal, whose target is a quantity's id.
func onSignal(fault string) bool { return fault == faultHold || fault == faultOffset }

// Held is the key of the hold on a signal's quantity.
func Held(quantity string) Key { return Faulted(quantity, faultHold) }

// Biased is the key of the offset on a signal's quantity, whose text is the offset.
func Biased(quantity string) Key { return Faulted(quantity, faultOffset) }
