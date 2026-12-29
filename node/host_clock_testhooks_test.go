// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
)

// aheadBy is the guest of the host's start setting its RTC so far ahead of the node's clock.
func aheadBy(start uint64, by time.Duration) machine.Act {
	return machine.GuestClock{Computer: theComputer, Start: start, Offset: by}
}

// hostRig is the machine named, its host in a virtual machine that the test's fake stands in for.
func hostRig(t *testing.T, name string, more ...machines.Change) (*replay, *fakeHost) {
	t.Helper()
	fs := hostsFaked(t)
	cfg := levelRig(t, name, more...)
	cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program", Memory: 512}, Directory: t.TempDir()}
	r := modelServed(t, cfg)
	return r, fs.opened()[0]
}

const decade = 10 * 365 * 24 * time.Hour

// What the guest does to its RTC is what the controller's clock does, on every surface; with NTP on it does nothing, an own
// offset that a client set is kept from the new clock on, and a change of a second is no set.
func TestHostClockFollows(t *testing.T) {
	t.Run("T-HOST-022", func(t *testing.T) {
		r, h := hostRig(t, "stored")
		l := lanOf(t, r)
		l.ShowsTime("at first", r.n, r, 0)
		if got := h.tell(aheadBy(1, decade)); got.Outcome != machine.Applied {
			t.Fatalf("the guest's set = %+v", got)
		}
		l.ShowsTime("the guest set its RTC ten years ahead", r.n, r, decade)
		wantDate(t, "the answer", r.Fetch(t, "GET", theManager), r.n.clk.Now().Add(decade))
		h.tell(aheadBy(1, decade+time.Second))
		l.ShowsTime("a second more", r.n, r, decade)

		l.SetsTime("an hour behind", l.Operates(), 0, r.n.clk.Now().Add(decade-time.Hour))
		l.ShowsTime("set an hour behind", r.n, r, decade-time.Hour)
		h.tell(aheadBy(1, decade+24*time.Hour))
		l.ShowsTime("the RTC a day further", r.n, r, decade+23*time.Hour)

		setsNTP(t, r, "true")
		l.ShowsTime("NTP on", r.n, r, 0)
		h.tell(aheadBy(1, 2*decade))
		l.ShowsTime("the guest sets its RTC again", r.n, r, 0)
		setsNTP(t, r, "false")
		l.ShowsTime("NTP off again", r.n, r, 0)
		h.tell(aheadBy(1, 2*decade+time.Hour))
		l.ShowsTime("the clock then goes on from there, by the RTC", r.n, r, time.Hour)
	})
	t.Run("a clock set while the guest's RTC is ahead keeps its own offset from the RTC", func(t *testing.T) {
		r, h := hostRig(t, "stored")
		l := lanOf(t, r)
		h.tell(aheadBy(1, decade))
		l.SetsTime("a day behind the RTC", l.Operates(), 0, r.n.clk.Now().Add(decade-24*time.Hour))
		h.tell(aheadBy(1, 2*decade))
		l.ShowsTime("the RTC moved on", r.n, r, 2*decade-24*time.Hour)
	})
}

// stateSince is when the computer came to its state on the node's clock, as the machine has it and not the controller.
func stateSince(t *testing.T, r *replay) time.Time {
	t.Helper()
	v, _ := r.n.Machine().View().Value(statekey.Region(theComputer, statekey.BootProgressSince))
	date, _, _ := strings.Cut(v.Text, " ")
	at, err := time.Parse(time.RFC3339, date)
	testkit.Must(t, err)
	return at
}

