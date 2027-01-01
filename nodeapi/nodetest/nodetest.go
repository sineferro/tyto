// SPDX-License-Identifier: BSD-3-Clause

// Package nodetest is how a node behaves in what the programs that run nodes rely on, as tests that run on any nodeapi.Node.
package nodetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/nodeapi"
)

// Rig is a node just started: at scale 1, with AC, its computer "host" on and nothing in its schedule.
type Rig struct {
	Node  nodeapi.Node
	Pass  func(d time.Duration) // lets d of the time that the node's clock scales go by, at least
	Feed  string                // the feed that its AC acts name
	Link  string                // a component with a link, at the full width of it
	Other string                // another, of a width of 1
}

// Behaves runs every behaviour on a rig of its own. The node's time may pass between calls too, and its machine may change in
// ways that no behaviour is about.
func Behaves(t *testing.T, start func(t *testing.T) Rig) {
	for _, b := range []struct {
		name string
		run  func(*rig)
	}{
		{"its clock runs at the scale set and stands at 0", clockScales},
		{"a scale that is none is refused and leaves the clock's", scaleRefused},
		{"any number of AC losses is one, which one restore undoes", acLoss},
		{"its computer stays off after AC returns until its button is pressed", computerStaysOff},
		{"an AC act that names no feed of it is refused", feedRefused},
		{"a link takes a width up to its own and a repeat changes nothing", linkWidth},
		{"a width above the link's own is refused", widthRefused},
		{"many links are set by one act, or none of them", linksAtOnce},
		{"an act on links takes so many and no more", linksBounded},
		{"a snapshot taken by an act is kept by its name until the next", snapshotTaken},
		{"an act or a body that is none is refused when it is scheduled", scheduleRefused},
		{"a scheduled act that names nothing it has fails when it fires", scheduledFails},
		{"an instant already past is due now and done before the answer", pastIsNow},
		{"nothing falls due at scale 0 and then all in order of due and id", dueInOrder},
		{"a scheduled scale stops the clock and what was due after it", scheduledScale},
		{"a cancelled entry never fires", cancelled},
		{"a cancel of what fired or never was is refused", cancelRefused},
		{"changes are read on from a number", changesReadOn},
		{"changes past the last are not whole", changesPastLast},
		{"a wait for changes ends with one that is made", waitEndsWithChange},
		{"a wait with nothing to tell ends with its time, in real time", waitEndsWithTime},
		{"a wait is a minute at most, is none past the last, and ends when it is cancelled", waitBounded},
		{"a wait with the mark of an answer before a failure ends at once", waitEndsWithMark},
		{"its seed stays while it runs", seedStays},
		{"its snapshots are the same while it stands", snapshotStands},
		{"a restore gives back the machine and leaves the clock and the schedule", snapshotRestored},
		{"a restore of what is no snapshot is refused and changes nothing", restoreRefused},
		{"a snapshot is judged without being restored", restoreJudged},
		{"an act that the API lacks is none", noAct},
		{"it suits a program that needs what it has, and says what it lacks of another's", suits},
		{"a body with a member too many, or one that is not as the act's, is refused", bodiesRefused},
		{"an act that answers gives its answer, and one that does not is done", answersActs},
		{"a read gives so many changes and no more, up to the end of an instant, and the number to read on from", changesInPages},
		{"what changed at one instant is given together or not at all", changesOfOneInstant},
		{"a cancelled request says so, and one past its deadline has no answer", contextEnds},
	} {
		t.Run(b.name, func(t *testing.T) { b.run(&rig{t, start(t)}) })
	}
}

const (
	nodePower = "node.power"
	hostPower = "host.power"
)

type rig struct {
	*testing.T
	Rig
}

func scale(f float64) nodeapi.Act {
	return nodeapi.Act{Name: "clock-scale", Body: map[string]any{"scale": f}}
}

func loss(feed string) nodeapi.Act {
	return nodeapi.Act{Name: "machine-ac-loss", Body: map[string]any{"feed": feed}}
}

func restore(feed string) nodeapi.Act {
	return nodeapi.Act{Name: "machine-ac-restore", Body: map[string]any{"feed": feed}}
}

func (r *rig) width(w int) nodeapi.Act {
	return nodeapi.Act{Name: "machine-link", Body: map[string]any{"component": r.Link, "width": w}}
}

