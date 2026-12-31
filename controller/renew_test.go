// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"crypto/elliptic"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// fieldsOf is what becomes of each field of what a controller holds as another takes its place: it goes, or stays, being how the
// controller was built, what goes on in it at the moment, or the simulator's own record of the run.
var fieldsOf = []struct {
	of          any
	goes, stays string
}{
	{Sim{}, "table updates carried ipmi clock reports apart locked downUntil store served book presented",
		"src captured errs m route relays reads binding tagSeed lives checks sessions uploads crashed priv accts acctTags " +
			"roles pins first pinWrites shows running ntpAt writer writeRules wmu holding cycling cycle acCycle asOwn boot id " +
			"own part out rebooted guard clk unmod unlisted made"},
	{IPMI{}, "users channel serial sensors lan chassis boot params", "log devices oem revision elsewhere"},
	{table{}, "accounts nextID live byKey", "seed captured kept unknown rules ipmi levels unauthorized now mu override made " +
		"lost log logBytes dropped arrivals"},
	{chassis{}, "until held lit lostAC byIPMI", "Chassis stores"},
	{bootOptions{}, "held resets more aside count timer", "system"},
	{lanParameters{}, "levels setting resets", "list locks tells suites"},
	{logbook{}, "seq logs sent restoring booting seen",
		"m clk clock mu rtc stop ctx held crashed unlit out absent until asked event"},
	{grown{}, "kept added next history", "EventLog head shell dated captured whole restated first sel"},
	{sender{}, "captured gone subs streams", "svc clk guard shell listed renewed client ctx nextSub nextID"},
	{update.Runner{}, "flying flights claimed claimedIn tasks asked waits stops", "c cfg crashed mu epoch nextStop"},
	{Durable{}, "Store Reports Lockdown Accounts NextAccount Moved Logs ClockAhead Dated Served IPMIUsers Channel SOL Suites " +
		"Boot Sensors", "Saved"},
}

// A field that is added to what a controller holds has its place in fieldsOf, and in what the test below fills.
func TestRenewKnowsEachStore(t *testing.T) {
	for _, c := range fieldsOf {
		var got []string
		of := reflect.TypeOf(c.of)
		for i := range of.NumField() {
			got = append(got, of.Field(i).Name)
		}
		want := strings.Fields(c.goes + " " + c.stays)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s has the fields %v, and fieldsOf %v: say of each whether another controller starts without it",
				of, got, want)
		}
	}
}

const usedPath = "/redfish/v1/Used"

// usable is a controller that has every store there is, on a machine where its part is another than the captured one.
func usable(t *testing.T) (*Sim, *machinetest.Machine, *clock.Driven) {
	t.Helper()
	valid := func(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }
	clk := clock.NewDriven(time.Unix(2000, 0))
	m := machinetest.New(clk, map[statekey.Key]machine.Value{statekey.Quantity("heat"): valid("9"), "apart": valid("a"),
		statekey.Region("host", statekey.BootProgressSince): valid("1970-01-01T00:10:00Z")})
	src := logCapture([][2]string{entryAt("1", 10)})
	src[usedPath] = Resource{Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}},
		Body: []byte(`{"Note":""}`)}
	src["/subs"] = Resource{Status: 200, Body: []byte(`{"Members":[{"@odata.id":"/subs/1"}],"Members@odata.count":1}`)}
	src["/subs/1"] = Resource{Status: 200, Body: []byte(`{"@odata.id":"/subs/1"}`)}
	reports, err := NewReports(m, clk, []Entry{{ID: "x", Of: "heat", Every: time.Second, Captured: time.Unix(1000, 0)}})
	testkit.Must(t, err)
	model := platform.LogModel{Capacity: 8, Full: "wrap", Entries: map[string]platform.LogEntry{"noted": {EntryType: "Oem",
		Severity: "OK"}}}
	accounts := []Account{{UserName: "u", Password: "first-pw-1", RoleID: "Administrator"}}
	s, err := New(src, testErrs, m, clk, WithReports(reports), WithPart("bmc", func() bool { return false }),
		WithBootTime("bmc", 0),
		WithBinding(Binding{At: func(string) []BoundProperty { return nil }, Apart: map[statekey.Key]string{"apart": "a"}}),
		WithSessions(Sessions{Seed: []byte("used"), Profile: logRules, Accounts: accounts}),
		WithIPMI(IPMISettings{SplitUsers: true, SEL: SEL{Log: "log", ClockAt: Place{"/m", "/DateTime"}}, Suites: []uint8{17},
			Levels: map[string]ipmi.Privilege{"Administrator": ipmi.PrivilegeAdministrator},
			SOL:    &ipmitable.SOLSettings{Level: ipmi.PrivilegeAdministrator, Accumulate: 1, Threshold: 1}}),
		WithWrites(Writes{Forms: writeForms(), Logs: []EventLog{{"log", "/log", "/log/Entries", model}},
			Events:     &Events{Subscriptions: "/subs"},
			Properties: map[Place]WriteRule{{Path: usedPath, Pointer: "/Note"}: {Class: WriteStored}}}))
	testkit.Must(t, err)
	return s, m, clk
}

