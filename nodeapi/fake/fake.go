// SPDX-License-Identifier: BSD-3-Clause

// Package fake is a node in memory, which behaves as a real one does in what package nodetest holds. Tests run on it.
//
// Package nodetest holds the two to the same, but for this, which is for the fake alone: what a node that runs a guest refuses
// (Config.Guest and RefuseSnapshots), what one without a machine does (Config.Bare), and that a restore on a tyto node begins a
// life where the snapshot is of another level, which one here never does.
package fake

import (
	"cmp"
	"context"
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"

	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

// The keys and the names that every Node has. A link of Config shows its width at <component>.link-width, and a detector its
// health at <component>.health.
const (
	NodePower = string(statekey.UnitPower)            // main, standby or ac-off
	HostPower = computer + "." + statekey.PowerRegion // on or off
	computer  = "host"
)

// Stall is the one act that is answered with a number, that of what it put in.
const Stall = "update-stall"

// Level is the act that moves a Node to its next life, as NewLife does.
const Level = "level"

// reads is what a Node can be asked for by id.
var reads = []string{"machine-changes", "updates"}

// ReadOnly is the word by which a node refuses a reader what is not for one.
const ReadOnly = "read-only"

// Supply is the key of the power of the supply that a feed alone feeds. A Node of several feeds has one for each.
func Supply(feed string) string { return regionKey("psu-"+feed, statekey.PowerRegion) }

func regionKey(component, region string) string { return statekey.Region(component, region).String() }
func faultKey(component, fault string) string   { return statekey.Faulted(component, fault).String() }
func cableKey(port string) string               { return statekey.Unplugged(computer, port).String() }
func linkDownKey(port string) string            { return statekey.LinkDown(computer, port).String() }

// What Config.Load reads while the computer is on, and while it is off.
const (
	LoadOn  = "1000"
	LoadOff = "50"
)

// Choices is what Config.Choice may be. It starts as the first.
var Choices = []string{"asserted", "released"}

// Config is what a Node is made of, and what each new process of it starts from.
type Config struct {
	Seed      string            // that of every run, "" for one of its own each time
	Ahead     time.Duration     // how far its clock starts ahead of the base clock
	Feed      string            // the feed that AC acts name
	Feeds     []string          // those that it has beside that one. Without the last of all it has no AC
	Links     map[string]int    // the components with a link, and the width of each
	Cards     []string          // the ports of its computer's network cards, whose cables may be out
	Detectors []string          // the components with a health
	Load      string            // the key of its load, "" for none
	Inputs    []string          // the signals that take a value from outside, held at i:<signal> once given
	Choice    string            // the choice of a part, as slot.perst, asserted or released at <choice>.active, "" for none
	Numbers   map[string]string // by key, as q:card.serial, what tells its parts apart. One with a serial number can be replaced
	Shows     map[string]string // by the place in Redfish, as /redfish/v1/Card#/SerialNumber, which of Numbers it shows
	Alarms    []bodies.SetAlarm // those of its platform, by name
	// Limits are those of its signals, each by its name in the list, as gpu1.temp0.upper-critical. One is passed while a test has
	// Set its key.
	Limits map[string]bodies.AlarmLimit
	Old    bool // it is of a tyto that has no other numbers, baseline, question or alarm
	Guest  bool // it runs a guest, so it refuses every change of its clock's scale
	Bare   bool // it models no machine to take a snapshot of
	Seats  bool // the parts of its links can be taken out, and <component>.link-set is what each is set to
}

// Node starts with AC and its computer on. While an entry is pending and its clock runs it holds one timer of the base clock,
// and each request that Delay holds up holds one. On a clock.Driven, what falls due is done when Advance returns.
type Node struct {
	base clock.Clock
	cfg  Config

	mu            sync.Mutex
	silent        bool
	unread        error
	before, after time.Duration
	process
}

var _ nodeapi.Node = (*Node)(nil)

// process is what is lost when the node's process ends.
type process struct {
	run            uint64
	ended          chan struct{} // closed as it ends
	changed        chan struct{} // closed at the next change, nil while nobody waits
	stirred        chan struct{} // closed at the next that a wait ends for but a change, nil while nobody waits
	seed           string
	scale          float64
	from, baseFrom time.Time // the node's time and the base's when the scale was last set

	life    int
	state   map[string]nodeapi.Value
	seq     uint64
	dropped uint64 // the last change that history no longer holds
	history []nodeapi.Change

	first   map[string]string // the numbers that its parts count as having started with
	renewed map[string]bool   // the parts that came in place of those
	frozen  bool              // first is no longer set up

	stalls  int    // the updates that Stall has it stall
	made    int    // how many serial numbers it made up
	refuses string // the word with which it refuses a snapshot, "" for none

	refusesRestores string    // the same of a restore
	store           string    // what its controllers hold apart from the machine
	busy            time.Time // until when a request is under way, zero for none
	restores        []func()  // what waits for that

	name  string // of the last snapshot that it was to take
	shot  jsonv1.RawMessage
	wrong error // why there is none

	entries []*entry // by id
	failed  int
	timer   clock.Timer // to the entry due next, nil for none
}

type entry struct {
	nodeapi.Entry
	do func() answer
}

// runs tells the processes of a test apart, those of different nodes too.
var runs atomic.Uint64

// New is a node whose first process has just started on base.
func New(base clock.Clock, cfg Config) *Node {
	n := &Node{base: base, cfg: cfg}
	n.start()
	return n
}

func (n *Node) start() {
	now := n.base.Now()
	n.process = process{run: runs.Add(1), ended: make(chan struct{}), scale: 1,
		from: now.Round(0).Add(n.cfg.Ahead), baseFrom: now,
		state: map[string]nodeapi.Value{NodePower: {Text: "main"}, HostPower: {Text: "on"}}}
	if n.seed = n.cfg.Seed; n.seed == "" {
		n.seed = fmt.Sprintf("%016x", n.run)
	}
	if n.cfg.Load != "" {
		n.state[n.cfg.Load] = nodeapi.Value{Text: LoadOn}
	}
	if n.cfg.Choice != "" {
		n.state[n.cfg.Choice+"."+statekey.Active] = nodeapi.Value{Text: Choices[0]}
	}
	n.first, n.renewed = maps.Clone(n.cfg.Numbers), map[string]bool{}
	for key, text := range n.cfg.Numbers {
		n.state[key] = nodeapi.Value{Text: text}
	}
	for c, width := range n.cfg.Links {
		n.state[regionKey(c, statekey.LinkWidth)] = nodeapi.Value{Text: strconv.Itoa(width)}
		if n.cfg.Seats {
			n.state[regionKey(c, statekey.LinkSet)] = nodeapi.Value{Text: strconv.Itoa(width)}
		}
	}
	for _, feed := range n.cfg.Feeds {
		n.state[Supply(feed)], n.state[Supply(n.cfg.Feed)] = nodeapi.Value{Text: "on"}, nodeapi.Value{Text: "on"}
	}
	for _, c := range n.cfg.Detectors {
		n.state[regionKey(c, statekey.HealthRegion)] = nodeapi.Value{Text: "ok"}
	}
}

// Restart ends the process and starts a new one, of a new seed unless Config gives it. A request under way gets no answer.
// Silence and Delay stay as they are.
func (n *Node) Restart() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.stopTimer()
	close(n.ended)
	n.start()
}