func (r *rig) linkKey() string { return r.Link + ".link-width" }

// need gives what a call answered, and ends the test where that is an error.
func need[T any](r *rig, call func(context.Context) (T, error)) T {
	r.Helper()
	v, err := call(r.Context())
	if err != nil {
		r.Fatal(err)
	}
	return v
}

func (r *rig) do(acts ...nodeapi.Act) {
	r.Helper()
	for _, a := range acts {
		if err := r.Node.Do(r.Context(), a); err != nil {
			r.Fatalf("%s %v: %v", a.Name, a.Body, err)
		}
	}
}

func (r *rig) schedule(at time.Time, a nodeapi.Act) nodeapi.Entry {
	r.Helper()
	e, err := r.Node.Schedule(r.Context(), at, a)
	if err != nil {
		r.Fatalf("schedule %s %v: %v", a.Name, a.Body, err)
	}
	return e
}

func (r *rig) refused(what string, err error, status int, reason string) {
	r.Helper()
	no := new(nodeapi.Refusal)
	if !errors.As(err, &no) || no.Status != status || no.Reason != reason {
		r.Errorf("%s: %v (%d %q), want the refusal %d %q", what, err, no.Status, no.Reason, status, reason)
	}
}

func (r *rig) holds(want map[string]string) {
	r.Helper()
	m := need(r, r.Node.Machine)
	for k, text := range want {
		if got := m.State[k]; got.Text != text {
			r.Errorf("%s is %+v, want %q", k, got, text)
		}
	}
}

// fullWidth is the width of the link before anything was done to it.
func (r *rig) fullWidth() int {
	r.Helper()
	w, err := strconv.Atoi(need(r, r.Node.Machine).State[r.linkKey()].Text)
	if err != nil || w < 1 {
		r.Fatalf("%s is no width at the start", r.linkKey())
	}
	return w
}

// changed is what keys became after the change numbered after, in order, and the number to read on from.
func (r *rig) changed(after uint64, keys ...string) (texts []string, seq uint64) {
	r.Helper()
	c := need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, after) })
	if !c.Whole {
		r.Fatalf("the changes after %d are not whole", after)
	}
	for _, c := range c.Changes {
		if c.Seq <= after {
			r.Errorf("a change after %d is numbered %d", after, c.Seq)
		}
		after = c.Seq
		if slices.Contains(keys, c.Key) {
			texts = append(texts, c.Value.Text)
		}
	}
	if c.Seq < after {
		r.Errorf("reads on from %d, before its last change %d", c.Seq, after)
	}
	return texts, c.Seq
}

func (r *rig) entry(id int) nodeapi.Entry {
	r.Helper()
	all := need(r, r.Node.Entries)
	i := slices.IndexFunc(all, func(e nodeapi.Entry) bool { return e.ID == id })
	if i < 0 {
		r.Fatalf("the schedule lists no entry %d", id)
	}
	return all[i]
}

// until lets time pass until ok, and fails the test where it never is.
func (r *rig) until(what string, ok func() bool) {
	r.Helper()
	for range 1000 {
		if ok() {
			return
		}
		r.Pass(10 * time.Millisecond)
	}
	r.Fatalf("never: %s", what)
}

// finished waits for an entry to be done.
func (r *rig) finished(id int) nodeapi.Entry {
	r.Helper()
	r.until("the entry is done", func() bool { return r.entry(id).State != nodeapi.Pending })
	return r.entry(id)
}

func clockScales(r *rig) {
	if c := need(r, r.Node.Clock); c.Scale != 1 {
		r.Errorf("starts at scale %v", c.Scale)
	}
	r.do(scale(100))
	was := need(r, r.Node.Clock)
	r.Pass(50 * time.Millisecond)
	c := need(r, r.Node.Clock)
	if c.Scale != 100 || c.Now.Sub(was.Now) < 5*time.Second {
		r.Errorf("at scale %v the clock went %v in 50ms, want 5s or more at 100", c.Scale, c.Now.Sub(was.Now))
	}
	r.do(scale(0))
	stood := need(r, r.Node.Clock)
	r.Pass(50 * time.Millisecond)
	if again := need(r, r.Node.Clock); again.Scale != 0 || !again.Now.Equal(stood.Now) || stood.Now.Before(c.Now) {
		r.Errorf("read %+v, then %+v and %+v at scale 0", c, stood, again)
	}
}

