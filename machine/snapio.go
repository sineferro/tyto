// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/sineferro/libhootl/encoding/jsonwalk"
	"github.com/sineferro/libhootl/files/bounded"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/backend"
)

// The deepest nesting a snapshot may have: the object, its state, and one entry.
const maxDepth = 3

// snapshotFormat is the format Save writes. Restore reads it and formatBefore, which has neither setup nor baseline: its machine
// counts as one that has booted.
const (
	snapshotFormat = 3
	formatBefore   = 2
)

type snap struct {
	Format    int                        `json:"format"`
	SKU       string                     `json:"sku"`
	Seed      uint64                     `json:"seed"`
	Now       time.Time                  `json:"now"`
	State     map[statekey.Key]snapValue `json:"state"`
	Scheduled []snapDue                  `json:"scheduled"`
	LostFeeds []string                   `json:"lostFeeds,omitempty"`
	Setup     bool                       `json:"setup,omitempty"`
	Baseline  map[statekey.Key]string    `json:"baseline,omitempty"`
	Physics   *snapMetal                 `json:"physics,omitempty"`
}

type snapValue struct {
	Text     string   `json:"text"`
	Validity Validity `json:"validity"`
}

type snapDue struct {
	Due    time.Time `json:"due"`
	Target string    `json:"target"`
	Event  string    `json:"event"`
	As     string    `json:"as,omitempty"`
}

func (m *Core) encode(now time.Time) ([]byte, error) {
	s := snap{Format: snapshotFormat, SKU: m.id, Seed: m.seed, Now: now.UTC(), State: map[statekey.Key]snapValue{},
		Scheduled: []snapDue{}, LostFeeds: m.lostFeeds, Setup: !m.first.frozen, Baseline: m.first.set, Physics: m.snapMetal()}
	for k, v := range m.head.all() {
		s.State[k] = snapValue(v)
	}
	for _, p := range m.sched.due {
		s.Scheduled = append(s.Scheduled, snapDue{p.Due.UTC(), p.Target, p.Event, p.As})
	}
	return json.Marshal(s)
}

// Image is a snapshot read and checked, with each signal's validity taken again as install leaves it. Install it once.
type Image struct {
	seed    uint64
	now     time.Time
	vals    map[statekey.Key]Value
	sched   []pending
	lost    []string // the external feeds
	first   *baseline
	metal   *warmth // nil for a snapshot that has none
	alarms  *alarmTable
	crosses map[statekey.Key]string
}

// Saved is the instant the snapshot was taken at, on the clock of its instants.
func (img *Image) Saved() time.Time { return img.now }

// Powered says whether the snapshot holds computer on, or with a power or reset transition pending.
func (img *Image) Powered(computer string) bool {
	return poweredIn(img.vals[statekey.Region(computer, statekey.PowerRegion)].Text, img.sched, computer)
}

// poweredIn says whether a computer whose power region reads power, with sched pending, is on or about to change.
func poweredIn(power string, sched []pending, computer string) bool {
	return power == statekey.PowerOn || requestIn(sched, computer) >= 0
}

// Powered says whether computer is on now, or has a power or reset transition pending: what Image.Powered says of a
// snapshot, of the machine as one step leaves it.
func (m *Core) Powered(computer string) (on bool) {
	m.submit(func() {
		m.drain(m.now())
		on = poweredIn(m.head.text(statekey.Region(computer, statekey.PowerRegion)), m.sched.due, computer)
	})
	return on
}

// Holds says whether the image holds k.
func (img *Image) Holds(k statekey.Key) bool {
	_, ok := img.vals[k]
	return ok
}

// Value is what the image holds of k, and whether it holds it.
func (img *Image) Value(k statekey.Key) (Value, bool) {
	v, ok := img.vals[k]
	return v, ok
}

