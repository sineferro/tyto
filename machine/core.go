// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"errors"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
)

// Errors New and Restore return. Each error wraps one of these and never quotes what it read.
var (
	ErrConfig   = errors.New("machine: the configuration is not one the machine can run")
	ErrFormat   = errors.New("machine: the snapshot has an unknown format version")
	ErrTooLarge = errors.New("machine: the snapshot is over a size limit")
	ErrSnapshot = errors.New("machine: the snapshot is not valid machine state")
	ErrPlatform = errors.New("machine: the snapshot is of another sku")
	ErrStopped  = errors.New("machine: the writer has stopped")
)

// The limits on what Restore reads: bytes in all, state entries and scheduled transitions together, and bytes
// in one key or text. A node holds no more quantities than maxQuantities, so no more entries than its regions,
// slots and computers and those.
var maxSnapshot, maxEntries, maxText, maxQuantities = MaxSnapshot, 1 << 20, 4 << 10, 1 << 14

// MaxSnapshot is the most bytes a machine's snapshot may hold.
const MaxSnapshot = 64 << 20

// The most settings a computer holds, applied and staged together, and the most bytes of their names and values.
var maxSettings, maxSettingBytes = 1 << 12, 1 << 20

// The most virtual media slots a computer has an image attached to.
var maxMedia = 16

// The most network cables a computer has pulled out.
var maxCables = 64

// The most network ports of a computer whose link is down.
var maxLinksDown = 64

// The most the event stream keeps, whatever the history Config asks for: events, and bytes of keys and texts.
var maxHistEvents, maxHistBytes = 1 << 18, 16 << 20

// Config is what a machine is built from. State holds the statechart's regions, and any firmware slot or
// quantity; no region starts in a transitional power state, and a region it lacks starts at its chart's
// default; a signal it lacks starts not sampled. Delays are each computer's power and reset times, zero when
// the profile gives none. Hosts are the computers run by timers and canned progress; any other has no POST and no
// OS. History is how many batches the event stream keeps. Supplied are the components whose own power coming back is
// counted, at their Supplies region.
type Config struct {
	SKU      string
	Hardware *platform.Hardware
	State    map[Key]Value
	Clock    clock.Clock
	Seed     uint64
	Delays   map[string]Delays
	Hosts    map[string]Host
	History  int
	Supplied []string
}

// Delays are one computer's power-on and power-off transition times, and how long each reset class takes.
type Delays struct {
	On, Off time.Duration
	Resets  map[ResetClass]time.Duration
}

// Host is a computer with no OS image: timers and canned progress. Every power-on walks its boot progress through
// Post, each state held for its time, to Complete, its last state: boot complete, where a one-time boot request is
// consumed and a join waiting on the host opens. OS is how it answers a graceful shutdown or restart once booted:
// after Shutdown when it honours one, after Delay when it delays one. NoBoot is the state a POST that finds nothing to
// boot ends at, in place of Complete; "" where the host states none. SettingsFirmware of SettingsPart holds the host's
// settings, "" for none: a change of its active image empties those staged, unless KeepSettings. Failures are the ids
// of the messages a failed apply of the settings may show, none where an apply never fails; one that does empties
// the staged settings where FailureEmpties, and otherwise keeps them.
type Host struct {
	Post             []Step
	Complete         string
	NoBoot           string
	OS               Response
	Shutdown, Delay  time.Duration
	SettingsPart     string
	SettingsFirmware string
	KeepSettings     bool
	Failures         []string
	FailureEmpties   bool
}

// BootComplete says whether computer is on at its boot complete state in s: the state a join waiting on it opens at.
func BootComplete(s Instant, computer, complete string) bool {
	power, _ := s.Value(Region(computer, PowerRegion))
	boot, _ := s.Value(Region(computer, BootProgress))
	return power.Text == PowerOn && boot.Text == complete
}

// Step is one state of a POST sequence and how long it is held.
type Step struct {
	State string
	For   time.Duration
}

// Response is how a computer's OS answers an ACPI request.
type Response string

const (
	OSHonours Response = "honours"
	OSIgnores Response = "ignores"
	OSDelays  Response = "delays"
)

// Responses are every way an OS answers, in a fixed order.
func Responses() []Response { return []Response{OSHonours, OSIgnores, OSDelays} }