func scaleRefused(r *rig) {
	r.do(scale(2))
	r.refused("a scale below 0", r.Node.Do(r.Context(), scale(-1)), 400, "bad-body")
	r.refused("a scale above 1000", r.Node.Do(r.Context(), scale(1001)), 400, "bad-request")
	if c := need(r, r.Node.Clock); c.Scale != 2 {
		r.Errorf("the scale is %v after the refusals, want 2", c.Scale)
	}
}

func acLoss(r *rig) {
	r.holds(map[string]string{nodePower: "main", hostPower: "on"})
	r.do(loss(r.Feed))
	r.holds(map[string]string{nodePower: "ac-off", hostPower: "off"})
	seq := need(r, r.Node.Machine).Seq
	r.do(loss(r.Feed))
	if got, _ := r.changed(seq, nodePower, hostPower); len(got) != 0 {
		r.Errorf("a second loss changed the power to %q", got)
	}
	r.do(restore(r.Feed))
	r.holds(map[string]string{nodePower: "standby"})
	seq = need(r, r.Node.Machine).Seq
	r.do(restore(r.Feed))
	if got, _ := r.changed(seq, nodePower, hostPower); len(got) != 0 {
		r.Errorf("a second restore changed the power to %q", got)
	}
}

func computerStaysOff(r *rig) {
	button := nodeapi.Act{Name: "machine-button", Body: map[string]any{"computer": "host"}}
	r.do(scale(60), loss(r.Feed), button)
	r.holds(map[string]string{nodePower: "ac-off", hostPower: "off"})
	r.do(restore(r.Feed))
	r.Pass(50 * time.Millisecond)
	r.holds(map[string]string{nodePower: "standby", hostPower: "off"})
	r.do(button)
	r.until("the computer is on", func() bool { return need(r, r.Node.Machine).State[hostPower].Text == "on" })
	r.holds(map[string]string{nodePower: "main"})
}

func feedRefused(r *rig) {
	r.refused("a loss", r.Node.Do(r.Context(), loss("no-such-feed")), 400, "invalid")
	r.holds(map[string]string{nodePower: "main"})
	r.do(loss(r.Feed))
	r.refused("a restore", r.Node.Do(r.Context(), restore("no-such-feed")), 400, "invalid")
	r.holds(map[string]string{nodePower: "ac-off"})
}

func linkWidth(r *rig) {
	full, seq := r.fullWidth(), need(r, r.Node.Machine).Seq
	r.do(r.width(0), r.width(0), r.width(full), r.width(full))
	if got, _ := r.changed(seq, r.linkKey()); !slices.Equal(got, []string{"0", strconv.Itoa(full)}) {
		r.Errorf("the width became %q, want 0 and %d, once each", got, full)
	}
}

func widthRefused(r *rig) {
	full := r.fullWidth()
	r.refused("a width one above", r.Node.Do(r.Context(), r.width(full+1)), 400, "invalid")
	r.holds(map[string]string{r.linkKey(): strconv.Itoa(full)})
}

type links []map[string]any

func (l links) act() nodeapi.Act {
	return nodeapi.Act{Name: nodeapi.MachineLinks, Body: map[string]any{"links": []map[string]any(l)}}
}

func width(component string, w int) map[string]any {
	return map[string]any{"component": component, "width": w}
}

func linksAtOnce(r *rig) {
	full, now := r.fullWidth(), need(r, r.Node.Clock).Now
	for what, l := range map[string]links{
		"one that it has not": {width(r.Link, 0), width("no-such-part", 0)},
		"one too wide":        {width(r.Other, 0), width(r.Link, full+1)},
		"one twice":           {width(r.Link, 0), width(r.Link, 0)},
	} {
		r.refused(what, r.Node.Do(r.Context(), l.act()), 400, "invalid")
		if e := r.finished(r.schedule(now, l.act()).ID); e.State != nodeapi.Failed || e.Reason != "invalid" {
			r.Errorf("%s, scheduled, became %+v", what, e)
		}
	}
	r.holds(map[string]string{r.linkKey(): strconv.Itoa(full), r.Other + ".link-width": "1"})
	seq := need(r, r.Node.Machine).Seq
	r.finished(r.schedule(now, links{width(r.Link, 0), width(r.Other, 0)}.act()).ID)
	r.holds(map[string]string{r.linkKey(): "0", r.Other + ".link-width": "0"})
	c := need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, seq) })
	at := map[time.Time]bool{}
	for _, one := range c.Changes {
		if one.Key == r.linkKey() || one.Key == r.Other+".link-width" {
			at[one.At] = true
		}
	}
	if len(at) != 1 {
		r.Errorf("the links changed at %d instants, want 1", len(at))
	}
}