// Prepare reads and checks a snapshot, changing nothing and publishing nothing. A snapshot may hold a signal's
// validity its part's state does not allow, or be of a level with other numbers of limits or another capture, so the image holds
// each validity, what is past a limit and every health of a rule, taken again.
func (m *Core) Prepare(r io.Reader) (*Image, error) {
	img, err := m.read(r)
	if err != nil {
		return nil, err
	}
	m.renumberLimits(img.vals)
	tx := &txn{at: img.now, base: m.sig.lay.view(0, img.vals), lostFeeds: img.lost, alarms: img.alarms, sched: img.sched}
	m.rate(tx)
	m.revalidate(tx)
	if img.metal != nil {
		m.tellEdge(tx, img.metal.told)
	}
	m.judge(tx, true)
	m.judgeAll(tx, false, false)
	m.updateHealth(tx)
	m.judgeAll(tx, true, false)
	tx.writeTo(img.vals)
	img.sched, img.crosses = tx.sched, tx.crosses
	return img, nil
}

// Install makes img the machine's state, as one batch. with, if given, runs between the same commands, so that what it
// puts back of the hooks is of the same instant; no hook is told of the batch. It fails only when the machine is stopped.
func (m *Core) Install(img *Image, with func()) error { return m.installWith(img, with, false) }

// InstallAtRest is Install on a machine that is to replace another, and leaves m at rest until TakeBackends: nothing falls
// due on it before it has the backends of the machine it replaces.
func (m *Core) InstallAtRest(img *Image, with func()) error { return m.installWith(img, with, true) }

func (m *Core) installWith(img *Image, with func(), rest bool) error {
	if !m.submit(func() {
		if rest {
			m.sched.still = m.clk.Now()
			m.drain(m.sched.still)
		}
		m.install(img, rest)
		if with != nil {
			with()
		}
	}) {
		return ErrStopped
	}
	return nil
}