// NewLife moves the node to its next life, as a move to another level does. It keeps the state and the schedule, and numbers
// its changes from 0.
func (n *Node) NewLife() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.newLife()
}

func (n *Node) newLife() {
	n.life++
	n.seq, n.dropped, n.history = 0, 0, nil
	ring(&n.stirred)
}

// heard gives what ring closes next.
func heard(bell *chan struct{}) <-chan struct{} {
	if *bell == nil {
		*bell = make(chan struct{})
	}
	return *bell
}

// ring wakes those that heard gave the bell.
func ring(bell *chan struct{}) {
	if *bell != nil {
		close(*bell)
		*bell = nil
	}
}

// Set gives a key a value. A HostPower set moves the load, as an act's does.
func (n *Node) Set(key string, v nodeapi.Value) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.put(key, v)
}

// DropChanges loses the changes made so far, but for the newest.
func (n *Node) DropChanges() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if last := len(n.history) - 1; last > 0 {
		n.dropped, n.history = n.history[last-1].Seq, n.history[last:]
	}
}

// Silence has every request get nodeapi.ErrNoAnswer, those under way too, until Answer. The node runs on meanwhile.
func (n *Node) Silence() { n.silence(true) }

// Answer ends a Silence.
func (n *Node) Answer() { n.silence(false) }