// use fills each store of a controller: as clients do, or as it stands after them.
func use(t *testing.T, s *Sim, m *machinetest.Machine, clk *clock.Driven) {
	t.Helper()
	bundle, key := bundleOf(t, ecKey(t, elliptic.P256()))
	served, err := ParseServiceCertificate([]byte(bundle + key))
	testkit.Must(t, err)
	valid := func(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }
	m.Publish(machine.Command{}, machine.Change{Key: "apart", Value: valid("b")},
		machine.Change{Key: statekey.Quantity("heat"), Value: valid("10")})
	for _, users := range []*table{s.table, s.ipmi.users} {
		a := users.accounts[0]
		a.password, a.failures, a.failed, a.enabled = digested("another"), 2, clk.Now(), false
		users.nextID = 40
	}
	s.table.live = []*session{{id: "1", user: "u"}}
	s.table.byKey = map[[32]byte]*session{{}: s.table.live[0]}
	s.book.logs[0].added, s.book.logs[0].next = []AppendedEntry{{ID: 5, Entry: "noted", At: clk.Now()}}, 6
	s.book.sent.subs = []*subscription{{id: 2, destination: "https://sink.example"}}
	s.clock.now.Store(&reading{ahead: time.Hour, dated: []Dating{{Key: "k", At: clk.Now(), Shown: clk.Now()}}})
	s.ipmi.channel.change(0, func(_, kept *ipmitable.ChannelAccess) bool { kept.Mode = ipmitable.ModeDisabled; return true })
	s.ipmi.serial.set = true
	one := converted{Sensor: Sensor{IDs: []ipmi.SensorID{{Number: 1}}}}
	s.ipmi.sensors = &sensors{m: m, list: []sensor{{converted: one, status: 1}}}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.locked = true
	s.present(served)
	s.store = []StoredValue{{Place{usedPath, "/Note"}, json.RawMessage(`"mine"`)}}
	s.ipmi.params.levels, s.ipmi.params.setting = []byte{4}, true
	s.ipmi.boot.aside = &AsideBoot{Enabled: "Once", Target: "Pxe"}
	s.ipmi.chassis.held, s.ipmi.chassis.lit = true, true
	s.ipmi.chassis.lostAC, s.ipmi.chassis.byIPMI = "1", "1"
}