// install makes img the machine's state. At rest it is the state of a machine that this one replaces, and otherwise one that an
// operator puts back, whose boot orders are written with it.
func (m *Core) install(img *Image, rest bool) {
	m.samples.same = false
	now := m.now()
	old := m.head
	keys := slices.Collect(maps.Keys(img.vals))
	for k := range old.all() {
		if _, ok := img.vals[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var events []Event
	seq := old.seq
	for _, k := range keys {
		was, had := old.Value(k)
		v, has := img.vals[k]
		if had == has && was == v && old.crosses[k] == img.crosses[k] && (k != settledKey || img.first.same(m.first)) {
			continue
		}
		seq++
		events = append(events, Event{Seq: seq, Change: Change{Key: k, Value: v, Gone: !has}})
	}
	if events != nil {
		restored := m.sig.lay.view(seq, img.vals)
		restored.cuts, restored.alarms, restored.crosses = old.cuts, img.alarms, img.crosses
		m.publish(Batch{Cause: Command{From: Source{Kind: Operator}}, At: now, Events: events, Crosses: img.crosses}, restored)
	}
	sched := make([]pending, len(img.sched))
	for i, p := range img.sched {
		sched[i] = pending{Due: now.Add(p.Due.Sub(img.now)), Target: p.Target, Event: p.Event, As: p.As}
	}
	m.seed, m.lostFeeds, m.first = img.seed, img.lost, img.first
	for id, c := range m.computers {
		c.typed = nil
		k := statekey.Region(id, statekey.BootEntries)
		if !rest && (old.text(k) != "" || m.head.text(k) != "") {
			c.ordered = true
		}
		if a := c.att; a != nil && a.asked != 0 {
			m.given = append(m.given, hostOrder{computer: id, Order: backend.Order{Op: backend.Lapse, Start: a.last,
				Resets: a.resets, Asked: a.asked}})
			a.asked = 0
		}
	}
	m.restoreMetal(img.metal)
	m.reschedule(sched)
	m.reask()
	m.align()
}

// read takes a snapshot off r within the limits and checks everything about it that does not depend on the
// machine's present state. Every refusal is one of the package's errors and quotes nothing of the input.
func (m *Core) read(r io.Reader) (*Image, error) {
	data, err := bounded.Read(r, int64(maxSnapshot))
	switch {
	case errors.Is(err, bounded.ErrTooLong):
		return nil, ErrTooLarge
	case err != nil:
		return nil, ErrSnapshot
	case !utf8.Valid(data):
		return nil, ErrSnapshot
	}
	computers := len(m.hw.Computers)
	open := computers * (2*maxSettings + maxMedia + maxCables + maxLinksDown) // what no hardware file lists
	stand := maxAlarmFits + platform.MaxAlarms*open
	for _, waiting := range m.unarmed.by {
		stand += len(waiting)
	}
	// Each computer has three transitions at most, and each alarm that stands may have waited.
	limit := min(maxEntries, len(m.pl.known)+open+3*computers+2*maxQuantities+platform.MaxAlarms+2*stand)
	w := walker{w: jsonwalk.New(data), limit: limit}
	err = w.top()
	if err == nil {
		err = w.w.End()
	}
	before := w.format == strconv.Itoa(formatBefore)
	switch {
	case w.format != "" && w.format != strconv.Itoa(snapshotFormat) && !before:
		return nil, ErrFormat
	case errors.Is(err, jsonwalk.ErrBound):
		return nil, ErrTooLarge
	case err != nil:
		return nil, ErrSnapshot
	case w.format == "":
		return nil, ErrFormat
	case w.bad || before && (w.setup || w.set != nil) || w.sku == nil || w.seed == nil || w.now == nil || w.sched == nil:
		return nil, ErrSnapshot
	case *w.sku != m.id:
		return nil, ErrPlatform
	}
	ends := make(map[string]string, len(w.sched))
	flashes, installs := map[string]bool{}, map[string]bool{}
	var host []pending
	for _, d := range w.sched {
		_, computer := m.hw.Computers[d.Target]
		_, part := m.hw.Components[d.Target]
		_, twice := ends[d.Target]
		rem := d.Due.Sub(*w.now)
		switch {
		case rem <= 0 || rem == math.MaxInt64:
			return nil, ErrSnapshot
		case d.Event == evAlarm && d.As == "":
		case d.As != "" && (d.As != string(HostReset) || d.Event != "power-on"):
			return nil, ErrSnapshot
		case d.Event == evApplyDone:
			if !part || flashes[d.Target] || rem > platform.MaxApply {
				return nil, ErrSnapshot
			}
			flashes[d.Target] = true
		case !computer:
			return nil, ErrSnapshot
		case d.Event == evInstall:
			if installs[d.Target] || rem > platform.MaxApply {
				return nil, ErrSnapshot
			}
			installs[d.Target] = true
		case d.Event == evAsk && rem > BIOSWait:
			return nil, ErrSnapshot
		case d.Event == evProgress || d.Event == evShutdown || d.Event == evRestart || d.Event == evAsk:
			host = append(host, d)
		case twice || !slices.Contains(platform.Requests, d.Event):
			return nil, ErrSnapshot
		default:
			ends[d.Target] = d.Event
		}
	}
	if w.vals == nil {
		return nil, ErrSnapshot
	}
	m.startChoices(w.vals) // a snapshot of before the hardware had one holds no value of it
	if !m.begins(w.set) || !settles(w.vals, w.setup) {
		return nil, ErrSnapshot
	}
	var metal *warmth
	if w.metal != nil {
		var ok bool
		if metal, ok = m.warmthOf(w.metal); !ok {
			return nil, ErrSnapshot
		}
	}
	first := m.baselineOf(!w.setup, w.set, *w.seed)
	first.parts.identify(w.vals, *w.seed)
	m.retakeLinks(w.vals)
	m.dropMetals(w.vals)
	alarms, ok := m.alarmsIn(w.vals)
	if !ok || !alarms.due(w.sched, *w.now) {
		return nil, ErrSnapshot
	}
	w.sched = slices.DeleteFunc(w.sched, func(p pending) bool {
		a, _ := alarms.named(statekey.Key(p.Target).Owner())
		return p.Event == evAlarm && !a.On()
	})
	if !m.check(w.vals, ends, installs) || !m.steady(w.vals, ends, host) || !m.flashing(w.vals, flashes, ends, installs) ||
		w.lost != nil && !m.loses(w.vals, w.lost) {
		return nil, ErrSnapshot
	}
	return &Image{seed: *w.seed, now: *w.now, vals: w.vals, sched: w.sched, lost: w.lost, first: first, metal: metal,
		alarms: alarms}, nil
}

// begins says whether the baseline of a machine can have set, which are numbers and the marks of parts that came in place.
func (m *Core) begins(set map[statekey.Key]string) bool {
	for k, text := range set {
		p := k.Parts()
		if p.Class == statekey.RegionKey && p.Name == statekey.Renewed && m.isPart(p.Owner) && text == "" {
			continue
		}
		_, signal := m.hw.Signals[k.Name()]
		if p.Class != statekey.QuantityKey || signal || !IsNumber(k) || !savable(string(k)) || !savable(text) {
			return false
		}
	}
	return true
}

// loses says whether a machine in the state vals can have lost the feeds of lost and no other: some external ones, each named
// once and in order, beside one that gives it AC, with no part on that has none of its power.
func (m *Core) loses(vals map[statekey.Key]Value, lost []string) bool {
	feeds := m.feeds()
	for i, f := range lost {
		if !slices.Contains(feeds, f) || i > 0 && f <= lost[i-1] {
			return false
		}
	}
	return len(lost) > 0 && len(lost) < len(feeds) && vals[statekey.UnitPower].Text != statekey.ACOff &&
		!slices.ContainsFunc(m.pl.parts, func(p string) bool {
			return m.unfed(lost, p) && vals[statekey.Region(p, statekey.PowerRegion)].Text == statekey.PowerOn
		})
}

// walker reads a snapshot in one pass, building what it holds. A member that is out of place or of the wrong kind
// marks the snapshot bad and is skipped, since the format may yet show it to be another version's; whatever
// breaks the limits or the grammar stops the walk at once. It bounds a text as decoded, which jsonwalk, which
// bounds as written, is given room for: a decoded byte is at most six as written.
type walker struct {
	w       *jsonwalk.Walk
	limit   int    // state entries and transitions together
	format  string // the format member's number, "?" when it is not one, "" when there is none
	bad     bool
	entries int
	qs      int

	sku   *string
	seed  *uint64
	now   *time.Time
	vals  map[statekey.Key]Value
	sched []pending
	lost  []string
	setup bool
	set   map[statekey.Key]string
	metal *snapMetal
}

var tops = []string{"format", "sku", "seed", "now", "state", "scheduled", "lostFeeds", "setup", "baseline", "physics"}

func (w *walker) text() (string, error) {
	s, err := w.w.Text(6*maxText + 2)
	if err == nil && len(s) > maxText {
		err = jsonwalk.ErrBound
	}
	return s, err
}

func (w *walker) number() (string, error) { return w.w.Number(maxText) }

func (w *walker) members(each func(k string) error) error {
	return w.w.Members(6*maxText+2, func(k string) error {
		if len(k) > maxText {
			return jsonwalk.ErrBound
		}
		return each(k)
	})
}

func (w *walker) elements(each func() error) error { return w.w.Elements(math.MaxInt, each) }

// skip walks the value next, at depth when it opens an object or list.
func (w *walker) skip(depth int) error {
	switch kind := w.w.Kind(); {
	case kind == '"':
		_, err := w.text()
		return err
	case kind != '{' && kind != '[':
		_, err := w.w.Raw(maxText)
		return err
	case depth > maxDepth:
		return jsonwalk.ErrShape
	case kind == '[':
		return w.elements(func() error { return w.skip(depth + 1) })
	}
	return w.members(func(string) error { return w.skip(depth + 1) })
}

// misplaced marks the snapshot bad and skips the value next.
func (w *walker) misplaced(depth int) error {
	w.bad = true
	return w.skip(depth)
}

func (w *walker) top() error {
	seen := map[string]bool{}
	return w.members(func(k string) error {
		if seen[k] {
			return jsonwalk.ErrShape
		}
		if slices.Contains(tops, k) {
			seen[k] = true
		}
		kind := w.w.Kind()
		switch {
		case k == "format":
			switch kind {
			case '0':
				n, err := w.number()
				if err == nil {
					w.format = n
				}
				return err
			case '{', '[':
				w.format = "?"
				return w.skip(2)
			}
			err := w.skip(2)
			if err == nil {
				w.format = "?"
			}
			return err
		case k == "sku" && kind == '"':
			s, err := w.text()
			w.sku = &s
			return err
		case k == "seed" && kind == '0':
			n, err := w.number()
			if err != nil {
				return err
			}
			u, err := strconv.ParseUint(n, 10, 64)
			if err != nil {
				w.bad = true
				return nil
			}
			w.seed = &u
			return nil
		case k == "now" && kind == '"':
			s, err := w.text()
			if err != nil {
				return err
			}
			var at time.Time
			if at.UnmarshalText([]byte(s)) != nil {
				w.bad = true
				return nil
			}
			w.now = &at
			return nil
		case k == "state" && kind == '{':
			w.vals = map[statekey.Key]Value{}
			return w.members(w.entry)
		case k == "scheduled" && kind == '[':
			w.sched = []pending{}
			return w.elements(w.transition)
		case k == "lostFeeds" && kind == '[':
			w.lost = []string{}
			return w.elements(w.feed)
		case k == "setup" && kind == 't':
			w.setup = true
			_, err := w.w.Raw(maxText)
			return err
		case k == "baseline" && kind == '{':
			w.set = map[statekey.Key]string{}
			return w.members(w.first)
		case k == "physics" && kind == '{':
			w.metal = &snapMetal{}
			return w.members(w.physics)
		}
		return w.misplaced(2)
	})
}

// fields walks a state entry or a transition, an object of string members, and returns the named ones; each may be there once.
func (w *walker) fields(names ...string) (map[string]string, error) {
	if w.entries++; w.entries > w.limit {
		return nil, jsonwalk.ErrBound
	}
	if w.w.Kind() != '{' {
		return nil, w.misplaced(3)
	}
	got := make(map[string]string, len(names))
	err := w.members(func(k string) error {
		_, dup := got[k]
		switch {
		case dup:
			return jsonwalk.ErrShape
		case w.w.Kind() != '"' || !slices.Contains(names, k):
			return w.misplaced(4)
		}
		s, err := w.text()
		got[k] = s
		return err
	})
	return got, err
}

func (w *walker) entry(k string) error {
	// Restore's check refuses any key the machine does not hold, which no text outside the grammar is.
	key := statekey.Key(k)
	if key.Class() == statekey.QuantityKey && key != settledKey {
		if w.qs++; w.qs > maxQuantities {
			return jsonwalk.ErrBound
		}
	}
	f, err := w.fields("text", "validity")
	if err != nil || w.bad {
		return err
	}
	if _, dup := w.vals[key]; dup {
		return jsonwalk.ErrShape
	}
	if len(f) != 2 {
		w.bad = true
		return nil
	}
	w.vals[key] = Value{Text: f["text"], Validity: Validity(f["validity"])}
	return nil
}

func (w *walker) first(k string) error {
	if w.entries++; w.entries > w.limit {
		return jsonwalk.ErrBound
	}
	if w.w.Kind() != '"' {
		return w.misplaced(3)
	}
	s, err := w.text()
	if _, dup := w.set[statekey.Key(k)]; dup && err == nil {
		return jsonwalk.ErrShape
	}
	w.set[statekey.Key(k)] = s
	return err
}

// physics walks a member of the physics. Its names count as entries, and each is there once.
func (w *walker) physics(k string) error {
	kind := w.w.Kind()
	numbers := map[string]*map[string]float64{"parts": &w.metal.Parts, "supplies": &w.metal.Supplies}
	switch {
	case numbers[k] != nil && *numbers[k] == nil && kind == '{':
		*numbers[k] = map[string]float64{}
		return w.each(func(name string) (dup bool, err error) {
			text, err := w.numeral()
			if err != nil {
				return false, err
			}
			_, dup = (*numbers[k])[name]
			(*numbers[k])[name] = w.float(text)
			return dup, nil
		})
	case k == "told" && w.metal.Told == nil && kind == '{':
		w.metal.Told = map[string]string{}
		return w.each(func(name string) (dup bool, err error) {
			if w.w.Kind() != '"' {
				return false, w.misplaced(4)
			}
			_, dup = w.metal.Told[name]
			w.metal.Told[name], err = w.text()
			return dup, err
		})
	case k == "stands" && (kind == 't' || kind == 'f'):
		w.metal.Stands = kind == 't'
		_, err := w.w.Raw(maxText)
		return err
	case k == "outOfRange" && kind == '0':
		text, err := w.number()
		n, bad := strconv.ParseUint(text, 10, 64)
		w.metal.OutOfRange, w.bad = n, w.bad || bad != nil
		return err
	}
	return w.misplaced(3)
}

// each walks an object whose members are entries, by what take does with one.
func (w *walker) each(take func(name string) (dup bool, err error)) error {
	return w.members(func(name string) error {
		if w.entries++; w.entries > w.limit {
			return jsonwalk.ErrBound
		}
		dup, err := take(name)
		if err == nil && dup {
			err = jsonwalk.ErrShape
		}
		return err
	})
}

// numeral is the text of the number next, "" for something else, which marks the snapshot bad.
func (w *walker) numeral() (string, error) {
	if w.w.Kind() != '0' {
		return "", w.misplaced(4)
	}
	return w.number()
}

func (w *walker) float(text string) float64 {
	n, err := strconv.ParseFloat(text, 64)
	w.bad = w.bad || err != nil
	return n
}

func (w *walker) feed() error {
	if w.entries++; w.entries > w.limit {
		return jsonwalk.ErrBound
	}
	if w.w.Kind() != '"' {
		return w.misplaced(3)
	}
	s, err := w.text()
	w.lost = append(w.lost, s)
	return err
}

func (w *walker) transition() error {
	f, err := w.fields("due", "target", "event", "as")
	if err != nil || w.bad {
		return err
	}
	var at time.Time
	as, held := f["as"]
	delete(f, "as")
	if held && as == "" || len(f) != 3 || at.UnmarshalText([]byte(f["due"])) != nil {
		w.bad = true
		return nil
	}
	w.sched = append(w.sched, pending{Due: at, Target: f["target"], Event: f["event"], As: as})
	return nil
}

// Save writes the machine as a snapshot, between commands, once every transition due by now is applied. with, if
// given, runs between the same commands, so that what it reads of the hooks is of the same instant.
func (m *Core) Save(w io.Writer, with func()) error { return m.save(w, with, false) }

// SaveAtRest is Save for a machine that another is to replace, and leaves m at rest, whether or not it fails: time stands
// still for it at the snapshot's instant, so that no transition or tick falls due on it that the snapshot holds, and each
// happens once, on the machine that goes on. At rest m answers reads and takes commands as ever, as of that instant; what a
// command changes then is lost with m, or kept where Resume ends the rest. TakeBackends leaves m at rest for good.
func (m *Core) SaveAtRest(w io.Writer, with func()) error { return m.save(w, with, true) }

func (m *Core) save(w io.Writer, with func(), rest bool) error {
	var b []byte
	var err error
	if !m.submit(func() {
		now := m.now()
		m.drain(now)
		if rest {
			m.sched.still = now
		}
		b, err = m.encode(now)
		if with != nil {
			with()
		}
	}) {
		return ErrStopped
	}
	if err != nil {
		return err
	}
	n, err := w.Write(b)
	if err == nil && n < len(b) {
		err = io.ErrShortWrite
	}
	return err
}
