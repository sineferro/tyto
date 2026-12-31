// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
)

// evAlarm ends the wait of an alarm that stands once its cause has lasted. The target is the key that is held while it stands.
const evAlarm = "alarm"

// maxAlarmFits is how many keys the alarms that an operator set may fit in all.
var maxAlarmFits = 1 << 14

// Alarm is one alarm that a machine has.
type Alarm struct {
	Name string
	platform.Alarm
	Own   bool // whether the platform has one of the name, which clearing it gives back
	Given bool // whether an operator set it, changed it, or turned it on or off
}

// alarmTable is every alarm that a machine has in one state, which nothing changes: a view keeps the one that it was judged by.
type alarmTable struct {
	list  []Alarm                // by name
	by    map[statekey.Key][]int // the places in list of those that are on and wait for a key
	rated []string               // the parts and computers whose health one may worsen, sorted; those of the platform's always
	reaches
}

// reaches is what the alarms of a table come to, by all that it goes by, so that another table may take it over.
type reaches struct {
	of    map[cause]reach
	gives []string // whose healths any of them worsens, sorted, which the causes of one that waits for a health go by
}

type cause struct {
	when platform.AlarmCause
	of   string // whose health the alarm worsens, "" for none
}

type reach struct {
	causes   []statekey.Key
	worsened []string
}

func causeOf(a platform.Alarm) cause {
	c := cause{when: a.When}
	if a.Health != nil {
		c.of = a.Health.Of
	}
	return c
}

// reachesOf is what the alarms of hw come to, of which was has some already.
func reachesOf(hw *platform.Hardware, was reaches) reaches {
	r := reaches{of: make(map[cause]reach, len(hw.Alarms))}
	for _, a := range hw.Alarms {
		c := causeOf(a)
		if _, done := r.of[c]; done {
			continue
		}
		to, known := was.of[c]
		if !known {
			to.worsened = hw.Worsened(a)
		}
		if !known && !a.OfHealth() {
			to.causes = hw.Causes(a)
		}
		r.gives = append(r.gives, to.worsened...)
		r.of[c] = to
	}
	slices.Sort(r.gives)
	r.gives = slices.Compact(r.gives)
	same := slices.Equal(r.gives, was.gives)
	for _, a := range hw.Alarms {
		c := causeOf(a)
		if _, known := was.of[c]; a.OfHealth() && (!known || !same) {
			r.of[c] = reach{hw.Causes(a), r.of[c].worsened}
		}
	}
	return r
}

// Alarms are the alarms of the machine by name, which no caller may change.
func (v *view) Alarms() []Alarm {
	if v.alarms == nil {
		return nil
	}
	return v.alarms.list
}

// Standing are the keys that the machine holds for the alarms that stand, sorted.
func (v *view) Standing() []statekey.Key { return slices.Sorted((&txn{base: v}).standing()) }

// AlarmPart is one key of the machine that an alarm waits for.
type AlarmPart struct {
	Key    statekey.Key // the key itself, and not the one that is held while the alarm stands
	Stands bool
	Since  time.Time // and at what, where it stands
	Value  string
	Due    time.Time // when it will stand, where its cause holds and has not lasted long enough yet
}