func linksBounded(r *rig) {
	many := make(links, nodeapi.MaxLinks+1)
	for i := range many {
		many[i] = width(fmt.Sprint("p", i), 0)
	}
	r.refused("one too many", r.Node.Do(r.Context(), many.act()), 400, "bad-body")
	// It has none of them, so the refusal is not of the body.
	r.refused("as many as there may be", r.Node.Do(r.Context(), many[1:].act()), 400, "invalid")
	r.refused("none", r.Node.Do(r.Context(), links{}.act()), 400, "bad-body")

	name := func(bytes int) nodeapi.Act {
		short, _ := json.Marshal(links{width("", 0)}.act().Body)
		return links{width(strings.Repeat("p", bytes-len(short)), 0)}.act()
	}
	r.refused("one byte too much", r.Node.Do(r.Context(), name(nodeapi.MaxLinksBody+1)), 413, "")
	r.refused("as much as there may be", r.Node.Do(r.Context(), name(nodeapi.MaxLinksBody)), 400, "invalid")
	r.refused("the same, scheduled", r.finishes(name(nodeapi.MaxLinksBody)), 400, "invalid")
}

// finishes is what became of an act that is due at once.
func (r *rig) finishes(a nodeapi.Act) error {
	r.Helper()
	e := r.finished(r.schedule(need(r, r.Node.Clock).Now, a).ID)
	if e.State != nodeapi.Failed {
		return nil
	}
	return &nodeapi.Refusal{Status: e.Status, Reason: e.Reason}
}

func snapshotTaken(r *rig) {
	take := func(name string) nodeapi.Act {
		return nodeapi.Act{Name: nodeapi.SnapshotTake, Body: map[string]string{"name": name}}
	}
	taken := func(name string) (json.RawMessage, error) { return r.Node.Taken(r.Context(), name) }
	full := r.fullWidth()
	r.do(scale(0))
	at := need(r, r.Node.Clock).Now.Add(time.Second)
	e := r.schedule(at, take("first"))
	r.schedule(at, r.width(0))
	_, err := taken("first")
	r.refused("before the act", err, 409, "not-taken")
	r.do(scale(100))
	if got := r.finished(e.ID); got.State != nodeapi.Fired {
		r.Fatalf("became %+v, want it fired", got)
	}
	r.until("the act after it is done", func() bool { return need(r, r.Node.Machine).State[r.linkKey()].Text == "0" })
	first, err := taken("first")
	again, err2 := taken("first")
	if err != nil || err2 != nil || !bytes.Equal(first, again) {
		r.Fatalf("fetched twice: %v and %v, the same: %v", err, err2, bytes.Equal(first, again))
	}
	if err := r.Node.Restore(r.Context(), first); err != nil {
		r.Fatal(err)
	}
	r.holds(map[string]string{r.linkKey(): strconv.Itoa(full)})
	r.do(take("second"))
	_, err = taken("first")
	r.refused("the one before the last", err, 409, "not-taken")
	r.refused("one without a name", r.Node.Do(r.Context(), take("")), 400, "bad-body")
}

func scheduleRefused(r *rig) {
	now := need(r, r.Node.Clock).Now
	for _, c := range []struct {
		what   string
		at     time.Time
		act    nodeapi.Act
		reason string
	}{
		{"no act", now, nodeapi.Act{Name: "no-such-act", Body: map[string]any{}}, "no-act"},
		{"no body of the act", now, nodeapi.Act{Name: "machine-link", Body: map[string]any{"component": r.Link}}, "bad-body"},
		{"over 30 days ahead", now.Add(31 * 24 * time.Hour), loss(r.Feed), "too-late"},
	} {
		_, err := r.Node.Schedule(r.Context(), c.at, c.act)
		r.refused(c.what, err, 400, c.reason)
	}
	if all := need(r, r.Node.Entries); len(all) != 0 {
		r.Errorf("the schedule holds %+v, want nothing that was refused", all)
	}
}