func (n *Node) silence(on bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.silent = on
	ring(&n.stirred)
}

// Delay has each request from now on reach the node only after before, and its answer the caller only after after, on the base
// clock.
func (n *Node) Delay(before, after time.Duration) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.before, n.after = before, after
}

// call is one request: f is what the node does when it arrives, under n.mu.
func call[T any](ctx context.Context, n *Node, f func() (T, error)) (T, error) {
	return callUntil(ctx, n, func() (T, later[T], error) {
		v, err := f()
		return v, nil, err
	})
}

// later is what an answer that is held waits in, without n.mu, and gives. It gives up at ended, as the process does, and at
// the end of the caller's context, which travel then looks at.
type later[T any] func(ended <-chan struct{}) (T, error)

// callUntil is a call that the node answers only once rest is done, unless that is nil.
func callUntil[T any](ctx context.Context, n *Node, f func() (v T, rest later[T], err error)) (T, error) {
	var none T
	n.mu.Lock()
	before, after, run := n.before, n.after, n.run
	n.mu.Unlock()
	if err := n.travel(ctx, before); err != nil {
		return none, err
	}
	n.mu.Lock()
	if n.silent || n.run != run {
		n.mu.Unlock()
		return none, nodeapi.ErrNoAnswer
	}
	v, rest, err := f()
	ended := n.ended
	n.mu.Unlock()
	if rest != nil {
		if v, err = rest(ended); errors.Is(err, nodeapi.ErrNoAnswer) {
			return none, err
		}
	}
	if err := n.travel(ctx, after); err != nil {
		return none, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.silent || n.run != run {
		return none, nodeapi.ErrNoAnswer
	}
	return v, err
}

func (n *Node) travel(ctx context.Context, d time.Duration) error {
	if ctx.Err() == nil && d > 0 {
		t := n.base.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C():
		case <-ctx.Done():
		}
	}
	if ctx.Err() == context.DeadlineExceeded {
		return nodeapi.ErrNoAnswer
	}
	return ctx.Err()
}

// Suits goes by what a node of the best Config has: a program may have taken this one before it came to lack a call.
func (n *Node) Suits(ctx context.Context, calls ...string) error {
	_, err := call(ctx, n, func() (struct{}, error) {
		best := &Node{cfg: Config{Seats: true}}
		for _, id := range calls {
			if _, refused := best.act(nodeapi.Act{Name: id}); refused == noSuchAct && id != nodeapi.RestoreCheck {
				return struct{}{}, fmt.Errorf("%w: it has no %s", nodeapi.ErrTooOld, id)
			}
		}
		return struct{}{}, nil
	})
	return err
}

// Status gives a validity block that holds the count of failed entries, by tyto's name.
func (n *Node) Status(ctx context.Context) (nodeapi.Status, error) {
	return call(ctx, n, func() (nodeapi.Status, error) {
		v, err := json.Marshal(struct {
			Failed int `json:"scheduleFailed,omitzero"`
		}{n.failed})
		return nodeapi.Status{Seed: n.seed, Validity: v}, err
	})
}

func (n *Node) Clock(ctx context.Context) (nodeapi.Clock, error) {
	return call(ctx, n, func() (nodeapi.Clock, error) { return nodeapi.Clock{Now: n.now(), Scale: n.scale}, nil })
}

func (n *Node) Machine(ctx context.Context) (nodeapi.Machine, error) {
	return call(ctx, n, func() (nodeapi.Machine, error) {
		return nodeapi.Machine{Now: n.now(), Life: n.life, Seq: n.seq, State: maps.Clone(n.state)}, nil
	})
}

// Changes gives as many whole instants as nodeapi.MaxChanges has room for.
func (n *Node) Changes(ctx context.Context, after uint64) (nodeapi.Changes, error) {
	return call(ctx, n, func() (nodeapi.Changes, error) { return n.changesAfter(after), nil })
}