// What the controller dates is by the clock as it was then, whoever reads and when: nothing is read of the node between a
// set of the RTC and what is checked.
func TestHostClockStamped(t *testing.T) {
	sets := func(t *testing.T, h *fakeHost, start uint64, by time.Duration) {
		t.Helper()
		if got := h.tell(aheadBy(start, by)); got.Outcome != machine.Applied {
			t.Fatalf("the guest's set = %+v", got)
		}
	}
	t.Run("the system's last state, reached after a set", func(t *testing.T) {
		for _, unread := range []time.Duration{10 * time.Minute, 3 * time.Hour} { // the second is past the history kept
			r, h := hostRig(t, "counted", ticking...)
			resetAs(t, r, "ForceOff")
			r.clk.Advance(time.Minute)
			resetAs(t, r, "On")
			for range 60 { // until it runs, which is in its POST
				if h.tell(aheadBy(2, decade)).Outcome == machine.Applied {
					break
				}
				r.clk.Advance(time.Second)
			}
			set := r.n.clk.Now()
			r.clk.Advance(unread)
			booted := stateSince(t, r)
			if !booted.After(set) {
				t.Fatalf("the computer is in its state since %v, which is not after the set at %v", booted, set)
			}
			wantReached(t, "reached after the set", r, booted.Add(decade))
			sets(t, h, 2, 2*decade)
			r.clk.Advance(unread)
			wantReached(t, "reached between two sets", r, booted.Add(decade))
		}
	})
	t.Run("the system's last state over a move to another level and a restore", func(t *testing.T) {
		r, h := hostRig(t, "counted", append(countedApart(), ticking...)...)
		sets(t, h, 1, decade)
		resetAs(t, r, "ForceOff")
		r.clk.Advance(time.Minute)
		off := stateSince(t, r)
		snap := adminOf(t, r.n, "GET", "/admin/v1/snapshot")
		resetAs(t, r, "On")
		r.clk.Advance(time.Minute)
		on := stateSince(t, r)
		sets(t, h, 2, 2*decade)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		wantReached(t, "on the next level", r, on.Add(decade))
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		resetAs(t, r, "ForceOff")
		r.clk.Advance(time.Minute)
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		wantReached(t, "restored", r, off.Add(decade))
	})
	t.Run("the refreshes of a report", func(t *testing.T) {
		r, h := hostRig(t, "counted", ticking...)
		due := time.Date(2026, 3, 4, 5, 6, 10, 0, time.UTC)
		r.clk.Advance(10 * time.Second)
		sets(t, h, 1, decade)
		wantStamp(t, "due before the set", r, due)
		r.clk.Advance(10 * time.Second)
		sets(t, h, 1, 2*decade)
		wantStamp(t, "due between two sets", r, due.Add(10*time.Second+decade))
	})
	t.Run("the entries of a log", func(t *testing.T) {
		r, h := hostRig(t, "counted", ticking...)
		at := r.n.clk.Now()
		cardPulled(t, r.n)
		sets(t, h, 1, decade)
		cardReseated(t, r.n)
		sets(t, h, 1, 0)
		got := shownEntries(t, r)
		if n := len(got); n < 2 || !got[n-2].Created.Equal(at) || !got[n-1].Created.Equal(at.Add(decade)) {
			t.Errorf("the log has %+v, want its last two at %v, and at that by the clock the guest set", got, at)
		}
	})
}