func scheduledFails(r *rig) {
	r.do(scale(0))
	bad := r.schedule(need(r, r.Node.Clock).Now.Add(time.Second), loss("no-such-feed"))
	good := r.schedule(bad.Due, r.width(0))
	r.do(scale(100))
	if e := r.finished(bad.ID); e.State != nodeapi.Failed || e.Status != 400 || e.Reason != "invalid" || e.At.Before(e.Due) {
		r.Errorf("became %+v, want it failed with 400 invalid when due", e)
	}
	if e := r.finished(good.ID); e.State != nodeapi.Fired || e.Status != 204 || e.Reason != "" {
		r.Errorf("the entry after it became %+v, want it fired with 204", e)
	}
}

func pastIsNow(r *rig) {
	before := need(r, r.Node.Clock).Now
	e := r.schedule(before.Add(-time.Hour), r.width(0))
	r.holds(map[string]string{r.linkKey(): "0"})
	if got := r.entry(e.ID); got.State != nodeapi.Fired {
		r.Errorf("is %+v once the add has answered, want it fired", got)
	}
	if after := need(r, r.Node.Clock).Now; e.Due.Before(before) || e.Due.After(after) {
		r.Errorf("due %v, want it between %v and %v, when it was added", e.Due, before, after)
	}
}

func dueInOrder(r *rig) {
	full := r.fullWidth()
	r.do(scale(0))
	m := need(r, r.Node.Machine)
	// Whose entry it is shows by its instant, so a node keeps that to the nanosecond.
	soon := m.Now.Truncate(time.Microsecond).Add(time.Second + time.Nanosecond)
	late := soon.Add(time.Second)
	// Any other order makes other changes, as a repeat makes none.
	last := r.schedule(late, r.width(full))
	first := r.schedule(soon, r.width(0))
	end := r.schedule(late, r.width(0))
	if !first.Due.Equal(soon) || !last.Due.Equal(late) {
		r.Errorf("due %v and %v, want the instants asked for, %v and %v", first.Due, last.Due, soon, late)
	}
	r.Pass(50 * time.Millisecond)
	var ids []int
	for _, e := range need(r, r.Node.Entries) {
		ids = append(ids, e.ID)
		if e.State != nodeapi.Pending {
			r.Errorf("at scale 0 an entry became %+v", e)
		}
		if !e.Due.Equal(soon) && !e.Due.Equal(late) {
			r.Errorf("an entry is listed as due %v, want %v or %v", e.Due, soon, late)
		}
	}
	if want := []int{first.ID, last.ID, end.ID}; !slices.Equal(ids, want) {
		r.Errorf("the entries are listed as %v, want %v", ids, want)
	}
	r.do(scale(100))
	r.finished(end.ID)
	if got, _ := r.changed(m.Seq, r.linkKey()); !slices.Equal(got, []string{"0", strconv.Itoa(full), "0"}) {
		r.Errorf("the width became %q, want 0, %d and 0", got, full)
	}
	if e := r.entry(first.ID); e.State != nodeapi.Fired || e.At.Before(soon) {
		r.Errorf("the first became %+v, want it fired at %v or after", e, soon)
	}
}

func scheduledScale(r *rig) {
	r.do(scale(0))
	at := need(r, r.Node.Clock).Now.Add(time.Second)
	stop := r.schedule(at, scale(0))
	never := r.schedule(at.Add(time.Hour), r.width(0))
	r.do(scale(10))
	if e := r.finished(stop.ID); e.State != nodeapi.Fired {
		r.Fatalf("became %+v, want it fired", e)
	}
	stood := need(r, r.Node.Clock)
	r.Pass(50 * time.Millisecond)
	if c := need(r, r.Node.Clock); c.Scale != 0 || !c.Now.Equal(stood.Now) || c.Now.Before(at) {
		r.Errorf("the clock reads %+v and then %+v, want it to stand from %v", stood, c, at)
	}
	if e := r.entry(never.ID); e.State != nodeapi.Pending {
		r.Errorf("the entry due an hour later is %+v", e)
	}
}