// ChangesWait is Changes, held on the base clock. An Old node has none.
func (n *Node) ChangesWait(ctx context.Context, after uint64, mark string, wait time.Duration) (nodeapi.Changes, error) {
	return callUntil(ctx, n, func() (c nodeapi.Changes, rest later[nodeapi.Changes], err error) {
		switch {
		case n.cfg.Old:
			return c, nil, fmt.Errorf("%w: it does not wait for changes", nodeapi.ErrTooOld)
		case wait < 0 || wait > nodeapi.MaxWait:
			return c, nil, answer{status: 400, reason: "bad-body"}.err()
		}
		if c = n.changesAfter(after); wait == 0 || tells(c) || mark != "" && mark != c.Mark {
			return c, nil, nil
		}
		changed, stirred, timer := heard(&n.changed), heard(&n.stirred), n.base.NewTimer(wait)
		return c, func(ended <-chan struct{}) (nodeapi.Changes, error) {
			defer timer.Stop()
			for over := false; ; {
				select {
				case <-changed:
				case <-stirred:
					over = true
				case <-timer.C():
					over = true
				case <-ctx.Done():
					over = true
				case <-ended:
					return nodeapi.Changes{}, nodeapi.ErrNoAnswer
				}
				n.mu.Lock()
				c, changed = n.changesAfter(after), heard(&n.changed)
				n.mu.Unlock()
				if over || tells(c) {
					return c, nil
				}
			}
		}, nil
	})
}

func tells(c nodeapi.Changes) bool { return len(c.Changes) > 0 || !c.Whole || c.More }

// changesAfter is what Changes answers now. It requires n.mu.
func (n *Node) changesAfter(after uint64) nodeapi.Changes {
	out := nodeapi.Changes{Seed: n.seed, Now: n.now(), Life: n.life, Seq: after, Whole: n.dropped <= after && after <= n.seq,
		Mark: fmt.Sprintf("%d.%d.%d", n.run, n.life, n.failed)}
	if n.failed > 0 {
		out.Wrong = map[string]uint64{nodeapi.ScheduleFailed: uint64(n.failed)}
	}
	rest := n.history
	for len(rest) > 0 && rest[0].Seq <= after {
		rest = rest[1:]
	}
	for len(rest) > 0 {
		end := slices.IndexFunc(rest, func(c nodeapi.Change) bool { return !c.At.Equal(rest[0].At) })
		if end < 0 {
			end = len(rest)
		}
		if len(out.Changes)+end > nodeapi.MaxChanges {
			out.More, out.Whole = true, out.Whole && out.Seq > after
			return out
		}
		out.Seq, out.Changes, rest = rest[end-1].Seq, append(out.Changes, rest[:end]...), rest[end:]
	}
	out.Seq = max(out.Seq, n.seq)
	return out
}

func (n *Node) Do(ctx context.Context, a nodeapi.Act) error {
	_, err := n.do(ctx, a)
	return err
}

func (n *Node) DoAnswered(ctx context.Context, a nodeapi.Act) (jsonv1.RawMessage, error) {
	body, err := n.do(ctx, a)
	if err == nil && body == "" {
		return nil, nodeapi.ErrNoAnswer
	}
	return jsonv1.RawMessage(body), err
}

func (n *Node) do(ctx context.Context, a nodeapi.Act) (body string, err error) {
	return call(ctx, n, func() (string, error) {
		do, came := n.act(a)
		if do != nil {
			came = do()
			n.fire()
		}
		return came.body, came.err()
	})
}

// answering is the acts whose answer has a body.
var answering = []string{Stall, "clock-advance", "clock-scale", "machine-identity", nodeapi.Question}

func (n *Node) Answers(ctx context.Context, act string) (bool, error) {
	return call(ctx, n, func() (bool, error) {
		if _, refused := n.act(nodeapi.Act{Name: act}); refused == noSuchAct {
			return false, refused.err()
		}
		return slices.Contains(answering, act), nil
	})
}

// Refuse has each Read and each question of a reader get err, until it is nil.
func (n *Node) Refuse(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.unread = err
}

