// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks && linux

package e2e_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/testkit"
)

// onReference is real time that reads as a reference date at the moment it is made, and runs at the real rate from there:
// the rate a guest's RTC runs at, which a driven clock does not.
type onReference struct {
	clock.Clock
	by time.Duration
}

func (c onReference) Now() time.Time { return c.Clock.Now().Add(c.by) }

// The instants a timer is armed at are read on this clock, and so are shifted back for the clock beneath.
func (c onReference) NewTimerAt(at time.Time) clock.Timer { return c.Clock.NewTimerAt(at.Add(-c.by)) }

func (c onReference) AfterFuncAt(at time.Time, f func()) clock.Timer {
	return c.Clock.AfterFuncAt(at.Add(-c.by), f)
}

// A node clock over a reference clock arms its base at instants of the reference: they fall due as the base runs on.
func TestOnReferenceTimers(t *testing.T) {
	base := clock.NewDriven(time.Unix(0, 0))
	node := clock.NewScaled(onReference{base, time.Until(journeyDate)})
	timer := node.NewTimer(time.Second)
	base.Advance(time.Second)
	select {
	case <-timer.C():
	default:
		t.Fatal("a node timer of a second was not due a second on")
	}
}

const (
	managerAt  = "/redfish/v1/Managers/1"
	storageNet = 0x0a
	getSELTime = 0x48
	within     = 2 * time.Second
)

// rtc is the guest's RTC, as the guest reads it.
func (h *hosted) rtc() time.Time {
	h.t.Helper()
	testkit.Must(h.t, h.n.Host().Type("rtc\n"))
	got := h.console.wait("rtc")
	secs, err := strconv.ParseInt(got[0], 10, 64)
	if len(got) != 1 || err != nil {
		h.t.Fatalf("the guest reads its RTC as %q", got)
	}
	return time.Unix(secs, 0).UTC()
}

// setRTC has the guest set its RTC.
func (h *hosted) setRTC(at time.Time) {
	h.t.Helper()
	testkit.Must(h.t, h.n.Host().Type("setrtc "+strconv.FormatInt(at.Unix(), 10)+"\n"))
	if got := h.console.wait("setrtc"); len(got) != 1 || got[0] != strconv.FormatInt(at.Unix(), 10) {
		h.t.Fatalf("the guest set its RTC to %q", got)
	}
}

// redfishTime is the manager's DateTime.
func (h *hosted) redfishTime() time.Time {
	h.t.Helper()
	var body struct{ DateTime time.Time }
	got := h.fetch(h.t, "GET", managerAt)
	if got.Status != 200 || json.Unmarshal(got.Body, &body) != nil || body.DateTime.IsZero() {
		h.t.Fatalf("the manager = %d %s", got.Status, got.Body)
	}
	return body.DateTime.UTC()
}

// ipmiTime is the SEL time over IPMI.
func (h *hosted) ipmiTime() time.Time {
	h.t.Helper()
	at := h.n.IPMIAddr()
	conn, err := net.Dial(at.Network(), at.String())
	testkit.Must(h.t, err)
	c := ipmiclient.New(conn, clock.NewDriven(time.Unix(0, 0)), []byte("console"))
	c.Fence = true
	ctx, cancel := context.WithTimeout(h.t.Context(), failsafe)
	defer cancel()
	defer c.Close()
	suite, _ := ipmi.LookupSuite(17)
	s, err := c.Login(ctx, ipmiclient.Login{Suite: suite, Role: 0x15, User: h.account.UserName, Password: h.account.Password})
	if err != nil {
		h.t.Fatalf("the IPMI login: %v", err)
	}
	m, err := s.Command(ctx, storageNet, getSELTime)
	if err != nil || len(m.Data) < 4 {
		h.t.Fatalf("Get SEL Time: %v, % x", err, m.Data)
	}
	return time.Unix(int64(binary.LittleEndian.Uint32(m.Data)), 0).UTC()
}

// madeAt is when the machine came to hold key, on the node's clock.
func (h *hosted) madeAt(key machine.Key) time.Time {
	h.t.Helper()
	batches, _, _ := h.n.Machine().Events(0)
	for _, b := range batches {
		if slices.ContainsFunc(b.Events, func(e machine.Event) bool { return e.Key == key && !e.Gone }) {
			return b.At
		}
	}
	h.t.Fatalf("the machine's history does not hold %s", key)
	return time.Time{}
}

// agree fails the test unless the manager's DateTime and the SEL time are each within two seconds of the guest's RTC, which
// is read beside each of them.
func (h *hosted) agree() {
	h.t.Helper()
	for what, read := range map[string]func() time.Time{"the manager's DateTime": h.redfishTime, "the SEL time": h.ipmiTime} {
		before := h.rtc()
		got := read()
		if after := h.rtc(); got.Before(before.Add(-within)) || got.After(after.Add(within)) {
			h.t.Errorf("%s is %v, want it within %v of the guest's RTC, which read %v before and %v after", what, got, within,
				before, after)
		}
	}
}

// The guest's RTC and the controller's clock are one clock: they start together, and the guest's reading agrees with what
// the controller shows, on Redfish and on IPMI.
func (h *hosted) clockRead(t *testing.T) {
	h.use(t)
	if got := h.rtc(); got.Year() != journeyDate.Year() {
		t.Fatalf("the guest's RTC reads %v at the start, want the reference date", got)
	}
	h.agree()
}

// What the guest sets the controller shows, on Redfish and on IPMI, while what the controller measures goes on as it was.
func (h *hosted) clockSet(t *testing.T) {
	h.use(t)
	token := tokenOf(t, h.replay)
	id := scheduled(t, h.n, "8s", "machine-hold", `{"signal":"card1.temp0","value":"99"}`)
	hold := machine.Held("card1.temp0")
	ahead := h.rtc().AddDate(7, 0, 0)
	h.setRTC(ahead)
	// The machine holds a small offset from the jitter of the guest's boots, so that the one that is set is what is waited for.
	h.await("the clock the guest set", func(v machine.Instant) bool {
		return machine.ClockOffsetOf(v, hostComputer) > 365*24*time.Hour
	})
	if got := h.rtc(); got.Year() != ahead.Year() {
		t.Fatalf("the guest's RTC reads %v once set to %v", got, ahead)
	}
	h.agree()
	if got := readWith(t, h.replay, managerAt, token); got != 200 {
		t.Errorf("a session that was open when the guest set its RTC reads %d, want 200", got)
	}
	h.await("the delay's end", func(v machine.Instant) bool { _, ok := v.Value(hold); return ok })
	if at, due := h.madeAt(hold), slotOf(t, h.n, id).Due; at.Before(due) {
		t.Errorf("a delay that was due at %v ended at %v", due, at)
	}
}