// AlarmParts gives the keys of the machine that one of its alarms waits for, sorted: those that the hardware names, and those of
// the ports and settings that it does not, where they are there.
func (c Compared) AlarmParts() func(Alarm) []AlarmPart {
	due := map[string]time.Time{}
	for _, d := range c.due {
		if d.Event == evAlarm {
			due[d.Target] = d.Due
		}
	}
	var open []statekey.Key
	for k := range c.view.all() {
		if openKey(k) {
			open = append(open, k)
		}
	}
	return func(a Alarm) []AlarmPart {
		keys := slices.DeleteFunc(c.m.hw.Causes(a.Alarm), openKey)
		for _, k := range open {
			if _, fits := a.Fits(k); fits {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		keys = slices.Compact(keys)
		parts := make([]AlarmPart, len(keys))
		for i, k := range keys {
			fact := statekey.Alarm(a.Name, k)
			parts[i] = AlarmPart{Key: k, Due: due[fact.String()]}
			if v, stands := c.view.Value(fact); stands {
				parts[i].Stands = true
				parts[i].Since, parts[i].Value, _ = statekey.Since(v.Text)
			}
		}
		return parts
	}
}

func (t *alarmTable) named(name string) (Alarm, bool) {
	i, ok := slices.BinarySearchFunc(t.list, name, func(a Alarm, name string) int { return cmp.Compare(a.Name, name) })
	if !ok {
		return Alarm{}, false
	}
	return t.list[i], true
}

func (t *alarmTable) isRated(owner string) bool {
	_, rated := slices.BinarySearch(t.rated, owner)
	return rated
}

// given is the key of the health that an operator gives owner.
func (t *alarmTable) given(owner string) statekey.Key {
	if t.isRated(owner) {
		return statekey.Region(owner, statekey.Condition)
	}
	return statekey.Region(owner, statekey.HealthRegion)
}

// table is the table of the platform's alarms with those of set in place of them and beside them, and how many keys those fit
// that wait for others than the platform's own of the name. What an alarm comes to is taken from the table from if it is there.
func (m *Core) table(set map[string]platform.Alarm, from *alarmTable) (t *alarmTable, fits int) {
	hw := m.withAlarms(set)
	t = &alarmTable{by: map[statekey.Key][]int{}, rated: slices.Clone(m.rated), reaches: reachesOf(hw, from.reaches)}
	for _, name := range slices.Sorted(maps.Keys(hw.Alarms)) {
		was, own := m.hw.Alarms[name]
		_, is := set[name]
		a := Alarm{Name: name, Alarm: hw.Alarms[name], Own: own, Given: is}
		to := t.of[causeOf(a.Alarm)]
		if is && (!own || !a.asBut(was)) {
			if !own || was.When != a.When {
				fits += len(to.causes)
			}
			t.rated = append(t.rated, to.worsened...)
		}
		if a.On() {
			for _, k := range to.causes {
				t.by[k] = append(t.by[k], len(t.list))
			}
		}
		t.list = append(t.list, a)
	}
	slices.Sort(t.rated)
	t.rated = slices.Compact(t.rated)
	return t, fits
}

// asBut says whether a is was, or was turned on or off.
func (a Alarm) asBut(was platform.Alarm) bool {
	was.Enabled = a.Enabled
	return was.Text() == a.Text()
}

// withAlarms is the hardware with the alarms that a machine of set has.
func (m *Core) withAlarms(set map[string]platform.Alarm) *platform.Hardware {
	hw := *m.hw
	hw.Alarms = maps.Clone(m.hw.Alarms)
	if hw.Alarms == nil {
		hw.Alarms = map[string]platform.Alarm{}
	}
	if m.alarmsOff {
		for name, a := range hw.Alarms {
			a.Enabled = new(false)
			hw.Alarms[name] = a
		}
	}
	maps.Copy(hw.Alarms, set)
	return &hw
}

// original is the platform's alarm of the name as the machine starts with it.
func (m *Core) original(name string) (platform.Alarm, bool) {
	a, own := m.hw.Alarms[name]
	if m.alarmsOff {
		a.Enabled = new(false)
	}
	return a, own
}

// alarmOf reads the text of an alarm, and takes no other.
func alarmOf(text string) (a platform.Alarm, ok bool) {
	return a, json.Unmarshal([]byte(text), &a) == nil && a.Text() == text
}

// set are the alarms of t that an operator set, with a in place of the one of its name, or without that where a is nil.
func (t *alarmTable) set(name string, a *platform.Alarm) map[string]platform.Alarm {
	out := map[string]platform.Alarm{}
	for _, is := range t.list {
		if is.Given {
			out[is.Name] = is.Alarm
		}
	}
	delete(out, name)
	if a != nil {
		out[name] = *a
	}
	return out
}

// openKey says whether k is one of those that no hardware file lists: of a port, a medium or a setting.
func openKey(k statekey.Key) bool {
	switch k.Class() {
	case statekey.CableKey, statekey.LinkDownKey, statekey.MediaKey, statekey.StagedKey, statekey.SettingKey:
		return true
	}
	return false
}

// waiting are the places of the alarms that are on and wait for k.
func (t *alarmTable) waiting(k statekey.Key) []int {
	if out := t.by[k]; out != nil || !openKey(k) {
		return out
	}
	var out []int
	for i, a := range t.list {
		if _, fits := a.Fits(k); fits && a.On() {
			out = append(out, i)
		}
	}
	return out
}

// judgeAlarms has tx hold the alarms that stand by what it leaves of the keys that it set: of the healths, which the other
// alarms give, or of all others.
func (m *Core) judgeAlarms(tx *txn, healths bool) {
	if len(tx.alarms.list) == 0 {
		return
	}
	quantities := len(m.sig.order)
	for i := range len(tx.order) { // the facts that this adds are what no alarm waits for
		if s := tx.place[i]; s >= 0 && (s < quantities || healths) || s < 0 && platform.IsHealth(tx.order[i]) != healths {
			continue
		}
		for _, j := range tx.alarms.waiting(tx.order[i]) {
			tx.judgeAlarm(&tx.alarms.list[j], tx.order[i], false)
		}
	}
}

// judgeAlarm has tx hold a as it stands by k, at once where now has it not wait.
func (t *txn) judgeAlarm(a *Alarm, k statekey.Key, now bool) {
	fact := statekey.Alarm(a.Name, k)
	v, held := t.get(k)
	text := causeText(k, v)
	is, stands := t.get(fact)
	waits := a.For != 0 && t.scheduled(fact.String(), evAlarm) >= 0
	switch _, at, _ := statekey.Since(is.Text); {
	case !held || v.Validity != Valid || !a.Holds(text):
		if waits {
			t.cancel(fact.String(), evAlarm)
		}
		if stands {
			t.set(fact, cell{v: t.atEnd(k, v, held), gone: true})
		}
	case stands && (a.For != 0 || at == cutText(text)) || waits && !now:
	case a.For == 0 || now:
		t.cancel(fact.String(), evAlarm)
		t.raise(fact)
	default:
		t.sched = append(t.sched, pending{Due: t.at.Add(time.Duration(a.For)), Target: fact.String(), Event: evAlarm})
	}
}

// atEnd is what an alarm that is over tells of the key that it stood by: the reading that is back from a limit, and nothing
// at all where the signal has no reading any more, or else the text that the key has now.
func (t *txn) atEnd(k statekey.Key, v Value, held bool) Value {
	if k.Class() != statekey.LimitKey {
		return Value{Text: v.Text, Validity: Valid}
	}
	if i, slotted := t.base.lay.ix[k]; !held && slotted && t.slots != nil && t.slots[i].set {
		return t.slots[i].v
	}
	return Value{}
}

// causeText is what an alarm tells of the key k that it stands by, which holds v: its text, or the reading that passed a limit.
func causeText(k statekey.Key, v Value) string {
	if k.Class() != statekey.LimitKey {
		return v.Text
	}
	_, reading, _ := statekey.Since(v.Text)
	return reading
}

// raise has the alarm of fact stand from now on.
func (t *txn) raise(fact statekey.Key) {
	k := statekey.Key(fact.Name())
	v, _ := t.get(k)
	text := causeText(k, v)
	c := cell{v: Value{Text: statekey.SinceText(t.at, cutText(text)), Validity: Valid}, anew: t.rearmed}
	if was, stood := t.base.Value(fact); stood && !t.rearmed { // it went and came back in one act
		if _, at, _ := statekey.Since(was.Text); at == cutText(text) {
			c.v = was
		}
	}
	if savable(fact.String()) {
		t.set(fact, c)
	}
}

// cutText is as much of a key's text as the fact of an alarm has room for beside its time.
func cutText(text string) string {
	if most := maxText - 64; len(text) > most {
		text = text[:most]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return text
}

// withdraw has tx tell no more of the alarm of a name: what it gave goes back, and nothing says that it is over.
func (t *txn) withdraw(name string) {
	a, _ := t.alarms.named(name)
	for _, fact := range t.keys(statekey.AlarmKey, name) {
		t.set(fact, cell{gone: true})
		if owner := a.Worsens(statekey.Key(fact.Name())); owner != "" {
			if t.withdrawn == nil {
				t.withdrawn = map[string]string{}
			}
			t.withdrawn[owner] = worse(t.withdrawn[owner], a.Health.Is)
		}
	}
	t.sched = slices.DeleteFunc(t.sched, func(p pending) bool {
		return p.Event == evAlarm && statekey.Key(p.Target).Owner() == name
	})
}

// rearm has tx go on with the alarms of set, of which those of names are others than they were, and which are judged as ones that
// were set now.
func (m *Core) rearm(tx *txn, set map[string]platform.Alarm, names ...string) {
	for _, name := range names {
		tx.withdraw(name)
	}
	tx.alarms, _ = m.table(set, tx.alarms)
	m.rate(tx)
	tx.rearmed = true
	defer func() { tx.rearmed = false }()
	for _, name := range names {
		a, there := tx.alarms.named(name)
		if !there || !a.On() {
			continue
		}
		for _, k := range tx.waitedFor(&a) {
			tx.judgeAlarm(&a, k, false)
		}
	}
}

// waitedFor are the keys that t holds and a waits for, sorted.
func (t *txn) waitedFor(a *Alarm) []statekey.Key {
	var out []statekey.Key
	for k := range t.base.all() {
		if c := k.Class(); c == statekey.QuantityKey || c == statekey.InputKey {
			continue
		}
		if _, fits := a.Fits(k); fits {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// rate has tx hold the operator's health of each part and computer whose health an alarm may worsen, and of no other.
func (m *Core) rate(tx *txn) {
	for _, owner := range slices.Sorted(maps.Keys(m.healthy)) {
		condition, health := statekey.Region(owner, statekey.Condition), statekey.Region(owner, statekey.HealthRegion)
		is, was := tx.get(condition)
		switch rated := tx.alarms.isRated(owner); {
		case rated && !was:
			tx.put(condition, worse(tx.text(health), ""))
		case !rated && was:
			tx.drop(condition)
			if _, had := m.start.Value(health); had || is.Text != statekey.HealthOK {
				tx.put(health, is.Text)
			} else {
				tx.clear(health)
			}
		}
	}
}

// judgeAll has tx hold the alarms that stand in the whole state that it leaves, those of healths or all others.
func (m *Core) judgeAll(tx *txn, healths, now bool) {
	if len(tx.alarms.list) == 0 {
		return
	}
	keys := map[statekey.Key]struct{}{}
	add := func(k statekey.Key) {
		if platform.IsHealth(k) == healths {
			keys[k] = struct{}{}
		}
	}
	for k := range tx.base.all() {
		if add(k); k.Class() == statekey.AlarmKey {
			add(statekey.Key(k.Name()))
		}
	}
	for _, k := range slices.Clone(tx.order) {
		add(k)
	}
	for _, p := range tx.sched {
		if p.Event == evAlarm {
			add(statekey.Key(statekey.Key(p.Target).Name()))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		for _, i := range tx.alarms.waiting(k) {
			tx.judgeAlarm(&tx.alarms.list[i], k, now)
		}
	}
}

// Placed is a with the paths of the properties that it sets as the capture has them, with a slash at the end or without. One
// that has holes takes the form of the first resource it leads to that the capture has.
func (m *Core) Placed(a platform.Alarm) platform.Alarm { return m.inForm(m.hw, a) }

func (m *Core) inForm(hw *platform.Hardware, a platform.Alarm) platform.Alarm {
	if m.formOf == nil || len(a.Set) == 0 {
		return a
	}
	other := func(path string) string {
		if bare, slashed := strings.CutSuffix(path, "/"); slashed {
			return bare
		}
		return path + "/"
	}
	causes, sets := hw.Causes(a), slices.Clone(a.Set)
	for i, s := range sets {
		for _, k := range causes {
			path, _ := s.Place(a, k)
			if m.formOf(path) == path {
				if m.formOf(other(path)) == path {
					break
				}
				continue // the capture has neither
			}
			at, pointer, _ := strings.Cut(s.At, "#")
			sets[i].At = other(at) + "#" + pointer
			break
		}
	}
	a.Set = sets
	return a
}

// allInForm is hw with each of its alarms Placed.
func (m *Core) allInForm(hw *platform.Hardware) *platform.Hardware {
	if m.formOf == nil {
		return hw
	}
	out := *hw
	out.Alarms = maps.Clone(hw.Alarms)
	for name, a := range out.Alarms {
		out.Alarms[name] = m.inForm(hw, a)
	}
	return &out
}

// startCauses are the healths that the alarms give in vals, the state that the machine starts in, were each of them on.
func (m *Core) startCauses(vals map[statekey.Key]Value) map[string]string {
	on := maps.Clone(m.hw.Alarms)
	for name, a := range on {
		a.Enabled = nil
		on[name] = a
	}
	alarms, _ := m.table(on, m.unarmed)
	tx := &txn{at: m.clk.Now(), base: m.sig.lay.view(0, vals), alarms: alarms}
	m.judgeAll(tx, false, true)
	return tx.alarms.caused(tx.standing())
}

// startAlarms has vals, the state that the machine starts in, hold the alarms that stand in it: what holds has held for long.
func (m *Core) startAlarms(vals map[statekey.Key]Value, healths bool) {
	tx := &txn{at: m.clk.Now(), base: m.sig.lay.view(0, vals), alarms: m.unarmed}
	m.judgeAll(tx, healths, true)
	tx.writeTo(vals)
}

// alarmsIn reads the table of vals, a snapshot's, and takes from vals what is of no alarm that is on. It says whether vals has no
// other alarm than a machine of the hardware can hold.
func (m *Core) alarmsIn(vals map[statekey.Key]Value) (*alarmTable, bool) {
	set := map[string]platform.Alarm{}
	for k, v := range vals {
		if k.Class() != statekey.AlarmSetKey {
			continue
		}
		a, ok := alarmOf(v.Text)
		if !ok || v.Validity != Valid {
			return nil, false
		}
		a = m.Placed(a)
		v.Text = a.Text()
		vals[k] = v
		if own, is := m.original(k.Owner()); is && own.Text() == v.Text {
			delete(vals, k)
			continue
		}
		set[k.Owner()] = a
	}
	t, lost, room := m.settable(set, m.pub.cur.Load().alarms)
	if !room || len(lost) > 0 {
		return nil, false
	}
	for k, v := range vals {
		if k.Class() != statekey.AlarmKey {
			continue
		}
		a, there := t.named(k.Owner())
		_, fits := a.Fits(statekey.Key(k.Name()))
		if _, _, ok := statekey.Since(v.Text); !ok || !there || v.Validity != Valid {
			return nil, false
		}
		if !fits || !a.On() {
			delete(vals, k)
		}
	}
	return t, true
}

// settable is the table of the alarms of set, the names of those that wait for what the machine never comes to with that set,
// and whether it has room for them. It takes from the table from as table does.
func (m *Core) settable(set map[string]platform.Alarm, from *alarmTable) (t *alarmTable, lost []string, room bool) {
	hw := m.withAlarms(set)
	if len(hw.Alarms) > platform.MaxAlarms {
		return nil, nil, false
	}
	t, fits := m.table(set, from)
	for name, a := range set {
		if own, is := m.hw.Alarms[name]; is && (Alarm{Alarm: a}).asBut(own) {
			continue
		}
		if to := t.of[causeOf(a)]; hw.CheckReach(name, a, to.causes, to.worsened) != nil {
			lost = append(lost, name)
		}
	}
	return t, lost, fits <= maxAlarmFits
}

// strands says whether another alarm would wait for nothing with set, as for a health that only the alarm of name gave.
func (m *Core) strands(tx *txn, set map[string]platform.Alarm, name string) bool {
	_, lost, _ := m.settable(set, tx.alarms)
	return slices.ContainsFunc(lost, func(l string) bool { return l != name })
}

// due says whether sched, of a snapshot taken at now, has alarms of t alone that wait, each once and no longer than it has to.
func (t *alarmTable) due(sched []pending, now time.Time) bool {
	seen := map[string]bool{}
	for _, p := range sched {
		if p.Event != evAlarm {
			continue
		}
		k := statekey.Key(p.Target)
		if a, there := t.named(k.Owner()); k.Class() != statekey.AlarmKey || seen[p.Target] || !there ||
			p.Due.Sub(now) > time.Duration(a.For) {
			return false
		}
		seen[p.Target] = true
	}
	return true
}

// AlarmNeeded refuses to take away what another alarm that was set waits for.
const AlarmNeeded = "alarm-needed"

// SetAlarm sets the alarm of a name, in place of the one that there is, or beside those that there are. One that holds what
// it waits for acts at once, or once that has lasted.
type SetAlarm struct {
	Name  string
	Alarm platform.Alarm
}

func (a SetAlarm) form(m *Core, _ Source) (scope, bool) {
	a.Alarm = m.Placed(a.Alarm)
	_, lost, room := m.settable(m.head.alarms.set(a.Name, &a.Alarm), m.head.alarms)
	return scope{}, room && !slices.Contains(lost, a.Name)
}

func (a SetAlarm) do(m *Core, tx *txn, _ Source) Result {
	a.Alarm = m.Placed(a.Alarm)
	text := a.Alarm.Text()
	if was, there := tx.alarms.named(a.Name); there && was.Text() == text {
		return Result{}
	}
	if own, is := m.original(a.Name); is && own.Text() == text {
		return ClearAlarm{a.Name}.do(m, tx, Source{})
	}
	set := tx.alarms.set(a.Name, &a.Alarm)
	if m.strands(tx, set, a.Name) {
		return refused(AlarmNeeded)
	}
	a.Alarm.Enabled = new(a.Alarm.On())
	set[a.Name] = a.Alarm
	tx.put(statekey.AlarmSet(a.Name), text)
	m.rearm(tx, set, a.Name)
	return Result{}
}

// ClearAlarm takes away an alarm that an operator set, and gives back the platform's own of the name.
type ClearAlarm struct{ Name string }

func (a ClearAlarm) form(m *Core, _ Source) (scope, bool) {
	_, there := m.head.alarms.named(a.Name)
	return scope{}, there
}

func (a ClearAlarm) do(m *Core, tx *txn, _ Source) Result {
	if is, there := tx.alarms.named(a.Name); !there || !is.Given {
		return Result{}
	}
	set := tx.alarms.set(a.Name, nil)
	if m.strands(tx, set, a.Name) {
		return refused(AlarmNeeded)
	}
	tx.drop(statekey.AlarmSet(a.Name))
	m.rearm(tx, set, a.Name)
	return Result{}
}

// EnableAlarm turns the alarm of a name on or off, or every one where it gives no name. One that is off tells nothing.
type EnableAlarm struct {
	Name string
	On   bool
}

func (a EnableAlarm) form(m *Core, _ Source) (scope, bool) {
	if a.Name == "" {
		return scope{}, true
	}
	return ClearAlarm{a.Name}.form(m, Source{})
}

func (a EnableAlarm) do(m *Core, tx *txn, _ Source) Result {
	set := tx.alarms.set("", nil)
	var names []string
	for _, is := range tx.alarms.list {
		if a.Name != "" && is.Name != a.Name || is.On() == a.On {
			continue
		}
		is.Enabled = new(a.On)
		names = append(names, is.Name)
		if own, has := m.original(is.Name); has && own.Text() == is.Text() {
			delete(set, is.Name)
			tx.drop(statekey.AlarmSet(is.Name))
			continue
		}
		set[is.Name] = is.Alarm
		tx.put(statekey.AlarmSet(is.Name), is.Text())
	}
	if len(names) > 0 {
		m.rearm(tx, set, names...)
	}
	return Result{}
}

// AlarmDue is an alarm that stands once its cause has lasted long enough. The machine issues it as the cause of that alone.
type AlarmDue struct{ Name string }

// The machine alone makes one, as a cause.
func (AlarmDue) form(*Core, Source) (scope, bool) { return scope{}, false }
func (AlarmDue) do(*Core, *txn, Source) Result    { return invalid }

// ownedAlarm is a with its own copy of all that it holds.
func ownedAlarm(a platform.Alarm) platform.Alarm {
	if a.Health != nil {
		a.Health = new(*a.Health)
	}
	if a.Enabled != nil {
		a.Enabled = new(*a.Enabled)
	}
	a.Log, a.Set = slices.Clone(a.Log), slices.Clone(a.Set)
	for i := range a.Set {
		a.Set[i].To.RawMessage = bytes.Clone(a.Set[i].To.RawMessage)
	}
	return a
}