// Every store that a client or a run fills is as in a controller that was never used, whatever was in it.
func TestRenewedHoldsNothing(t *testing.T) {
	renewed := func(s *Sim) { release := s.Hold(); s.Renew(); release("") }
	s, m, clk := usable(t)
	unused, _, _ := usable(t)
	use(t, s, m, clk)
	was := s.Snapshot()
	for i, v := 0, reflect.ValueOf(was); i < v.NumField(); i++ {
		if v.Field(i).IsZero() {
			t.Errorf("the used controller has nothing in %s of its durable state, so what follows says nothing of it",
				v.Type().Field(i).Name)
		}
	}
	clk.Advance(time.Minute)
	renewed(s)
	renewed(unused)

	got, want := s.Snapshot(), unused.Snapshot()
	// What the two differ in is not theirs: when they were read, and what the machine now is.
	if r := got.Reports; len(r) != 1 || r[0].Value.Text != "10" || r[0].At.Before(clk.Now().Add(-time.Second)) {
		t.Errorf("the reports are %+v, want the present value, refreshed now", r)
	}
	if !slices.Equal(got.Moved, []statekey.Key{"apart"}) {
		t.Errorf("what moved is %v, want what the machine holds otherwise than captured", got.Moved)
	}
	got.Saved, got.Reports, got.Moved = want.Saved, want.Reports, want.Moved
	text, err := got.Encode()
	testkit.Must(t, err)
	if of, err := want.Encode(); err != nil || string(text) != string(of) {
		t.Errorf("a controller put in the place of a used one holds\n%s\nwant what one of an unused one does\n%s", text, of)
	}
	if u, ok := s.IPMI().User("u"); !ok || u.Shut || u.Key.IsZero() {
		t.Error("the user of IPMI has no key, or may not log in")
	}
	if l := got.Logs; len(l) != 1 || l[0].Captured != 0 || len(l[0].Entries) != 0 || l[0].Next != 1 {
		t.Errorf("the logs are %+v, want one that nothing was ever in", l)
	}
	if s.wmu.Lock(); s.ipmi.chassis.held || s.ipmi.chassis.lostAC+s.ipmi.chassis.byIPMI != "" || s.ipmi.params.setting {
		t.Error("it still identifies itself, or knows what power its computer had")
	}
	s.wmu.Unlock()
	if len(s.table.live) != 0 || len(s.table.byKey) != 0 {
		t.Errorf("%d sessions go on", len(s.table.live))
	}
	for name, sim := range map[string]*Sim{"in the place of a used one": s, "in the place of an unused one": unused} {
		body := sim.Answer(t.Context(), &Request{Method: http.MethodGet, Path: "/subs"}, Live(sim.m.View())).Body
		if len(memberItems(body)) != 0 || sim.Certificate() != nil {
			t.Errorf("%s: subscriptions %s, a certificate %v; want neither", name, body, sim.Certificate() != nil)
		}
	}
	if a := s.table.accounts[0]; !a.enabled || !sameSecret(a.password, a.initial) || a.failures != 0 {
		t.Errorf("the account is %+v, want it as the controller started with it", a)
	}
}

// A captured controller holds the subscriptions that it was captured with, until it is another.
func TestRenewedSubscriptions(t *testing.T) {
	s, _, _ := usable(t)
	b := s.book
	if len(b.sent.captured) != 0 {
		t.Error("one whose part is another than the captured one starts with the captured subscriptions")
	}
	for _, c := range []struct {
		renewed bool
		want    int
	}{{false, 1}, {true, 0}, {false, 1}} {
		b.sent.renewed = func() bool { return c.renewed }
		b.commit(nil)
		if got := len(b.sent.captured); got != c.want {
			t.Errorf("renewed %t: it holds %d of the captured subscriptions, want %d", c.renewed, got, c.want)
		}
	}
}