// The reads of which a reader is told less, or nothing.
const (
	readStatus   = "status"
	readSchedule = "schedule"
)

// Read gives what the numbers are and where they show, the seed in "status", and for any other id in reads an object of what was
// asked for.
func (n *Node) Read(ctx context.Context, id, query string) (jsonv1.RawMessage, error) {
	return call(ctx, n, func() (jsonv1.RawMessage, error) {
		if n.unread != nil {
			return nil, n.unread
		}
		switch id {
		case readStatus:
			return json.Marshal(map[string]string{"seed": n.seed})
		case readSchedule:
			return json.Marshal(map[string]int{"entries": len(n.entries)})
		}
		if !n.cfg.Old {
			switch id {
			case "machine-identity-read":
				return json.Marshal(n.numbers())
			case "machine-presentation":
				return json.Marshal(n.places())
			}
		}
		if !slices.Contains(reads, id) {
			return nil, nodeapi.ErrNoAct
		}
		return json.Marshal(map[string]string{"read": id, "query": query}, json.Deterministic(true))
	})
}

// ReadAsReader is Read, with nothing of a "status" that is a secret and a refusal of the "schedule".
func (n *Node) ReadAsReader(ctx context.Context, id, query string) (jsonv1.RawMessage, error) {
	switch id {
	case readStatus:
		return call(ctx, n, func() (jsonv1.RawMessage, error) { return jsonv1.RawMessage("{}"), n.unread })
	case readSchedule:
		return call(ctx, n, func() (jsonv1.RawMessage, error) {
			return nil, cmp.Or[error](n.unread, &nodeapi.Refusal{Status: 403, Reason: ReadOnly})
		})
	}
	return n.Read(ctx, id, query)
}

// QuestionAsReader gives no seed, which DoAnswered gives for any question.
func (n *Node) QuestionAsReader(ctx context.Context, body jsonv1.RawMessage) (jsonv1.RawMessage, error) {
	return call(ctx, n, func() (jsonv1.RawMessage, error) {
		if n.unread != nil {
			return nil, n.unread
		}
		do, came := n.act(nodeapi.Act{Name: nodeapi.Question, Body: body})
		if do == nil {
			return nil, came.err()
		}
		return jsonv1.RawMessage(`{"data":{}}`), nil
	})
}

// Entries gives them by due, then id.
func (n *Node) Entries(ctx context.Context) ([]nodeapi.Entry, error) {
	return call(ctx, n, func() ([]nodeapi.Entry, error) {
		out := make([]nodeapi.Entry, len(n.entries))
		for i, e := range n.entries {
			out[i] = e.Entry
		}
		slices.SortStableFunc(out, func(a, b nodeapi.Entry) int { return a.Due.Compare(b.Due) })
		return out, nil
	})
}

// put is write of what an act or a test changed, and of what follows from it.
func (n *Node) put(key string, v nodeapi.Value) {
	n.write(key, v)
	if key == HostPower && n.cfg.Load != "" {
		n.write(n.cfg.Load, nodeapi.Value{Text: map[bool]string{true: LoadOn, false: LoadOff}[v.Text == "on"]})
	}
}

func (n *Node) write(key string, v nodeapi.Value) {
	if old, ok := n.state[key]; !ok || old != v {
		n.state[key] = v
		n.record(nodeapi.Change{Key: key, Value: v})
	}
}

func (n *Node) remove(key string) {
	if _, ok := n.state[key]; ok {
		delete(n.state, key)
		n.record(nodeapi.Change{Key: key, Gone: true})
	}
}

func (n *Node) record(c nodeapi.Change) {
	n.seq++
	c.Seq, c.At = n.seq, n.now()
	n.history = append(n.history, c)
	ring(&n.changed)
}

// next is the entry that falls due next, nil for none.
func (n *Node) next() *entry {
	pending := slices.DeleteFunc(slices.Clone(n.entries), func(e *entry) bool { return e.State != nodeapi.Pending })
	if len(pending) == 0 {
		return nil
	}
	return slices.MinFunc(pending, func(a, b *entry) int { return cmp.Or(a.Due.Compare(b.Due), cmp.Compare(a.ID, b.ID)) })
}