// A factory default that takes NTP away has the clock follow the RTC from there, and a restore that has NTP on keeps to the
// node's, whatever the RTC is ahead by.
func TestHostClockNTPComesAndGoes(t *testing.T) {
	r, h := hostRig(t, "stored")
	l := lanOf(t, r)
	setsNTP(t, r, "true")
	h.tell(aheadBy(1, decade))
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
	hostSettled(t, r)
	on := adminOf(t, r.n, "GET", "/admin/v1/snapshot")
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", on)
	l.ShowsTime("restored with NTP on", r.n, r, 0)
	resetAs(t, r, "On")
	hostSettled(t, r)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`)
	bmcBooted(t, r.n)
	wantDate(t, "NTP off by a factory default, an answer", r.Fetch(t, "GET", theManager), r.n.clk.Now())
	h.tell(aheadBy(2, decade+time.Hour))
	wantDate(t, "the RTC an hour on, an answer", r.Fetch(t, "GET", theManager), r.n.clk.Now().Add(time.Hour))
	l.ShowsTime("the RTC an hour on", r.n, r, time.Hour)
}

// A stale service shows what the clock was as it went stale, and dates its answers by the clock as the guest then sets it.
func TestHostClockStale(t *testing.T) {
	r, h := hostRig(t, "counted", append(ticking[:len(ticking):len(ticking)], machines.Replace(countedSet, "\nipmi:\n",
		"\n  surface-life: {redfish: {restart: 30s}}\nipmi:\n"))...)
	h.tell(aheadBy(1, decade))
	was := managerTime(t, r)
	adminWant(t, r.n, 204, "POST", "/admin/v1/surface/set", `{"controller":"bmc","surface":"redfish","state":"stale"}`)
	r.clk.Advance(time.Second)
	h.tell(aheadBy(1, 2*decade))
	if got := managerTime(t, r); got != was {
		t.Errorf("stale, the manager shows %s, want %s", got, was)
	}
	wantDate(t, "stale, the answer", r.Fetch(t, "GET", theManager), r.n.clk.Now().Add(2*decade))
}

// farNotes is a log of the pair machine's far controller, where farLogged gives it one.
const farNotes = "/redfish/v1/Managers/Far_0/LogServices/Notes"

func farLogged() []machines.Change {
	return []machines.Change{
		machines.Replace("machines/pair.yaml", "    body: {Name: Far_0, ManagerType: BMC, FirmwareVersion: FAR-L1}\n",
			"    body: {Name: Far_0, ManagerType: BMC, FirmwareVersion: FAR-L1, LogServices: {Members: [{\"@odata.id\": "+
				farNotes+"}]}}\n  - path: "+farNotes+"\n    when: [\"!dark-far\"]\n    style: far\n    allow: GET\n"+
				"    build: LogService\n    version: v1_9_0\n    body: {Name: Log, "+capturedDate+
				", Entries: {\"@odata.id\": "+farNotes+"/Entries}}\n"+
				"  - path: "+farNotes+"/Entries\n    when: [\"!dark-far\"]\n    style: far\n    allow: GET\n"+
				"    collection: {type: LogEntryCollection, name: Entries, members: []}\n"),
		machines.Replace("platforms/pair/controllers/far/L1.yaml", "stated:\n", "capabilities:\n"+
			"  event-log: {logs: {notes: {service: "+farNotes+", capacity: 9, full: wrap, "+
			"entries: {note: {entryType: Oem, severity: OK, message: Note}}}}}\nstated:\n"),
	}
}

// A relayed controller's clock is that of the same RTC.
func TestHostClockRelayed(t *testing.T) {
	r, h := hostRig(t, "pair", farLogged()...)
	h.tell(aheadBy(1, decade))
	wantShown(t, "the guest set its RTC", r, farNotes, "/DateTime",
		r.n.clk.Now().Add(decade).In(time.FixedZone("", 7200)).Format(offsetForm))
}

// What a node with no VM does of a scale or an advance, one with a VM refuses, as an act and as an entry of its schedule, and
// as the schedule is loaded at its start; the base clock that a test drives is no act.
func TestHostClockRefused(t *testing.T) {
	const scale, advance = `{"scale":2}`, `{"by":"1s"}`
	t.Run("T-HOST-024", func(t *testing.T) {
		t.Run("with a VM", func(t *testing.T) {
			r, _ := hostRig(t, "levels")
			adminWant(t, r.n, 409, "POST", "/admin/v1/clock/scale", scale, "host-vm-clock")
			adminWant(t, r.n, 409, "POST", "/admin/v1/clock/advance", advance, "host-vm-clock")
			adminWant(t, r.n, 409, "POST", "/admin/v1/schedule/add", `{"after":"1s","act":"clock-scale","body":`+scale+`}`,
				"host-vm-clock")
			entry := []Entry{{After: time.Second, Act: "clock-scale", Body: []byte(scale)}}
			if err := Preload(r.n, entry); !errors.Is(err, ErrPreload) {
				t.Errorf("a schedule loaded with a scale = %v, want ErrPreload", err)
			}
			if got := scaleOf(t, r.n); got != 1 {
				t.Errorf("the clock's scale is %v after the refusals", got)
			}
			before := r.n.clk.Now()
			r.clk.Advance(time.Minute)
			if got := r.n.clk.Now().Sub(before); got != time.Minute {
				t.Errorf("the base clock moved the node's by %v, want a minute", got)
			}
			adminWant(t, r.n, 200, "GET", "/admin/v1/clock", "")
		})
		t.Run("without one", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			adminWant(t, r.n, 200, "POST", "/admin/v1/clock/scale", scale)
			adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", advance)
			adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add", `{"after":"1s","act":"clock-scale","body":`+scale+`}`)
			if err := Preload(r.n, []Entry{{After: time.Second, Act: "clock-scale", Body: []byte(scale)}}); err != nil {
				t.Errorf("a schedule loaded with a scale = %v", err)
			}
		})
	})
}

// The offset outlives what the node does to its machine, and each controller's clock is the machine clock from its start:
// a move to another level, a snapshot of the computer off and its restore, there and on a node with no VM, which a snapshot of
// an earlier version, with no offset, sets back.
func TestHostClockKept(t *testing.T) {
	dated := func(what string, r *replay, ahead time.Duration) {
		t.Helper()
		wantDate(t, what, r.Fetch(t, "GET", levelsHost), r.n.clk.Now().Add(ahead))
	}
	r, h := hostRig(t, "levels")
	starts := func(what string, ahead time.Duration) {
		t.Helper()
		if at, by := h.cfg.RTC(); !at.Equal(r.n.clk.Now()) || by != ahead {
			t.Errorf("%s: a process would start its RTC %v ahead of %v, want %v of %v", what, by, at, ahead, r.n.clk.Now())
		}
	}
	starts("at first", 0)
	h.tell(aheadBy(1, decade))
	dated("set", r, decade)
	starts("set", decade)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	dated("on the next level", r, decade)
	starts("on the next level", decade)
	if got := machine.ClockOffsetOf(r.n.Machine().View(), theComputer); got != decade {
		t.Errorf("the new machine holds %v, want %v", got, decade)
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
	hostSettled(t, r)
	off := adminOf(t, r.n, "GET", "/admin/v1/snapshot")
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", off)
	dated("restored", r, decade)
	bare := modelServed(t, levelsRig(t))
	dated("a node with no VM", bare, 0)
	adminWant(t, bare.n, 204, "POST", "/admin/v1/machine/button-hold", `{"computer":"host"}`)
	hostSettled(t, bare)
	none := adminOf(t, bare.n, "GET", "/admin/v1/snapshot")
	adminWant(t, bare.n, 204, "POST", "/admin/v1/restore", off)
	dated("a snapshot of the VM's node restored into one with none", bare, decade)
	adminWant(t, bare.n, 204, "POST", "/admin/v1/restore", none)
	dated("a snapshot with no offset restored over it", bare, 0)
}