func cancelled(r *rig) {
	full := r.fullWidth()
	r.do(scale(0))
	now := need(r, r.Node.Clock).Now
	e := r.schedule(now.Add(time.Second), r.width(0))
	next := r.schedule(now.Add(2*time.Second), scale(100))
	if err := r.Node.Cancel(r.Context(), e.ID); err != nil {
		r.Fatal(err)
	}
	r.do(scale(100))
	r.finished(next.ID)
	if got := r.entry(e.ID); got.State != nodeapi.Cancelled {
		r.Errorf("became %+v, want it cancelled", got)
	}
	r.holds(map[string]string{r.linkKey(): strconv.Itoa(full)})
}

func cancelRefused(r *rig) {
	e := r.schedule(need(r, r.Node.Clock).Now.Add(-time.Second), r.width(0))
	r.refused("one that fired", r.Node.Cancel(r.Context(), e.ID), 409, "not-pending")
	r.refused("one that never was", r.Node.Cancel(r.Context(), e.ID+1000), 400, "no-entry")
}

func changesReadOn(r *rig) {
	full, m := r.fullWidth(), need(r, r.Node.Machine)
	r.do(r.width(0))
	got, seq := r.changed(m.Seq, r.linkKey())
	if !slices.Equal(got, []string{"0"}) {
		r.Errorf("the width became %q, want 0", got)
	}
	r.do(r.width(full))
	if got, _ = r.changed(seq, r.linkKey()); !slices.Equal(got, []string{strconv.Itoa(full)}) {
		r.Errorf("read on, the width became %q, want %d alone", got, full)
	}
	c := need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, m.Seq) })
	for _, one := range c.Changes {
		if one.At.Before(m.Now) || one.At.After(c.Now) {
			r.Errorf("a change is of %v, want it between the reads at %v and %v", one.At, m.Now, c.Now)
		}
	}
	if c.Life != m.Life {
		r.Errorf("the changes are of life %d, and the machine is of %d", c.Life, m.Life)
	}
}

func changesPastLast(r *rig) {
	after := need(r, r.Node.Machine).Seq
	r.changed(after) // whole up to there
	after += 1_000_000
	c := need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, after) })
	if c.Whole || len(c.Changes) != 0 {
		r.Errorf("whole is %v with %d changes, want neither", c.Whole, len(c.Changes))
	}
}

func seedStays(r *rig) {
	seed := need(r, r.Node.Status).Seed
	r.do(loss(r.Feed), restore(r.Feed))
	if again := need(r, r.Node.Status).Seed; seed == "" || again != seed {
		r.Errorf("the seed is %q and then %q", seed, again)
	}
}

func snapshotStands(r *rig) {
	r.do(scale(0))
	before := need(r, r.Node.Snapshot)
	r.Pass(20 * time.Millisecond)
	if again := need(r, r.Node.Snapshot); !bytes.Equal(before, again) {
		r.Error("two of one instant differ")
	}
	r.do(r.width(0))
	if after := need(r, r.Node.Snapshot); bytes.Equal(before, after) {
		r.Error("one after an act is as that before it")
	}
}

func snapshotRestored(r *rig) {
	full := strconv.Itoa(r.fullWidth())
	was, saved := need(r, r.Node.Machine), need(r, r.Node.Snapshot)
	r.do(loss(r.Feed), r.width(0))
	r.Pass(20 * time.Millisecond)
	r.do(scale(0))
	e := r.schedule(need(r, r.Node.Clock).Now.Add(time.Hour), restore(r.Feed))
	clock, seq := need(r, r.Node.Clock), need(r, r.Node.Machine).Seq
	if err := r.Node.Restore(r.Context(), saved); err != nil {
		r.Fatal(err)
	}
	r.holds(map[string]string{nodePower: "main", hostPower: "on", r.linkKey(): full})
	m := need(r, r.Node.Machine)
	if m.Life != was.Life || m.Seq <= seq {
		r.Errorf("is of life %d at %d, want life %d past %d", m.Life, m.Seq, was.Life, seq)
	}
	if texts, _ := r.changed(seq, r.linkKey()); !slices.Equal(texts, []string{full}) {
		r.Errorf("the changes show the width as %q, want %s", texts, full)
	}
	if again := need(r, r.Node.Clock); again != clock {
		r.Errorf("the clock is %+v, want %+v", again, clock)
	}
	if got := r.entry(e.ID); got.State != nodeapi.Pending {
		r.Errorf("the entry is %+v, want it pending", got)
	}
}