// What a level keeps of a controller that it does not serve is as of one never used too.
func TestDurableRenewed(t *testing.T) {
	s, m, clk := usable(t)
	use(t, s, m, clk)
	was := s.Snapshot()
	got := was.Renewed()
	want := Durable{Saved: was.Saved, Reports: was.Reports, Logs: []SavedLog{{Name: "log", Next: 1, History: &LogHistory{}}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Renewed = %+v, want %+v", got, want)
	}
	if len(was.Logs[0].Entries) != 1 {
		t.Error("it changed what it was made of")
	}
}

// A controller that is out of its machine answers nothing, reads nothing, and logs nothing of what happens meanwhile.
func TestPartOut(t *testing.T) {
	s, m, clk := usable(t)
	absent := statekey.Faulted("bmc", statekey.FaultAbsent)
	model := platform.LogModel{Entries: map[string]platform.LogEntry{"heated": {EntryType: "Oem", Severity: "OK"}}}
	s.book.seen = seenIn("log", model)
	heats := func(text string) {
		m.Publish(machine.Command{}, machine.Change{Key: statekey.Quantity("heat"),
			Value: machine.Value{Text: text, Validity: machine.Valid}}, stood("heated", "q:heat", text))
		clk.Advance(time.Second)
	}
	state := func() (read string, logged int) {
		v, _, _ := s.reports.Read("x")
		return v.Text, len(s.book.kept()[0].Entries)
	}
	heats("10")
	if read, logged := state(); read != "10" || logged != 1 || s.Down() {
		t.Fatalf("in its machine it reads %s and logged %d, down %t; want 10 and 1", read, logged, s.Down())
	}
	m.Publish(machine.Command{}, machine.Change{Key: absent, Value: machine.Value{Validity: machine.Valid}})
	heats("11")
	if read, logged := state(); read != "10" || logged != 1 || !s.Down() {
		t.Errorf("out of its machine it reads %s and logged %d, down %t; want 10, 1 and down", read, logged, s.Down())
	}
	if a := s.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/redfish/v1"}); !a.Unanswered && a.Status != 0 {
		t.Errorf("out of its machine it answers %d", a.Status)
	}
	release := s.Hold()
	m.Publish(machine.Command{}, machine.Change{Key: absent, Gone: true})
	m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
		return machine.Result{Outcome: machine.Applied}, nil
	})
	release(ByAC)
	heats("12")
	if read, logged := state(); read != "12" || logged != 2 || s.Down() {
		t.Errorf("back in its machine it reads %s and logged %d, down %t; want 12 and 2", read, logged, s.Down())
	}
}

// One that a flash has nothing to boot, or that is out, asks the machine for no reset as it is released.
func TestPartOutTakesNoReset(t *testing.T) {
	s, m, _ := usable(t)
	m.Publish(machine.Command{}, machine.Change{Key: statekey.Faulted("bmc", statekey.FaultAbsent),
		Value: machine.Value{Validity: machine.Valid}})
	s.Hold()(ByAC)
	if got := m.Commands(); len(got) != 0 {
		t.Errorf("a controller that is out asked the machine for %+v", got)
	}
}

// The machine is told whether a collection holds a certificate, where that is no longer so as only those captured are in it.
func TestRenewedCertificates(t *testing.T) {
	cert, _ := bundleOf(t, ecKey(t, elliptic.P256()))
	post := func(s *Sim) { asks(s, "POST", certsAt, posting(cert)) }
	for name, c := range map[string]struct {
		captured bool
		client   func(*Sim)
		next     string // the choice, as the client left it
		want     string // what is chosen, "" for nothing
	}{
		"one added to those captured": {true, post, "true", ""},
		"the captured one deleted": {true, func(s *Sim) { asks(s, "DELETE", certsAt+"/7", "") },
			"false", "true"},
		"one added to none": {false, post, "true", "false"},
		"one added to none, which the machine no longer has": {false, post, "false", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var more []besides
			if !c.captured {
				more = []besides{{certsAt, []wire.Header{{Name: "Allow", Value: "GET, POST"}},
					`{"@odata.id":"@at","Members":[],"Members@odata.count":0,"Name":"C"}`}}
			}
			s, was := certsSim(t, 4, more...), certsSim(t, 4, more...)
			if c.client(s); listed(t, s) == listed(t, was) {
				t.Fatal("the client changed nothing")
			}
			m := machinetest.New(s.clk, map[statekey.Key]machine.Value{
				statekey.Slot("bios", "db", statekey.Active): {Text: c.next, Validity: machine.Valid}})
			s.m = m
			s.writeRules.Certificates[0].Choice, s.writeRules.Certificates[0].Component = "db", "bios"
			release := s.Hold()
			s.Renew()
			release("")
			if got, want := listed(t, s), listed(t, was); got != want {
				t.Errorf("it lists the certificates %q, want those captured, %q", got, want)
			}
			var want []machine.Act
			if c.want != "" {
				want = []machine.Act{machine.Choose{Component: "bios", Choice: "db", Slot: statekey.Pending, Value: c.want}}
			}
			var got []machine.Act
			for _, a := range m.Commands() {
				got = append(got, a.Act)
			}
			if !slices.Equal(got, want) {
				t.Errorf("the machine was asked for %+v, want %+v", got, want)
			}
		})
	}
}