func restoreRefused(r *rig) {
	r.do(r.width(0))
	r.refused("one of another kind", r.Node.Restore(r.Context(), json.RawMessage(`{"format":1}`)), 400, "not-snapshot")
	r.holds(map[string]string{r.linkKey(): "0"})
}

func restoreJudged(r *rig) {
	saved := need(r, r.Node.Snapshot)
	r.do(r.width(0))
	if err := r.Node.Restorable(r.Context(), saved); err != nil {
		r.Errorf("its own snapshot: %v", err)
	}
	r.refused("one of another kind", r.Node.Restorable(r.Context(), json.RawMessage(`{"format":1}`)), 400, "not-snapshot")
	r.holds(map[string]string{r.linkKey(): "0"})
}

func noAct(r *rig) {
	if err := r.Node.Do(r.Context(), nodeapi.Act{Name: "machine-nothing"}); !errors.Is(err, nodeapi.ErrNoAct) {
		r.Errorf("an act that is none: %v", err)
	}
}

func suits(r *rig) {
	has := []string{"clock-scale", nodeapi.MachineLinks, nodeapi.MachineInputs, nodeapi.SnapshotTake,
		nodeapi.MachineIdentity, nodeapi.RestoreCheck}
	if err := r.Node.Suits(r.Context(), has...); err != nil {
		r.Errorf("for what it has: %v", err)
	}
	err := r.Node.Suits(r.Context(), append(has, "no-such-act")...)
	if !errors.Is(err, nodeapi.ErrTooOld) || !strings.HasSuffix(err.Error(), ": it has no no-such-act") {
		r.Errorf("for an act that it lacks: %v", err)
	}
}

func bodiesRefused(r *rig) {
	for _, c := range []struct {
		what, act string
		body      map[string]any
		reason    string
	}{
		{"a member too many", "machine-ac-loss", map[string]any{"feed": r.Feed, "on": true}, "bad-body"},
		{"a member by another case", "machine-ac-loss", map[string]any{"Feed": r.Feed}, "bad-body"},
		{"a width below 0", "machine-link", map[string]any{"component": r.Link, "width": -1}, "bad-body"},
		{"a health that is none", "machine-condition", map[string]any{"component": r.Link, "health": "bad"}, "bad-body"},
		{"a condition of no part", "machine-condition", map[string]any{"component": "no-such-part", "health": "ok"}, "invalid"},
		{"a button of no computer", "machine-button", map[string]any{"computer": "no-such-computer"}, "invalid"},
	} {
		r.refused(c.what, r.Node.Do(r.Context(), nodeapi.Act{Name: c.act, Body: c.body}), 400, c.reason)
	}
	r.holds(map[string]string{nodePower: "main", hostPower: "on"})
}

func answersActs(r *rig) {
	for act, want := range map[string]bool{"clock-scale": true, "clock-advance": true, "machine-link": false} {
		if got, err := r.Node.Answers(r.Context(), act); got != want || err != nil {
			r.Errorf("%s answers: %v, %v", act, got, err)
		}
	}
	if _, err := r.Node.Answers(r.Context(), "no-such-act"); !errors.Is(err, nodeapi.ErrNoAct) {
		r.Errorf("an act that is none: %v", err)
	}
	var clock struct{ Scale float64 }
	if b, err := r.Node.DoAnswered(r.Context(), scale(2)); err != nil || json.Unmarshal(b, &clock) != nil || clock.Scale != 2 {
		r.Errorf("a scale of 2 is answered %s, %v", b, err)
	}
	if b, err := r.Node.DoAnswered(r.Context(), r.width(0)); !errors.Is(err, nodeapi.ErrNoAnswer) {
		r.Errorf("an act without an answer is answered %s, %v", b, err)
	}
	r.holds(map[string]string{r.linkKey(): "0"})
}

func changesInPages(r *rig) {
	full, from := r.fullWidth(), need(r, r.Node.Machine).Seq
	read := func(after uint64) nodeapi.Changes {
		return need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, after) })
	}
	down, up := links{width(r.Link, 0), width(r.Other, 0)}.act(), links{width(r.Link, full), width(r.Other, 1)}.act()
	r.do(r.width(0)) // so that the others do not fill an answer just so
	for range nodeapi.MaxChanges/4 + 1 {
		r.Pass(time.Microsecond)
		r.do(up, down)
	}
	c := read(from)
	if n := len(c.Changes); n == 0 || n > nodeapi.MaxChanges || !c.Whole || !c.More || c.Seq != c.Changes[n-1].Seq {
		r.Fatalf("it gives %d changes, whole: %v, more: %v, and has one read on from %d", n, c.Whole, c.More, c.Seq)
	}
	rest := read(c.Seq)
	if !rest.Whole || len(rest.Changes) == 0 || rest.Changes[0].Seq != c.Seq+1 {
		r.Fatalf("then it gives %d changes, whole: %v, want them from %d", len(rest.Changes), rest.Whole, c.Seq+1)
	}
	if at := rest.Changes[0].At; at.Equal(c.Changes[len(c.Changes)-1].At) {
		r.Errorf("the first answer ends inside the instant %v", at)
	}
}

func changesOfOneInstant(r *rig) {
	full, from := r.fullWidth(), need(r, r.Node.Machine).Seq
	read := func(after uint64) nodeapi.Changes {
		return need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, after) })
	}
	r.do(scale(0))
	for range nodeapi.MaxChanges/2 + 1 {
		r.do(r.width(0), r.width(full))
	}
	if c := read(from); c.Whole || !c.More || c.Seq != from || len(c.Changes) != 0 {
		r.Errorf("it gives %d changes to %d, whole: %v, more: %v; want none, not whole, to %d", len(c.Changes), c.Seq, c.Whole,
			c.More, from)
	}
	now := need(r, r.Node.Machine).Seq
	if c := read(now - 1); !c.Whole || c.More || len(c.Changes) != 1 || c.Seq != now {
		r.Errorf("before the last it gives %d changes to %d, whole: %v, more: %v; want one, to %d", len(c.Changes), c.Seq,
			c.Whole, c.More, now)
	}
}

func contextEnds(r *rig) {
	gone, cancel := context.WithCancel(r.Context())
	cancel()
	if _, err := r.Node.Clock(gone); !errors.Is(err, context.Canceled) || errors.Is(err, nodeapi.ErrNoAnswer) {
		r.Errorf("cancelled: %v", err)
	}
	past, cancel := context.WithTimeout(r.Context(), 0)
	defer cancel()
	if _, err := r.Node.Clock(past); !errors.Is(err, nodeapi.ErrNoAnswer) {
		r.Errorf("past its deadline: %v", err)
	}
}

// TellsAReaderLess is of a node with a token that may only read, which the rig's Node has.
func TellsAReaderLess(t *testing.T, of Rig) {
	r := &rig{t, of}
	seed := need(r, r.Node.Status).Seed
	read := func(as func(context.Context, string, string) (json.RawMessage, error), id string) (json.RawMessage, error) {
		return as(r.Context(), id, "")
	}
	if got, err := read(r.Node.Read, "status"); err != nil || seed == "" || !bytes.Contains(got, []byte(seed)) {
		r.Errorf("the admin reads the seed %q in %.300s, %v", seed, got, err)
	}
	if got, err := read(r.Node.ReadAsReader, "status"); err != nil || bytes.Contains(got, []byte(seed)) {
		r.Errorf("a reader reads the seed %q in %.300s, %v", seed, got, err)
	}
	if _, err := read(r.Node.Read, "schedule"); err != nil {
		r.Errorf("the admin reads the schedule: %v", err)
	}
	got, err := read(r.Node.ReadAsReader, "schedule")
	no := new(nodeapi.Refusal)
	if !errors.As(err, &no) || *no != (nodeapi.Refusal{Status: 403, Reason: "read-only"}) {
		r.Errorf("a reader reads the schedule %.300s, %v", got, err)
	}
	if _, err := read(r.Node.ReadAsReader, "no-such-read"); !errors.Is(err, nodeapi.ErrNoAct) {
		r.Errorf("a read that is none: %v", err)
	}
	const question = `{"query": "{machine {state {key value}}}"}`
	if got, err := r.Node.QuestionAsReader(r.Context(), json.RawMessage(question)); err != nil ||
		!bytes.Contains(got, []byte(`"data"`)) || bytes.Contains(got, []byte(seed)) {
		r.Errorf("a reader is answered %.300s, %v", got, err)
	}
	got, err = r.Node.QuestionAsReader(r.Context(), json.RawMessage(`{"query": ""}`))
	if !errors.As(err, &no) || no.Status != 400 {
		r.Errorf("a question that is none is answered %.300s, %v", got, err)
	}
}
